package discordrpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Frame codec

func TestEncodeFrameGolden(t *testing.T) {
	payload := []byte(`{"v":1,"client_id":"123"}`)
	got := EncodeFrame(OpHandshake, payload)
	want := []byte{
		0x00, 0x00, 0x00, 0x00, // opcode 0, little-endian
		0x19, 0x00, 0x00, 0x00, // length 25, little-endian
	}
	want = append(want, payload...)
	if !bytes.Equal(got, want) {
		t.Fatalf("EncodeFrame(handshake) = % x\nwant % x", got, want)
	}

	if got, want := EncodeFrame(OpPing, nil), []byte{3, 0, 0, 0, 0, 0, 0, 0}; !bytes.Equal(got, want) {
		t.Fatalf("EncodeFrame(ping, nil) = % x, want % x", got, want)
	}
	if got, want := EncodeFrame(OpPong, []byte("hi")), []byte{4, 0, 0, 0, 2, 0, 0, 0, 'h', 'i'}; !bytes.Equal(got, want) {
		t.Fatalf("EncodeFrame(pong) = % x, want % x", got, want)
	}
}

func TestDecodeFrameRoundtrip(t *testing.T) {
	cases := []struct {
		opcode  uint32
		payload []byte
	}{
		{OpHandshake, []byte(`{"v":1,"client_id":"1581849652481753111"}`)},
		{OpFrame, []byte(`{"cmd":"SET_ACTIVITY"}`)},
		{OpPing, []byte{}},
		{OpPong, []byte{0x00, 0xff, 0x10}},
	}
	var stream bytes.Buffer
	for _, tc := range cases {
		stream.Write(EncodeFrame(tc.opcode, tc.payload))
	}
	for _, tc := range cases {
		opcode, payload, err := DecodeFrame(&stream)
		if err != nil {
			t.Fatalf("DecodeFrame: %v", err)
		}
		if opcode != tc.opcode || !bytes.Equal(payload, tc.payload) {
			t.Fatalf("roundtrip = (%d, %q), want (%d, %q)", opcode, payload, tc.opcode, tc.payload)
		}
	}
	if _, _, err := DecodeFrame(&stream); !errors.Is(err, io.EOF) {
		t.Fatalf("DecodeFrame(empty) err = %v, want io.EOF", err)
	}
}

func TestDecodeFrameErrors(t *testing.T) {
	if _, _, err := DecodeFrame(bytes.NewReader([]byte{1, 0, 0})); err == nil {
		t.Fatal("short header: want error")
	}
	// Header announcing 3 bytes, only 1 present.
	short := append([]byte{1, 0, 0, 0, 3, 0, 0, 0}, 'x')
	if _, _, err := DecodeFrame(bytes.NewReader(short)); err == nil {
		t.Fatal("short payload: want error")
	}
	// Header announcing more than MaxFrame is rejected outright.
	var hdr [8]byte
	hdr[0] = 1
	v := uint32(MaxFrame + 1)
	hdr[4] = byte(v)
	hdr[5] = byte(v >> 8)
	hdr[6] = byte(v >> 16)
	hdr[7] = byte(v >> 24)
	if _, _, err := DecodeFrame(bytes.NewReader(hdr[:])); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized frame err = %v, want ErrFrameTooLarge", err)
	}
}

// ---------------------------------------------------------------------------
// Pipe paths (both platform shapes, via the pure helper)

func TestPipePathsFor(t *testing.T) {
	win := pipePathsFor(true, "")
	if len(win) != 10 || win[0] != `\\.\pipe\discord-ipc-0` || win[9] != `\\.\pipe\discord-ipc-9` {
		t.Fatalf("windows paths = %v", win)
	}
	for _, tc := range []struct {
		runtimeDir string
		wantFirst  string
	}{
		{"", "/tmp/discord-ipc-0"},
		{"/run/user/1000", "/run/user/1000/discord-ipc-0"},
		{"/run/user/1000/", "/run/user/1000/discord-ipc-0"},
	} {
		got := pipePathsFor(false, tc.runtimeDir)
		if len(got) != 10 || got[0] != tc.wantFirst || got[9] != strings.TrimSuffix(tc.wantFirst, "-0")+"-9" {
			t.Fatalf("unix paths(%q) = %v, want first %q", tc.runtimeDir, got, tc.wantFirst)
		}
	}
}

