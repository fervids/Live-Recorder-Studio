package videoedit

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

// isFaststart mirrors AppState._is_faststart (state.py:3588): true when the
// MP4 moov box appears before mdat, scanning only box headers (8 MiB cap).
// Local copy of recordings' helper (unexported there).
func isFaststart(path string) bool {
	fh, err := os.Open(path)
	if err != nil {
		return false
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return false
	}
	size := st.Size()
	var off int64
	for off+8 <= size && off < 8*1024*1024 {
		if _, err := fh.Seek(off, io.SeekStart); err != nil {
			return false
		}
		head := make([]byte, 8)
		if _, err := io.ReadFull(fh, head); err != nil {
			break
		}
		boxSize := int64(binary.BigEndian.Uint32(head[:4]))
		typ := string(head[4:8])
		if boxSize == 1 {
			ext := make([]byte, 8)
			if _, err := io.ReadFull(fh, ext); err != nil {
				break
			}
			boxSize = int64(binary.BigEndian.Uint64(ext))
		}
		if boxSize < 8 {
			break
		}
		if typ == "moov" {
			return true
		}
		if typ == "mdat" {
			return false
		}
		off += boxSize
	}
	return false
}

func checkMP4File(path string) error {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return trimErr("Source file does not exist")
	}
	if !strings.EqualFold(filepath.Ext(path), ".mp4") {
		return trimErr("Recording must be an .mp4 file")
	}
	// ffmpeg reads only the first connection of a raw capture and still reports
	// success, so replacing the file with its output would lose footage.
	if recordings.IsRawCapture(path) {
		return trimErr("This recording was interrupted. Restart the app to finish it")
	}
	return nil
}

// Optimize mirrors AppState.optimize_recording (state.py:3622): remux with
// +faststart via a unique .faststart.*.tmp.mp4 sibling, atomically replacing the
// original. Already-faststart files are a no-op success. Python's
// safe-path/pending-delete/active guards and its failure logging are the
// caller's job; here failures are TrimErrors and the temp file is removed.
func Optimize(ctx context.Context, ffmpegPath, path string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := checkMP4File(path); err != nil {
		return err
	}
	if isFaststart(path) {
		return nil
	}
	ffmpeg := ffconv.ResolveFFmpeg(ffmpegPath)
	stem := filepath.Base(path)
	stem = stem[:len(stem)-len(filepath.Ext(stem))]
	// Unique .tmp.mp4 sibling: avoids collisions with concurrent optimizers
	// while staying excluded from the recordings listing.
	tmpFile, err := os.CreateTemp(filepath.Dir(path), "."+stem+".faststart.*.tmp.mp4")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	_ = tmpFile.Close()
	_ = os.Chmod(tmp, 0o644)
	args := buildOptimizeArgs(ffmpeg, path, tmp)
	if err := runFFmpegSimple(ctx, args, OptimizeTimeout, "optimizing"); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	st, err := os.Stat(tmp)
	if err != nil || st.Size() < 1024 {
		_ = os.Remove(tmp)
		return trimErr("ffmpeg failed while optimizing")
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return trimErr("ffmpeg failed while optimizing")
	}
	return nil
}

func buildOptimizeArgs(ffmpeg, path, tmp string) []string {
	// state.py:3634-3637.
	return []string{
		ffmpeg, "-y", "-loglevel", "error", "-i", path,
		"-c", "copy", "-movflags", "+faststart", tmp,
	}
}

// Repair mirrors AppState.repair_timestamps (state.py:3808): re-encode onto
// a continuous timeline (setpts/asetpts) via a .repair.tmp.mp4 sibling,
// replacing the original in place, and returns the final path (the input
// path, now repaired). Encoder resolution matches Python's
// resolve_encoder("auto") subject to the libx264 fallback noted in Trim.
// Python's safe-path/pending-delete guards stay with the caller; failures
// remove the temp file and return a TrimError.
func Repair(ctx context.Context, ffmpegPath, path string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := checkMP4File(path); err != nil {
		return "", err
	}
	ffmpeg := ffconv.ResolveFFmpeg(ffmpegPath)
	encoder := "libx264"
	if detected, err := ffconv.ResolveEncoder("auto", ffmpeg); err == nil && detected != "" {
		encoder = detected
	}
	tmp := withExt(path, ".repair.tmp.mp4") // state.py:3819
	args := buildRepairArgs(ffmpeg, path, tmp, encoder)
	if err := runFFmpegSimple(ctx, args, RepairTimeout, "repairing"); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	st, err := os.Stat(tmp)
	if err != nil || st.Size() < 1024 {
		_ = os.Remove(tmp)
		return "", trimErr("ffmpeg failed while repairing")
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", trimErr("ffmpeg failed while repairing")
	}
	return path, nil
}

func buildRepairArgs(ffmpeg, path, tmp, encoder string) []string {
	// state.py:3823-3828 (encoder_args at the default crf=23).
	args := []string{
		ffmpeg, "-y", "-loglevel", "error", "-i", path,
		"-vf", "setpts=N/FRAME_RATE/TB", "-af", "asetpts=N/SR/TB",
	}
	args = append(args, h264EncoderArgs(encoder, 23)...)
	args = append(args, "-c:a", "aac", "-movflags", "+faststart", tmp)
	return args
}
