package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"
	"time"
)

// testWindowsWSAETIMEDOUT is 10060 on Windows, where syscall.ETIMEDOUT is an
// invented errno (APPLICATION_ERROR+110) and syscall.Errno(10060).Timeout()
// is false, so net.OpError.Timeout() cannot see a wsarecv socket timeout.
const testWindowsWSAETIMEDOUT = syscall.Errno(10060)

func wsarecvTimeoutErr() error {
	return &net.OpError{
		Op:     "read",
		Net:    "tcp",
		Source: &net.TCPAddr{IP: net.ParseIP("192.168.1.240"), Port: 59681},
		Addr:   &net.TCPAddr{IP: net.ParseIP("193.118.38.246"), Port: 443},
		Err: &os.SyscallError{
			Syscall: "wsarecv",
			Err:     testWindowsWSAETIMEDOUT,
		},
	}
}

type transportTimeoutErr struct{}

func (transportTimeoutErr) Error() string   { return "i/o timeout" }
func (transportTimeoutErr) Timeout() bool   { return true }
func (transportTimeoutErr) Temporary() bool { return true }

type transportStatusErr struct{ code int }

func (e transportStatusErr) Error() string {
	return fmt.Sprintf("HTTP %d Forbidden", e.code)
}

func TestIsTransientTransportErrorWindowsSocketTimeout(t *testing.T) {
	wsarecv := wsarecvTimeoutErr()
	if ne, ok := wsarecv.(net.Error); ok && ne.Timeout() {
		t.Log("Windows wsarecv net.Error.Timeout() = true")
	} else {
		t.Log("Windows wsarecv net.Error.Timeout() = false (syscall.Errno(10060) does not report timeout on Windows)")
	}
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDeadline()
	chains := map[string]error{
		"wsarecv op error":       wsarecv,
		"wrapped wsarecv":        fmt.Errorf("Recording error: %w", wsarecv),
		"url wrapped wsarecv":    &url.Error{Op: "Get", URL: "https://cdn/x.flv", Err: wsarecv},
		"bare syscall errno":     testWindowsWSAETIMEDOUT,
		"syscall error":          &os.SyscallError{Syscall: "wsarecv", Err: testWindowsWSAETIMEDOUT},
		"wsarecv text op error":  &net.OpError{Op: "read", Net: "tcp", Err: errors.New("wsarecv: A connection attempt failed because the connected party did not properly respond after a period of time")},
		"url error timeout":      &url.Error{Op: "Get", URL: "https://cdn/x.flv", Err: transportTimeoutErr{}},
		"op error net timeout":   &net.OpError{Op: "read", Net: "tcp", Err: transportTimeoutErr{}},
		"dns timeout":            &net.DNSError{Err: "i/o timeout", IsTimeout: true},
		"os deadline exceeded":   &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded},
		"wrapped i/o timeout":    fmt.Errorf("read: %w", os.ErrDeadlineExceeded),
		"context deadline inner": fmt.Errorf("read: %w", deadlineCtx.Err()),
	}
	for name, err := range chains {
		if !IsTransientTransportError(err) {
			t.Errorf("%s: IsTransientTransportError = false, want true (%v)", name, err)
		}
	}
}

func TestIsTransientTransportErrorAcceptsTransientResponse(t *testing.T) {
	decode := fmt.Errorf("unexpected end of JSON input: %w", ErrTransientResponse)
	if !IsTransientTransportError(decode) {
		t.Errorf("joined transient response = false, want true")
	}
	if IsTransientTransportError(errors.Join(errors.New("bad json"), context.Canceled)) {
		t.Error("cancellation must not be classified transient")
	}
}

func TestIsTransientTransportErrorRejectsCancellationAndHTTPErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	nonTransient := map[string]error{
		"context canceled":       ctx.Err(),
		"wrapped cancel":         fmt.Errorf("read: %w", context.Canceled),
		"op error canceled":      &net.OpError{Op: "read", Net: "tcp", Err: context.Canceled},
		"url error canceled":     &url.Error{Op: "Get", URL: "https://cdn/x.flv", Err: context.Canceled},
		"http application error": transportStatusErr{code: 403},
		"plain text timeout":     errors.New("wsarecv: A connection attempt failed because the connected party did not properly respond"),
		"plain text reset":       errors.New("connection reset by peer"),
	}
	for name, err := range nonTransient {
		if IsTransientTransportError(err) {
			t.Errorf("%s: IsTransientTransportError = true, want false (%v)", name, err)
		}
	}
}