// ---------------------------------------------------------------------------
// Pure helpers

func TestTruncateTextAndTimestamps(t *testing.T) {
	if got := truncateText("  hello  ", 120); got != "hello" {
		t.Fatalf("strip = %q", got)
	}
	long := truncateText(strings.Repeat("x", 200), 120)
	if len(long) != 120 || !strings.HasSuffix(long, "…") || !strings.HasPrefix(long, "Recording") && !strings.HasPrefix(long, "xxx") {
		t.Fatalf("long ascii truncate len=%d %q", len(long), long)
	}
	multi := truncateText(strings.Repeat("é", 100), 120)
	if len(multi) > 120 || !utf8.ValidString(multi) || !strings.HasSuffix(multi, "…") {
		t.Fatalf("multibyte truncate len=%d valid=%v %q", len(multi), utf8.ValidString(multi), multi)
	}
	if got := truncateText(strings.Repeat("y", 40), 32); len(got) != 32 || !strings.HasSuffix(got, "…") {
		t.Fatalf("32-byte truncate len=%d %q", len(got), got)
	}

	for _, tc := range []struct {
		epoch float64
		want  int64
	}{
		{0, 0},
		{-5, 0},
		{1700000000.123, 1700000000123},
		{1700000000, 1700000000000},
	} {
		if got := timestampsStartMs(tc.epoch); got != tc.want {
			t.Fatalf("timestampsStartMs(%v) = %d, want %d", tc.epoch, got, tc.want)
		}
	}
}

func TestUUIDFormat(t *testing.T) {
	if got := formatUUID([16]byte{}); got != "00000000-0000-4000-8000-000000000000" {
		t.Fatalf("zero uuid = %q", got)
	}
	u := newUUIDString()
	if len(u) != 36 || u[8] != '-' || u[13] != '-' || u[18] != '-' || u[23] != '-' || u[14] != '4' ||
		!strings.ContainsRune("89ab", rune(u[19])) {
		t.Fatalf("newUUIDString = %q", u)
	}
}

func TestActivityMarshalSimpleShape(t *testing.T) {
	act := Activity{
		Details:    "Recording @bob",
		State:      "Capturing the stream",
		LargeImage: "logo",
		LargeText:  "Live Recorder Studio",
		SmallImage: "live",
		SmallText:  "Recording",
		Buttons: []Button{
			{Label: "GitHub repository", URL: RepoURL},
			{Label: "View @bob on TikTok", URL: "https://www.tiktok.com/@bob"},
			{Label: "Dropped third button", URL: "https://example.com"},
			{Label: "", URL: "https://example.com/no-label"},
		},
		StartEpoch: 1700000000123,
	}
	want := `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","small_image":"live","small_text":"Recording"},` +
		`"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"},` +
		`{"label":"View @bob on TikTok","url":"https://www.tiktok.com/@bob"}],` +
		`"details":"Recording @bob","state":"Capturing the stream","timestamps":{"start":1700000000123}}`
	if got := canonicalJSON(t, act); got != canonicalString(t, want) {
		t.Fatalf("simple activity JSON =\n%s\nwant\n%s", got, canonicalString(t, want))
	}

	if got := canonicalJSON(t, Activity{Details: "x"}); got != `{"details":"x"}` {
		t.Fatalf("details-only activity = %s", got)
	}
}

// ---------------------------------------------------------------------------
// BuildActivity golden tests. Expected literals are the canonical
// (sorted-keys, compact) JSON Python's build_activity produces for the
// same inputs, captured by running discord_rpc.build_activity.

func canonicalJSON(t *testing.T, v any) string {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return canonicalString(t, string(body))
}

