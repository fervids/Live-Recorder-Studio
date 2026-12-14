//go:build windows

package discordrpc

import (
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func pipePaths() []string {
	return pipePathsFor(true, "")
}

// pipeConn adapts an os.File backed by a Windows named-pipe handle to
// net.Conn. Deadlines delegate to the file (the client core does not
// rely on them — its timeouts are select-based — because deadline
// support differs between pipe handles).
type pipeConn struct {
	f    *os.File
	name string
}

func (c *pipeConn) Read(b []byte) (int, error)  { return c.f.Read(b) }
func (c *pipeConn) Write(b []byte) (int, error) { return c.f.Write(b) }
func (c *pipeConn) Close() error                { return c.f.Close() }

func (c *pipeConn) LocalAddr() net.Addr  { return pipeAddr{c.name} }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr{c.name} }

func (c *pipeConn) SetDeadline(t time.Time) error      { return c.f.SetDeadline(t) }
func (c *pipeConn) SetReadDeadline(t time.Time) error  { return c.f.SetReadDeadline(t) }
func (c *pipeConn) SetWriteDeadline(t time.Time) error { return c.f.SetWriteDeadline(t) }

type pipeAddr struct{ name string }

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return a.name }

// createPipeConn opens one named pipe via CreateFile, the same call
// shape pypresence uses (overlapped, so os.NewFile's poller owns the
// async IO). A missing or busy pipe fails immediately, which is what
// lets the slot scan move on to the next index.
func createPipeConn(path string) (net.Conn, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("discordrpc: invalid handle for %s", path)
	}
	return &pipeConn{f: f, name: path}, nil
}

// dialPipePath opens one slot with a timeout, mirroring Python's
// asyncio.wait_for(..., timeout=3.0) around create_pipe_connection.
// CreateFile on a pipe whose server end exists but has not connected
// yet can block, so it runs on a goroutine; a late success after the
// timeout is closed immediately.
func dialPipePath(path string, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 {
		return createPipeConn(path)
	}
	type result struct {
		conn net.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, err := createPipeConn(path)
		ch <- result{conn: conn, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.conn, r.err
	case <-timer.C:
		go func() {
			if r := <-ch; r.conn != nil {
				_ = r.conn.Close()
			}
		}()
		return nil, fmt.Errorf("discordrpc: timed out opening %s: %w", path, os.ErrDeadlineExceeded)
	}
}
