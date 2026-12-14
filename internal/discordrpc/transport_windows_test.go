//go:build windows

package discordrpc

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// handleReader adapts a synchronous Windows pipe handle to io.Reader
// for the test server end.
type handleReader struct{ h windows.Handle }

func (r handleReader) Read(p []byte) (int, error) {
	var n uint32
	err := windows.ReadFile(r.h, p, &n, nil)
	if n > 0 {
		return int(n), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

func writeAllHandle(h windows.Handle, b []byte) error {
	for len(b) > 0 {
		var n uint32
		if err := windows.WriteFile(h, b, &n, nil); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("short write on pipe")
		}
		b = b[n:]
	}
	return nil
}

// TestWindowsNamedPipeRoundtrip stands up a real named-pipe server
// (the Discord side) and verifies dialPipePath's CreateFile-backed
// connection carries framed IPC in both directions.
func TestWindowsNamedPipeRoundtrip(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\discord-ipc-go-test-%d-%d`, os.Getpid(), time.Now().UnixNano()%100000000)
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	serverHandle, err := windows.CreateNamedPipe(
		namePtr,
		windows.PIPE_ACCESS_DUPLEX,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT,
		windows.PIPE_UNLIMITED_INSTANCES,
		65536, 65536, 0, nil,
	)
	if err != nil {
		t.Skipf("CreateNamedPipe unavailable in this environment: %v", err)
	}
	defer windows.CloseHandle(serverHandle)

	connectErr := make(chan error, 1)
	go func() {
		err := windows.ConnectNamedPipe(serverHandle, nil)
		if err == windows.ERROR_PIPE_CONNECTED {
			err = nil
		}
		connectErr <- err
	}()

	conn, err := dialPipePath(name, 3*time.Second)
	if err != nil {
		t.Fatalf("dialPipePath(%s): %v", name, err)
	}
	defer conn.Close()

	select {
	case err := <-connectErr:
		if err != nil {
			t.Fatalf("ConnectNamedPipe: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ConnectNamedPipe")
	}

	type frameResult struct {
		opcode  uint32
		payload []byte
		err     error
	}
	serverFrames := make(chan frameResult, 1)
	go func() {
		opcode, payload, err := DecodeFrame(handleReader{serverHandle})
		serverFrames <- frameResult{opcode, payload, err}
	}()

	// Client -> server.
	writeDone := make(chan error, 1)
	go func() {
		_, err := conn.Write(EncodeFrame(OpHandshake, []byte(`{"v":1,"client_id":"123"}`)))
		writeDone <- err
	}()
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("client write: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out on client write")
	}
	select {
	case fr := <-serverFrames:
		if fr.err != nil || fr.opcode != OpHandshake || string(fr.payload) != `{"v":1,"client_id":"123"}` {
			t.Fatalf("server read = opcode=%d payload=%s err=%v", fr.opcode, fr.payload, fr.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server to read handshake")
	}

	// Server -> client.
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- writeAllHandle(serverHandle, EncodeFrame(OpFrame, []byte(`{"cmd":"DISPATCH","evt":"READY","data":{}}`)))
	}()
	clientFrames := make(chan frameResult, 1)
	go func() {
		opcode, payload, err := DecodeFrame(conn)
		clientFrames <- frameResult{opcode, payload, err}
	}()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatalf("server write: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out writing READY from server")
	}
	select {
	case fr := <-clientFrames:
		if fr.err != nil || fr.opcode != OpFrame || string(fr.payload) != `{"cmd":"DISPATCH","evt":"READY","data":{}}` {
			t.Fatalf("client read = opcode=%d payload=%s err=%v", fr.opcode, fr.payload, fr.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for client to read READY")
	}
}
