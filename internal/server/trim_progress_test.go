package server

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// A trim longer than the 4s wait must still hand the UI its job, and the
// background entry must carry the real outcome.
func TestSlowTrimPublishesItsJob(t *testing.T) {
	ts, srv, clip := newRecordingsServerState(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LRS_SLOW_FFMPEG", "1") // TestMain turns this binary into a slow, failing ffmpeg
	srv.State.ApplySettings(map[string]any{"ffmpeg_path": exe})

	code, out, _ := call(t, ts, "POST", "/api/video/trim",
		fmt.Sprintf(`{"path":%q,"start":0.1,"end":0.7,"mode":"fast"}`, clip))
	token, _ := out["token"].(string)
	job, _ := out["job"].(map[string]any)
	if code != 202 || token == "" || job["id"] == nil {
		t.Fatalf("slow trim = %d %v, want its job id", code, out)
	}
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := srv.heavySnapshot(token)
		if snap["finished"] != nil {
			if snap["status"] != "error" || snap["error"] == nil {
				t.Fatalf("failed trim reported as %v", snap)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("trim never finished")
}
