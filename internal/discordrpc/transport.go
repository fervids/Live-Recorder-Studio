package discordrpc

import (
	"fmt"
	"strings"
)

// pipePathsFor mirrors _pipe_paths: on Windows the slots are
// \\.\pipe\discord-ipc-0 … -9; elsewhere they are
// <runtime-dir>/discord-ipc-0 … -9 where the runtime dir is
// $XDG_RUNTIME_DIR or /tmp. (Python has no ~/.config or snap/flatpak
// paths, so neither does this port.) Kept platform-agnostic and
// pure so both shapes are unit-testable on any host.
func pipePathsFor(windows bool, runtimeDir string) []string {
	paths := make([]string, 0, pipeSlotCount)
	for i := 0; i < pipeSlotCount; i++ {
		if windows {
			paths = append(paths, fmt.Sprintf(`\\.\pipe\discord-ipc-%d`, i))
			continue
		}
		dir := runtimeDir
		if dir == "" {
			dir = "/tmp"
		}
		dir = strings.TrimRight(dir, "/")
		paths = append(paths, fmt.Sprintf("%s/discord-ipc-%d", dir, i))
	}
	return paths
}