func canonicalString(t *testing.T, s string) string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal([]byte(s), &decoded); err != nil {
		t.Fatalf("unmarshal %q: %v", s, err)
	}
	body, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	return string(body)
}

func TestBuildActivityGolden(t *testing.T) {
	cases := []struct {
		name string
		opts BuildActivityOptions
		want string
	}{
		{
			name: "recording-single",
			opts: BuildActivityOptions{
				Recordings:    []ActivityJob{{Username: "bob", StartedAt: 1700000000.123, Status: "recording"}},
				MaxConcurrent: 9,
				Now:           1700000009.0,
			},
			want: `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio","small_image":"live","small_text":"Recording"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"},{"label":"View @bob on TikTok","url":"https://www.tiktok.com/@bob"}],"details":"Recording @bob","details_url":"https://www.tiktok.com/@bob","instance":false,"state":"Capturing the stream","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":2,"timestamps":{"start":1700000000123},"type":0}`,
		},
		{
			name: "recording-multi-party-earliest-first",
			opts: BuildActivityOptions{
				Recordings: []ActivityJob{
					{Username: "alice", StartedAt: 1700000001.0, Status: "recording"},
					{Username: "bob", StartedAt: 1700000000.0, Status: "recording"},
				},
				MaxConcurrent: 9,
				Now:           1700000009.0,
			},
			want: `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio","small_image":"live","small_text":"Recording"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"}],"details":"Recording 2 creators","details_url":"https://github.com/fervids/TikTokLiveRecorderStudio","instance":false,"party":{"id":"tiktok-live-recorder-recordings","size":[2,9]},"state":"Multi-recording session","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":2,"timestamps":{"start":1700000000000},"type":0}`,
		},
		{
			name: "converting",
			opts: BuildActivityOptions{
				Converting: []ActivityJob{{Username: "carol", StartedAt: 1700000002.5, Status: "converting"}},
				Now:        1700000009.0,
			},
			want: `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio","small_image":"live","small_text":"Converting"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"}],"details":"Converting @carol's recording","details_url":"https://www.tiktok.com/@carol","instance":false,"state":"Finishing the MP4","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":2,"timestamps":{"start":1700000002500},"type":0}`,
		},
		{
			name: "watching",
			opts: BuildActivityOptions{
				Watching:  &Watching{Username: "dave", Since: 1700000003.0},
				LiveCount: 5,
				Now:       1700000009.0,
			},
			want: `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"},{"label":"View @dave on TikTok","url":"https://www.tiktok.com/@dave"}],"details":"Watching @dave","details_url":"https://www.tiktok.com/@dave","instance":false,"state":"Live preview","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":2,"timestamps":{"start":1700000003000},"type":0}`,
		},
		{
			name: "idle-live-count",
			opts: BuildActivityOptions{LiveCount: 3, Now: 1700000009.0},
			want: `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"}],"instance":false,"state":"3 creators live now","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":1,"type":0}`,
		},
		{
			name: "idle",
			opts: BuildActivityOptions{Now: 1700000009.0},
			want: `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"}],"instance":false,"state":"Browsing the Studio","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":1,"type":0}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := canonicalJSON(t, BuildActivity(tc.opts))
			if got != canonicalString(t, tc.want) {
				t.Fatalf("BuildActivity =\n%s\nwant\n%s", got, canonicalString(t, tc.want))
			}
		})
	}
}

func TestSetActivityPayloadGolden(t *testing.T) {
	act := BuildActivity(BuildActivityOptions{
		Recordings:    []ActivityJob{{Username: "bob", StartedAt: 1700000000.123, Status: "recording"}},
		MaxConcurrent: 9,
		Now:           1700000009.0,
	})
	// Mirrors _set_activity_payload with pid/nonce pinned.
	want := `{"args":{"activity":{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","large_url":"https://github.com/fervids/TikTokLiveRecorderStudio","small_image":"live","small_text":"Recording"},"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"},{"label":"View @bob on TikTok","url":"https://www.tiktok.com/@bob"}],"details":"Recording @bob","details_url":"https://www.tiktok.com/@bob","instance":false,"state":"Capturing the stream","state_url":"https://github.com/fervids/TikTokLiveRecorderStudio","status_display_type":2,"timestamps":{"start":1700000000123},"type":0},"pid":4242},"cmd":"SET_ACTIVITY","nonce":"fixed-nonce"}`
	got := canonicalJSON(t, newSetActivityRequest(&act, 4242, "fixed-nonce"))
	if got != canonicalString(t, want) {
		t.Fatalf("SET_ACTIVITY payload =\n%s\nwant\n%s", got, canonicalString(t, want))
	}

	// Clearing sends activity:null, exactly like Python's update(None).
	clearGot := canonicalJSON(t, newSetActivityRequest(nil, 4242, "fixed"))
	clearWant := `{"args":{"activity":null,"pid":4242},"cmd":"SET_ACTIVITY","nonce":"fixed"}`
	if clearGot != canonicalString(t, clearWant) {
		t.Fatalf("clear payload = %s, want %s", clearGot, canonicalString(t, clearWant))
	}
}

func TestBuildActivityTruncation(t *testing.T) {
	act := BuildActivity(BuildActivityOptions{
		Recordings: []ActivityJob{{Username: strings.Repeat("x", 200), StartedAt: 1700000000, Status: "recording"}},
		Now:        1700000009.0,
	})
	if len(act.Details) > 120 || !strings.HasSuffix(act.Details, "…") || !strings.HasPrefix(act.Details, "Recording @") {
		t.Fatalf("details truncated len=%d %q", len(act.Details), act.Details)
	}
	if len(act.Buttons) != 2 {
		t.Fatalf("buttons = %v", act.Buttons)
	}
	if len(act.Buttons[1].Label) > 32 || !strings.HasSuffix(act.Buttons[1].Label, "…") {
		t.Fatalf("button label len=%d %q", len(act.Buttons[1].Label), act.Buttons[1].Label)
	}
	// Python does not truncate details_url.
	if len(act.DetailsURL) < 200 {
		t.Fatalf("details_url truncated: len=%d", len(act.DetailsURL))
	}
}

// ---------------------------------------------------------------------------
// Fake Discord over net.Pipe

type fakeFrame struct {
	opcode  uint32
	payload []byte
	err     error
}

type fakeConn struct {
	server net.Conn
	frames chan fakeFrame
}

type fakeDiscord struct {
	accepts chan *fakeConn
	dials   atomic.Int32
}

func newFakeDiscord() *fakeDiscord {
	return &fakeDiscord{accepts: make(chan *fakeConn, 16)}
}

func (f *fakeDiscord) dial() (net.Conn, error) {
	f.dials.Add(1)
	clientSide, serverSide := net.Pipe()
	fc := &fakeConn{server: serverSide, frames: make(chan fakeFrame, 64)}
	f.accepts <- fc
	go func() {
		for {
			opcode, payload, err := DecodeFrame(serverSide)
			fc.frames <- fakeFrame{opcode: opcode, payload: payload, err: err}
			if err != nil {
				return
			}
		}
	}()
	return clientSide, nil
}

func (f *fakeDiscord) nextConn(t *testing.T) *fakeConn {
	t.Helper()
	select {
	case fc := <-f.accepts:
		return fc
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for client dial")
		return nil
	}
}

func (fc *fakeConn) nextFrame(t *testing.T) fakeFrame {
	t.Helper()
	select {
	case fr := <-fc.frames:
		return fr
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for frame from client")
		return fakeFrame{}
	}
}

func (fc *fakeConn) expectNoFrame(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case fr := <-fc.frames:
		t.Fatalf("unexpected frame opcode=%d payload=%s err=%v", fr.opcode, fr.payload, fr.err)
	case <-time.After(d):
	}
}

func (fc *fakeConn) expectEOF(t *testing.T) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case fr := <-fc.frames:
			if fr.err != nil {
				return
			}
			t.Fatalf("expected EOF, got frame opcode=%d payload=%s", fr.opcode, fr.payload)
		case <-deadline:
			t.Fatal("timed out waiting for EOF")
		}
	}
}

func (fc *fakeConn) writeFrame(t *testing.T, opcode uint32, payload []byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- writeFrame(fc.server, opcode, payload) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server write frame: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out writing frame to client")
	}
}

