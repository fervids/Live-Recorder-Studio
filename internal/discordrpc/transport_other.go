//go:build !windows

package discordrpc

import (
	"net"
	"os"
	"time"
)

func pipePaths() []string {
	return pipePathsFor(false, os.Getenv("XDG_RUNTIME_DIR"))
}

func dialPipePath(path string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", path, timeout)
}
