# MyGo port — Phase 0 spikes

Throwaway de-risking spikes for `docs/research-mygo-port.md` (Option B: Go
backend + existing web frontend). Results are recorded in that document;
this folder is the evidence and the rerun recipe. Nothing here ships.

> Python tooling removed in the Go-only cleanup: the `pyprobe.py`,
> `difftest.py` and `pyserver.py` probes referenced below no longer exist
> (recoverable from git history). The Go probes in each subfolder remain.

| Folder | Spike | Run |
|---|---|---|
| `s1-impersonate/` | TLS/browser impersonation vs TikTok | `python pyprobe.py --cookies biggest`, then build `s1probe.exe` and run `-mode utls/-mode std` with/without `-cookies biggest|none`, `-headers none`, `-roomid <id>` |
| `s3-normalizer/` | FLV timestamp normaliser differential port | `go build -o normfilter.exe . && python difftest.py` |
| `s4-sqlite/` | Pure-Go SQLite (modernc) on the real app DB | `go build -o s4probe.exe . && .\s4probe.exe` (reads `%LOCALAPPDATA%\TikTokLiveRecorder\gui_state.sqlite3` read-only; writes only to a temp copy) |
| `s2-mygo/` | MyGo window + tray in front of the current Python backend | start `../pyserver.py` (server-only backend, writes `../port.txt`), then `go build -tags e2e -o s2app.exe .`, run with `MYGO_AUTOMATION=<path>.sock`, drive with `mygo-automation` |
| `pyserver.py` | The current backend without a window (shared by S2) | `python pyserver.py` |

Prerequisites on this machine: Go 1.27.5 (installed per-user under
`%LOCALAPPDATA%\Programs\go`), MyGo `v1.0.0-beta.13` (pinned in
`s2-mygo/go.mod`), and the app's own environment for `pyserver.py`.

Cookie values are read from the user's existing profiles in memory only and
are never printed by any spike. `preview.json` / screenshots / sockets from
runs are gitignored.