type logCollector struct {
	mu      sync.Mutex
	entries []string
}

func (l *logCollector) log(level, msg string) {
	l.mu.Lock()
	l.entries = append(l.entries, level+": "+msg)
	l.mu.Unlock()
}

func (l *logCollector) contains(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.entries {
		if strings.Contains(e, substr) {
			return true
		}
	}
	return false
}

func newTestClient(logFn func(level, msg string)) *Client {
	c := NewClient(logFn)
	c.backoffStart = 20 * time.Millisecond
	c.backoffMax = 100 * time.Millisecond
	c.handshakeTimeout = 2 * time.Second
	c.pollInterval = 10 * time.Millisecond
	c.waitInterval = 20 * time.Millisecond
	c.shutdownWait = 2 * time.Second
	return c
}

func waitForState(t *testing.T, c *Client, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c.Status().State == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state = %q (%+v), want %q", c.Status().State, c.Status(), want)
}

func decodeMap(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("decode payload %q: %v", payload, err)
	}
	return m
}

func subMap(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	sub, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("key %q is %T %v, want object", key, m[key], m[key])
	}
	return sub
}

func expectHandshake(t *testing.T, fc *fakeConn, clientID string) {
	t.Helper()
	fr := fc.nextFrame(t)
	if fr.err != nil {
		t.Fatalf("handshake read: %v", fr.err)
	}
	if fr.opcode != OpHandshake {
		t.Fatalf("handshake opcode = %d, want %d", fr.opcode, OpHandshake)
	}
	m := decodeMap(t, fr.payload)
	if m["v"] != float64(1) || m["client_id"] != clientID {
		t.Fatalf("handshake payload = %v, want v=1 client_id=%q", m, clientID)
	}
}

