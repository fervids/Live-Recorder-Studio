package server

import (
	"os"
	"testing"
)

// The default output folder is under the user's home, and starting the state
// tidies it, so tests must never see the real one.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "lrs-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("USERPROFILE", home)
	os.Setenv("HOME", home)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
