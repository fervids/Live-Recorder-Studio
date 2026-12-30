package flvstitch

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	tAudio  = 8
	tVideo  = 9
	tScript = 18
	tHeader = "FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"
)

func tag(tagType byte, ts int, body []byte) []byte {
	size := len(body)
	out := make([]byte, 0, tagHdrSize+size+prevTagSz)
	out = append(out, tagType, byte(size>>16), byte(size>>8), byte(size),
		byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24), 0, 0, 0)
	out = append(out, body...)
	out = append(out, byte((tagHdrSize+size)>>24), byte((tagHdrSize+size)>>16),
		byte((tagHdrSize+size)>>8), byte(tagHdrSize+size))
	return out
}

func meta(name string, ts int) []byte {
	if name == "" {
		name = "onMetaData"
	}
	body := append([]byte{0x02, 0, byte(len(name))}, []byte(name)...)
	return tag(tScript, ts, body)
}

func audioConfig(ts int) []byte { return tag(tAudio, ts, []byte{0xaf, 0x00, 0x12, 0x10}) }
func videoConfig(config string, ts int) []byte {
	return tag(tVideo, ts, append([]byte{0x17, 0x00, 0, 0, 0}, []byte(config)...))
}
func audio(ts int) []byte {
	return tag(tAudio, ts, append([]byte{0xaf, 0x01}, []byte(fmt.Sprintf("a%d", ts))...))
}
func video(ts int, key bool, payload string) []byte {
	first := byte(0x27)
	if key {
		first = 0x17
	}
	if payload == "" {
		payload = fmt.Sprintf("v%d", ts)
	}
	return tag(tVideo, ts, append([]byte{first, 0x01, 0, 0, 0}, []byte(payload)...))
}
func endOfSequence(ts int) []byte { return tag(tVideo, ts, []byte{0x17, 0x02, 0, 0, 0}) }
func preamble(config string) []byte {
	out := append([]byte(tHeader), meta("", 0)...)
	out = append(out, audioConfig(0)...)
	return append(out, videoConfig(config, 0)...)
}
func frames(start, end, step, keyEvery int, payload string) []byte {
	var out []byte
	for ts := start; ts < end; ts += step {
		key := (ts-start)%keyEvery == 0
		out = append(out, video(ts, key, fmt.Sprintf("v%d%s", ts, payload))...)
		out = append(out, audio(ts+5)...)
	}
	return out
}

type flvTag struct {
	kind byte
	ts   int
	body []byte
}

func parseFLV(t *testing.T, data []byte) []flvTag {
	t.Helper()
	if len(data) < flvHdrSize || string(data[:flvHdrSize]) != tHeader {
		t.Fatalf("invalid stitched FLV header: %q", data[:min(len(data), flvHdrSize)])
	}
	pos := flvHdrSize
	var out []flvTag
	for pos < len(data) {
		if pos+tagHdrSize > len(data) {
			t.Fatalf("short tag header at %d", pos)
		}
		size := be24(data[pos+1 : pos+4])
		ts := be24(data[pos+4:pos+7]) | int(data[pos+7])<<24
		end := pos + tagHdrSize + size + prevTagSz
		if end > len(data) {
			t.Fatalf("short tag body at %d", pos)
		}
		if prev := be32(data[end-prevTagSz : end]); prev != uint(tagHdrSize+size) {
			t.Fatalf("bad PreviousTagSize at %d: %d", pos, prev)
		}
		out = append(out, flvTag{data[pos], ts, append([]byte(nil), data[pos+tagHdrSize:pos+tagHdrSize+size]...)})
		pos = end
	}
	return out
}

func mediaTS(tags []flvTag, kind byte) []int {
	var out []int
	for _, tg := range tags {
		if tg.kind == kind && len(tg.body) >= 2 && tg.body[1] == 1 {
			out = append(out, tg.ts)
		}
	}
	return out
}