func sendReady(t *testing.T, fc *fakeConn) {
	t.Helper()
	fc.writeFrame(t, OpFrame, []byte(`{"cmd":"DISPATCH","evt":"READY","data":{}}`))
}

func expectSetActivity(t *testing.T, fc *fakeConn) (map[string]any, map[string]any) {
	t.Helper()
	fr := fc.nextFrame(t)
	if fr.err != nil {
		t.Fatalf("SET_ACTIVITY read: %v", fr.err)
	}
	if fr.opcode != OpFrame {
		t.Fatalf("SET_ACTIVITY opcode = %d, want %d", fr.opcode, OpFrame)
	}
	m := decodeMap(t, fr.payload)
	if m["cmd"] != "SET_ACTIVITY" {
		t.Fatalf("payload cmd = %v, want SET_ACTIVITY (payload %s)", m["cmd"], fr.payload)
	}
	args := subMap(t, m, "args")
	return m, args
}

func expectClearActivity(t *testing.T, fc *fakeConn) {
	t.Helper()
	_, args := expectSetActivity(t, fc)
	if v, ok := args["activity"]; !ok || v != nil {
		t.Fatalf("clear activity = %v (present=%v), want explicit null", v, ok)
	}
}

// ---------------------------------------------------------------------------
// Client behavior

