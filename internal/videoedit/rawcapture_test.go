package videoedit

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOptimizeAndRepairRefuseRawCaptures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "TK_alice_flv.mp4")
	if err := os.WriteFile(path, []byte("FLV raw capture"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Optimize(context.Background(), "ffmpeg", path); err == nil {
		t.Error("Optimize accepted a raw capture")
	}
	if _, err := Repair(context.Background(), "ffmpeg", path); err == nil {
		t.Error("Repair accepted a raw capture")
	}
	if got, _ := os.ReadFile(path); string(got) != "FLV raw capture" {
		t.Error("the raw capture was changed")
	}
}