func writeSrc(t *testing.T, parts ...[]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "TK_user_flv.mp4")
	if err := os.WriteFile(path, bytes.Join(parts, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func stitchParts(t *testing.T, parts ...[]byte) (*StitchReport, []byte) {
	t.Helper()
	src := writeSrc(t, parts...)
	plan, err := PlanFLVStitch(src)
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil || plan.Report.Connections < 2 {
		if plan == nil {
			return nil, nil
		}
		return &plan.Report, nil
	}
	var out bytes.Buffer
	if err := WriteFLVStitch(src, plan, &out); err != nil {
		t.Fatal(err)
	}
	return &plan.Report, out.Bytes()
}

func TestPlanSingleConnectionAndNonFLV(t *testing.T) {
	src := writeSrc(t, append(preamble("avcC"), frames(1_531_000, 1_533_000, 40, 1000, "")...))
	plan, err := PlanFLVStitch(src)
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil || plan.Parts != 1 || plan.Report.Connections != 1 ||
		plan.Report.Duration == nil || *plan.Report.Duration != 1.965 || len(plan.Report.Problems) != 0 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	notFLV := writeSrc(t, append([]byte{0x47}, make([]byte, 500)...))
	plan, err = PlanFLVStitch(notFLV)
	if err != nil || plan != nil {
		t.Fatalf("non-FLV: plan=%v err=%v", plan, err)
	}
	empty := writeSrc(t, preamble("avcC"), preamble("avcC"))
	plan, err = PlanFLVStitch(empty)
	if err != nil || plan.Report.Connections != 0 ||
		!reflect.DeepEqual(plan.Report.Problems, []string{"the recording holds no audio or video frames"}) {
		t.Fatalf("empty: plan=%+v err=%v", plan, err)
	}
}

func TestReconnectCutsResentFrames(t *testing.T) {
	first := append(preamble("avcC"), frames(1_000, 3_000, 40, 1000, "")...)
	second := append(preamble("avcC"), frames(2_000, 5_000, 40, 1000, "")...)
	report, out := stitchParts(t, first, second)
	want := append(preamble("avcC"), frames(1_000, 2_000, 40, 1000, "")...)
	want = append(want, frames(2_000, 5_000, 40, 1000, "")...)
	if !bytes.Equal(out, want) {
		t.Fatalf("stitched bytes differ (got %d, want %d)", len(out), len(want))
	}
	if report.Connections != 2 || report.ResentMS != 965 || report.Duration == nil || *report.Duration != 3.965 || len(report.Problems) != 0 {
		t.Fatalf("report = %+v", report)
	}
}

func TestResendInsideConnection(t *testing.T) {
	for _, extra := range [][]byte{nil, meta("", 0), append(meta("", 0), append(audioConfig(0), videoConfig("avcC", 0)...)...)} {
		recording := append(preamble("avcC"), frames(1_000, 3_000, 40, 1000, "")...)
		recording = append(recording, extra...)
		recording = append(recording, frames(2_000, 5_000, 40, 1000, "")...)
		report, out := stitchParts(t, recording)
		want := append(preamble("avcC"), frames(1_000, 2_000, 40, 1000, "")...)
		want = append(want, frames(2_000, 5_000, 40, 1000, "")...)
		if !bytes.Equal(out, want) {
			t.Errorf("extra=%d: stitched bytes differ", len(extra))
		}
		if report.Connections != 2 || report.ResentMS != 965 {
			t.Errorf("extra=%d: report = %+v", len(extra), report)
		}
	}
}

func TestTimestampRestartsAndLongResends(t *testing.T) {
	first := append(preamble("avcC"), frames(60_000, 80_000, 40, 1000, "")...)
	second := append(preamble("avcC"), frames(66_500, 90_000, 40, 1000, "")...)
	report, _ := stitchParts(t, first, second)
	if report.Restarts != 1 || !strings.Contains(strings.Join(report.Problems, "; "), "13.5s back") {
		t.Fatalf("restart report = %+v", report)
	}
	shortFirst := append(preamble("avcC"), frames(0, 9_000, 40, 1000, "")...)
	shortSecond := append(preamble("avcC"), frames(0, 9_000, 40, 1000, "")...)
	report, _ = stitchParts(t, shortFirst, shortSecond)
	if report.Restarts != 0 || len(report.Problems) != 1 ||
		report.Problems[0] != "a reconnect went 9.0s back, which may have been a timestamp restart" {
		t.Fatalf("long resend report = %+v", report)
	}
}

func TestLeftOutMediaAndCutProblems(t *testing.T) {
	first := append(preamble("avcC"), frames(1_000, 5_000, 40, 1000, "")...)
	second := append(preamble("avcC"), frames(12_000, 13_000, 40, 1000, "")...)
	third := append(preamble("avcC"), frames(10_000, 12_900, 40, 1000, "")...)
	report, _ := stitchParts(t, first, second, third)
	if !reflect.DeepEqual(report.Problems, []string{"a reconnect was left out although it holds media the others lack"}) {
		t.Fatalf("left-out report = %+v", report.Problems)
	}
	wholeFirst := append(preamble("avcC"), frames(1_000, 5_000, 40, 1000, "")...)
	holed := append(preamble("avcC"), frames(2_000, 3_000, 40, 1000, "")...)
	holed = append(holed, frames(4_500, 6_000, 40, 1000, "")...)
	report, _ = stitchParts(t, wholeFirst, holed)
	if !reflect.DeepEqual(report.Problems, []string{"a connection was cut back to a reconnect that lacks its media"}) {
		t.Fatalf("cut report = %+v", report.Problems)
	}
}

func TestBrokenTagsAndExtendedTimestamps(t *testing.T) {
	start := 0x01_00_00_00 + 1_000
	first := append(preamble("avcC"), frames(start, start+2_000, 40, 1000, "")...)
	second := append(preamble("avcC"), frames(start+1_000, start+3_000, 40, 1000, "")...)
	_, out := stitchParts(t, first, second)
	var want []int
	for ts := start; ts < start+3_000; ts += 40 {
		want = append(want, ts)
	}
	if got := mediaTS(parseFLV(t, out), tVideo); !reflect.DeepEqual(got, want) {
		t.Fatalf("extended timestamps = %v", got)
	}

	// A broken PreviousTagSize causes unreadable bytes to be skipped and reported.
	broken := frames(2_000, 3_000, 40, 1000, "")
	broken[len(broken)-1] ^= 0xff
	first = append(append(preamble("avcC"), frames(1_000, 2_000, 40, 1000, "")...), broken...)
	first = append(first, frames(3_000, 4_000, 40, 1000, "")...)
	second = append(preamble("avcC"), frames(3_960, 5_000, 40, 1000, "")...)
	report, _ := stitchParts(t, first, second)
	skipped := len(audio(2_965)) + len(frames(3_000, 4_000, 40, 1000, ""))
	if len(report.Problems) == 0 || report.Problems[0] != fmt.Sprintf("%d bytes of unreadable data were skipped", skipped) {
		t.Fatalf("broken tag problems = %+v", report.Problems)
	}
}

func TestSetupMetadataAndEnhancedFLV(t *testing.T) {
	first := append(preamble("avcC"), frames(1_000, 2_000, 40, 1000, "")...)
	first = append(first, meta("", 0)...)
	first = append(first, meta("onCuePoint", 1_500)...)
	second := append(preamble("avcC"), frames(2_000, 3_000, 40, 1000, "")...)
	second = append(second, meta("onCuePoint", 0)...)
	_, out := stitchParts(t, first, second)
	tags := parseFLV(t, out)
	scripts := [][2]interface{}{}
	for _, tg := range tags {
		if tg.kind == tScript {
			scripts = append(scripts, [2]interface{}{tg.ts, string(tg.body[3:])})
		}
	}
	wantScripts := [][2]interface{}{{0, "onMetaData"}, {1_965, "onCuePoint"}, {2_965, "onCuePoint"}}
	if !reflect.DeepEqual(scripts, wantScripts) {
		t.Fatalf("scripts = %v, want %v", scripts, wantScripts)
	}

	hevc := func(ts int, packet byte, key bool, payload string) []byte {
		frameType := byte(2)
		if key {
			frameType = 1
		}
		body := append([]byte{0x80 | frameType<<4 | packet, 'h', 'v', 'c', '1'}, []byte(payload)...)
		return tag(tVideo, ts, body)
	}
	connection := func(start, end int) []byte {
		out := append([]byte(tHeader), meta("", 0)...)
		out = append(out, hevc(0, 0, true, "hvcC")...)
		for ts := start; ts < end; ts += 40 {
			out = append(out, hevc(ts, 1, ts%1000 == 0, "")...)
		}
		return append(out, hevc(end, 2, false, "")...)
	}
	_, out = stitchParts(t, connection(1_000, 3_000), connection(2_000, 4_000))
	packetTypes := []byte{}
	var coded []int
	for _, tg := range parseFLV(t, out) {
		if tg.kind == tVideo {
			packetTypes = append(packetTypes, tg.body[0]&0x0f)
			if tg.body[0]&0x0f == 1 {
				coded = append(coded, tg.ts)
			}
		}
	}
	starts, ends := 0, 0
	for _, p := range packetTypes {
		if p == 0 {
			starts++
		}
		if p == 2 {
			ends++
		}
	}
	if starts != 1 || ends != 0 {
		t.Fatalf("enhanced FLV setup counts = %d, %d", starts, ends)
	}
	var wantCoded []int
	for ts := 1_000; ts < 4_000; ts += 40 {
		wantCoded = append(wantCoded, ts)
	}
	if !reflect.DeepEqual(coded, wantCoded) {
		t.Fatalf("enhanced FLV coded timestamps = %v", coded)
	}
}

func TestCodecChangeAndShrinkingFile(t *testing.T) {
	src := writeSrc(t, append(preamble("avcC"), frames(1_000, 2_000, 40, 1000, "")...))
	srcBytes, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	hevcConfig := tag(tVideo, 2_000, append([]byte{0x1c, 0, 0, 0, 0}, []byte("hvcC")...))
	hevcFrame := tag(tVideo, 2_000, append([]byte{0x1c, 1, 0, 0, 0}, []byte("v2000")...))
	srcBytes = append(srcBytes, hevcConfig...)
	srcBytes = append(srcBytes, hevcFrame...)
	if err := os.WriteFile(src, srcBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanFLVStitch(src)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.VideoCodecs[flvAVC] || !plan.VideoCodecs[FLVHEVC] ||
		!reflect.DeepEqual(plan.Report.Problems, []string{"its video changes codec mid-stream and the MP4 holds only the first one"}) {
		t.Fatalf("codec plan = %+v", plan)
	}

	two := append(preamble("avcC"), frames(1_000, 3_000, 40, 1000, "")...)
	two = append(two, preamble("avcC")...)
	two = append(two, frames(2_000, 5_000, 40, 1000, "")...)
	src2 := writeSrc(t, two)
	plan2, err := PlanFLVStitch(src2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, two[:len(two)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFLVStitch(src2, plan2, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error when recording shrank after planning")
	}
}

func TestFrameHelpersProduceValidTags(t *testing.T) {
	tags := parseFLV(t, append(preamble("avcC"), frames(1_000, 1_200, 40, 1000, "")...))
	if len(tags) < 10 || string(tags[0].body[3:]) != "onMetaData" {
		t.Fatalf("unexpected fixture tags: %d", len(tags))
	}
}