func TestStatusOffAndNoID(t *testing.T) {
	fake := newFakeDiscord()
	c := newTestClient(nil)
	c.dialPipe = fake.dial

	if got := c.Status(); got != (Status{Enabled: false, State: "off", HasClientID: false, Connected: false}) {
		t.Fatalf("initial status = %+v", got)
	}
	body, _ := json.Marshal(c.Status())
	if string(body) != `{"enabled":false,"state":"off","has_client_id":false,"connected":false}` {
		t.Fatalf("status JSON = %s", body)
	}

	// Disabled with an id configured: "off", has_client_id true, no dial.
	c.Configure(false, "1581849652481753111")
	if got := c.Status(); got.State != "off" || !got.HasClientID || got.Connected {
		t.Fatalf("disabled status = %+v", got)
	}
	// Enabled without an id: Python's "no-id", and still no dial.
	c.Configure(true, "")
	if got := c.Status(); got.State != "no-id" || got.HasClientID || !got.Enabled {
		t.Fatalf("no-id status = %+v", got)
	}
	time.Sleep(150 * time.Millisecond)
	if n := fake.dials.Load(); n != 0 {
		t.Fatalf("dials = %d, want 0 while off/no-id", n)
	}
	c.Shutdown()
}

func TestSearchingWhenDiscordAbsent(t *testing.T) {
	var dials atomic.Int32
	c := newTestClient(nil)
	c.dialPipe = func() (net.Conn, error) {
		dials.Add(1)
		return nil, fmt.Errorf("no such pipe")
	}
	c.Configure(true, "1581849652481753111")
	// Configure itself reports "searching" synchronously; poll for an
	// actual dial attempt rather than racing the loop goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for dials.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if dials.Load() == 0 {
		t.Fatal("expected at least one dial attempt")
	}
	if got := c.Status().State; got != StateSearching {
		t.Fatalf("state after failed dials = %q, want searching", got)
	}
	c.Configure(false, "1581849652481753111")
	if got := c.Status(); got.State != "off" || got.Connected {
		t.Fatalf("after disable = %+v", got)
	}
	time.Sleep(60 * time.Millisecond)
	n := dials.Load()
	time.Sleep(120 * time.Millisecond)
	if got := dials.Load(); got != n {
		t.Fatalf("dials kept increasing while disabled: %d -> %d", n, got)
	}
	c.Shutdown()
}

func TestHandshakeReadySetActivityAndPing(t *testing.T) {
	fake := newFakeDiscord()
	logs := &logCollector{}
	c := newTestClient(logs.log)
	c.dialPipe = fake.dial
	c.pid = 4242
	const clientID = "1581849652481753111"

	activity := Activity{
		Details:    "Recording @bob",
		State:      "Capturing the stream",
		LargeImage: "logo",
		LargeText:  "Live Recorder Studio",
		SmallImage: "live",
		SmallText:  "Recording",
		Buttons: []Button{
			{Label: "GitHub repository", URL: RepoURL},
			{Label: "View @bob on TikTok", URL: "https://www.tiktok.com/@bob"},
		},
		StartEpoch: 1700000000123,
	}

	c.Configure(true, clientID)
	fc := fake.nextConn(t)
	expectHandshake(t, fc, clientID)

	// Queued before READY: nothing may be sent until READY lands.
	c.Update(activity)
	fc.expectNoFrame(t, 150*time.Millisecond)

	sendReady(t, fc)
	waitForState(t, c, StateConnected)
	if !logs.contains("Connected to Discord — Rich Presence is on.") {
		t.Fatalf("missing connected log; entries=%v", logs.entries)
	}

	msg, args := expectSetActivity(t, fc)
	if args["pid"] != float64(4242) {
		t.Fatalf("pid = %v, want 4242", args["pid"])
	}
	nonce, _ := msg["nonce"].(string)
	if len(nonce) != 36 || nonce[14] != '4' {
		t.Fatalf("nonce = %q, want a v4 UUID string", nonce)
	}
	act := subMap(t, args, "activity")
	wantAct := `{"assets":{"large_image":"logo","large_text":"Live Recorder Studio","small_image":"live","small_text":"Recording"},` +
		`"buttons":[{"label":"GitHub repository","url":"https://github.com/fervids/TikTokLiveRecorderStudio"},` +
		`{"label":"View @bob on TikTok","url":"https://www.tiktok.com/@bob"}],` +
		`"details":"Recording @bob","state":"Capturing the stream","timestamps":{"start":1700000000123}}`
	if got := canonicalJSON(t, act); got != canonicalString(t, wantAct) {
		t.Fatalf("activity =\n%s\nwant\n%s", got, canonicalString(t, wantAct))
	}
	if got := c.Status(); !got.Connected || got.State != "connected" || !got.HasClientID || !got.Enabled {
		t.Fatalf("connected status = %+v", got)
	}

	// Ping is answered with a Pong echoing the payload verbatim.
	fc.writeFrame(t, OpPing, []byte(`{"nonce":"abc"}`))
	pong := fc.nextFrame(t)
	if pong.err != nil || pong.opcode != OpPong || string(pong.payload) != `{"nonce":"abc"}` {
		t.Fatalf("pong = opcode=%d payload=%s err=%v", pong.opcode, pong.payload, pong.err)
	}

	// Identical update is deduped; a changed one goes out.
	c.Update(activity)
	fc.expectNoFrame(t, 150*time.Millisecond)
	changed := activity
	changed.State = "Something else"
	c.Update(changed)
	_, args = expectSetActivity(t, fc)
	if got := subMap(t, args, "activity")["state"]; got != "Something else" {
		t.Fatalf("changed activity state = %v", got)
	}

	// Shutdown on a live connection sends the clear (activity:null)
	// frame, then closes.
	c.Shutdown()
	expectClearActivity(t, fc)
	fc.expectEOF(t)
	if got := c.Status(); got.State != "off" || got.Connected {
		t.Fatalf("after shutdown = %+v", got)
	}
}

func TestDisableClearsThenShutdownClears(t *testing.T) {
	fake := newFakeDiscord()
	c := newTestClient(nil)
	c.dialPipe = fake.dial
	const clientID = "1581849652481753111"

	c.Configure(true, clientID)
	fc := fake.nextConn(t)
	expectHandshake(t, fc, clientID)
	sendReady(t, fc)
	waitForState(t, c, StateConnected)

	c.Update(Activity{Details: "Watching @dave", State: "Live preview", StartEpoch: 1700000003000})
	expectSetActivity(t, fc)

	// Disabling while connected clears activity:null and closes.
	c.Configure(false, clientID)
	expectClearActivity(t, fc)
	fc.expectEOF(t)
	if got := c.Status(); got.State != "off" || got.Connected {
		t.Fatalf("disabled status = %+v", got)
	}

	// Re-enabling redials on the still-running loop. Configure alone
	// does not clear the client-side desired activity (Python's
	// state layer calls update(None) via _push_discord_activity when
	// presence is off), so after the new READY the force resend
	// publishes the retained activity again.
	c.Configure(true, clientID)
	fc2 := fake.nextConn(t)
	expectHandshake(t, fc2, clientID)
	sendReady(t, fc2)
	waitForState(t, c, StateConnected)
	_, args := expectSetActivity(t, fc2)
	if got := subMap(t, args, "activity")["details"]; got != "Watching @dave" {
		t.Fatalf("resent-after-reenable details = %v", got)
	}

	// Clearing the desired activity publishes activity:null...
	c.Update(Activity{})
	expectClearActivity(t, fc2)
	fc2.expectNoFrame(t, 150*time.Millisecond)

	// ...and shutdown still sends the clear on a healthy connection
	// (Python sends it unconditionally on pump exit while connected),
	// then closes.
	c.Shutdown()
	expectClearActivity(t, fc2)
	fc2.expectEOF(t)
	if got := c.Status(); got.State != "off" {
		t.Fatalf("after shutdown state = %q", got.State)
	}
	if n := fake.dials.Load(); n != 2 {
		t.Fatalf("dials = %d, want 2", n)
	}
}

func TestReconnectAfterServerDrop(t *testing.T) {
	fake := newFakeDiscord()
	c := newTestClient(nil)
	c.dialPipe = fake.dial
	const clientID = "1581849652481753111"

	c.Configure(true, clientID)
	fc1 := fake.nextConn(t)
	expectHandshake(t, fc1, clientID)
	sendReady(t, fc1)
	waitForState(t, c, StateConnected)

	c.Update(Activity{Details: "Recording @bob", State: "Capturing the stream", StartEpoch: 1700000000123})
	expectSetActivity(t, fc1)

	// Discord (re)starts: the server end drops. The client must
	// redial, re-handshake with the same client_id, and resend the
	// desired activity after the new READY.
	if err := fc1.server.Close(); err != nil {
		t.Fatalf("close server end: %v", err)
	}
	fc2 := fake.nextConn(t)
	expectHandshake(t, fc2, clientID)
	sendReady(t, fc2)
	waitForState(t, c, StateConnected)
	_, args := expectSetActivity(t, fc2)
	act := subMap(t, args, "activity")
	if act["details"] != "Recording @bob" {
		t.Fatalf("resent activity details = %v", act["details"])
	}
	if n := fake.dials.Load(); n != 2 {
		t.Fatalf("dials = %d, want 2", n)
	}

	c.Shutdown()
	expectClearActivity(t, fc2)
	fc2.expectEOF(t)
}

func TestShutdownConcurrentAndRestart(t *testing.T) {
	fake := newFakeDiscord()
	c := newTestClient(nil)
	c.dialPipe = fake.dial
	const clientID = "1581849652481753111"

	c.Configure(true, clientID)
	fc := fake.nextConn(t)
	expectHandshake(t, fc, clientID)
	sendReady(t, fc)
	waitForState(t, c, StateConnected)

	// Concurrent Shutdowns must not double-close the stop channel.
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Shutdown()
		}()
	}
	wg.Wait()
	expectClearActivity(t, fc)
	fc.expectEOF(t)
	if got := c.Status(); got.State != "off" {
		t.Fatalf("after shutdown state = %q", got.State)
	}

	// Configure with the same values restarts the loop (deliberate
	// deviation from Python, where changed==false after shutdown
	// left the client in a zombie "searching" state).
	c.Configure(true, clientID)
	fc2 := fake.nextConn(t)
	expectHandshake(t, fc2, clientID)
	sendReady(t, fc2)
	waitForState(t, c, StateConnected)

	c.Shutdown()
	expectClearActivity(t, fc2)
	fc2.expectEOF(t)
}

func TestInvalidClientID(t *testing.T) {
	fake := newFakeDiscord()
	logs := &logCollector{}
	c := newTestClient(logs.log)
	c.dialPipe = fake.dial

	c.Configure(true, "  999999999999999999  ")
	fc := fake.nextConn(t)
	expectHandshake(t, fc, "999999999999999999")

	fc.writeFrame(t, OpClose, []byte(`{"code":4000,"message":"Invalid client id"}`))
	waitForState(t, c, StateInvalid)
	if !logs.contains("Discord rejected the Application ID") {
		t.Fatalf("missing invalid-id warning; entries=%v", logs.entries)
	}
	if got := c.Status(); got.Connected || !got.HasClientID {
		t.Fatalf("invalid status = %+v", got)
	}
	time.Sleep(150 * time.Millisecond)
	if n := fake.dials.Load(); n != 1 {
		t.Fatalf("dials = %d, want 1 (no retry loop for a rejected id)", n)
	}

	// Re-configuring the same rejected id stays invalid, no dial.
	c.Configure(true, "999999999999999999")
	time.Sleep(100 * time.Millisecond)
	if n := fake.dials.Load(); n != 1 || c.Status().State != StateInvalid {
		t.Fatalf("same-id redial: dials=%d state=%q", n, c.Status().State)
	}

	// A different id retries from searching.
	c.Configure(true, "1581849652481753111")
	fc2 := fake.nextConn(t)
	expectHandshake(t, fc2, "1581849652481753111")

	// Never READY on fc2: shutdown interrupts the handshake wait.
	c.Shutdown()
	if got := c.Status(); got.State != "off" {
		t.Fatalf("after shutdown state = %q", got.State)
	}
}
