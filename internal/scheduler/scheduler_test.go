package scheduler

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
)

const t0 = 1_700_000_000.0

// ---------------------------------------------------------------- fakes

type fakeClock struct {
	mu sync.Mutex
	t  float64
}

func (c *fakeClock) now() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

type fakeGate struct {
	mu     sync.Mutex
	alive  map[string]bool
	err    error
	calls  [][]string
	chunks []int
	closed bool
}

func (g *fakeGate) CheckAliveBatch(ctx context.Context, roomIDs []string, chunkSize int) (map[string]bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, append([]string(nil), roomIDs...))
	g.chunks = append(g.chunks, chunkSize)
	if g.err != nil {
		return nil, g.err
	}
	out := map[string]bool{}
	for _, id := range roomIDs {
		if g.alive[id] {
			out[id] = true
		}
	}
	return out, nil
}

func (g *fakeGate) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}

func (g *fakeGate) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func (g *fakeGate) lastCall() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return nil
	}
	return append([]string(nil), g.calls[len(g.calls)-1]...)
}

func (g *fakeGate) isClosed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

type fakeProg struct {
	bytes   int64
	updated float64
	running bool
	status  string
}

type checkCall struct {
	name    string
	respect bool
}

type logEntry struct {
	level string
	msg   string
}

type fakeHost struct {
	mu          sync.Mutex
	order       []string
	accounts    map[string]AccountRef
	next        map[string]float64
	phases      map[string]float64
	settings    map[string]any
	poll        int64
	adaptive    float64
	nextGap     float64
	autoRecord  bool
	manualStop  map[string]bool
	starting    map[string]bool
	lastEnd     map[string]float64
	prog        map[string]fakeProg
	gate        *fakeGate
	gateNews    int
	panicGate   bool
	checkRes    map[string]map[string]any
	checkErrs   map[string]error
	blockCh     chan struct{}
	checked     []checkCall
	started     []string
	startedAuto []bool
	offline     []string
	stopJobs    []string
	logs        []logEntry
	events      []string
	saves       int
	cleanups    int
	discord     int
	cooldown    float64
}

func (h *fakeHost) CooldownRemaining() float64 { return h.cooldown }

var _ Host = (*fakeHost)(nil)
var _ GateAPI = (*fakeGate)(nil)

func newFakeHost() *fakeHost {
	return &fakeHost{
		accounts:   map[string]AccountRef{},
		next:       map[string]float64{},
		phases:     map[string]float64{},
		settings:   map[string]any{},
		poll:       90,
		adaptive:   1,
		manualStop: map[string]bool{},
		starting:   map[string]bool{},
		lastEnd:    map[string]float64{},
		prog:       map[string]fakeProg{},
		gate:       &fakeGate{alive: map[string]bool{}},
		checkRes:   map[string]map[string]any{},
		checkErrs:  map[string]error{},
	}
}

func (h *fakeHost) add(acc AccountRef, next, phase float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.accounts[acc.Key]; !ok {
		h.order = append(h.order, acc.Key)
	}
	h.accounts[acc.Key] = acc
	h.next[acc.Key] = next
	h.phases[acc.Key] = phase
}

func (h *fakeHost) Order() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.order...)
}

func (h *fakeHost) Account(key string) (AccountRef, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a, ok := h.accounts[key]
	return a, ok
}

func (h *fakeHost) NextCheck(key string) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.next[key]
}

func (h *fakeHost) SetNextCheck(key string, t float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next[key] = t
}

func (h *fakeHost) PhaseOffset(key string) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.phases[key]
}

func (h *fakeHost) CheckAccount(name string, respectSchedule bool) (map[string]any, error) {
	h.mu.Lock()
	h.checked = append(h.checked, checkCall{name, respectSchedule})
	h.events = append(h.events, "check:"+name)
	if err, ok := h.checkErrs[name]; ok {
		h.mu.Unlock()
		if h.blockCh != nil {
			<-h.blockCh
		}
		return nil, err
	}
	var res map[string]any
	if scripted, ok := h.checkRes[name]; ok {
		res = map[string]any{}
		for k, v := range scripted {
			res[k] = v
		}
	} else {
		acc := h.accounts[name]
		res = map[string]any{"live": acc.Live, "recording": acc.Recording}
	}
	block := h.blockCh
	h.mu.Unlock()
	if block != nil {
		<-block
	}
	return res, nil
}

func (h *fakeHost) StartRecording(name string, automatic bool) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.started = append(h.started, name)
	h.startedAuto = append(h.startedAuto, automatic)
	h.events = append(h.events, "start:"+name)
	acc, ok := h.accounts[name]
	if !ok {
		return nil
	}
	acc.Recording = true
	h.accounts[name] = acc
	return map[string]any{"recording": true, "live": true}
}

func (h *fakeHost) IsManualStop(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.manualStop[key]
}

func (h *fakeHost) IsStarting(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.starting[key]
}

func (h *fakeHost) LastJobEnd(key string) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastEnd[key]
}

func (h *fakeHost) JobProgress(key string) (int64, float64, bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.prog[key]
	return p.bytes, p.updated, p.running, p.status
}

func (h *fakeHost) RequestStopJob(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopJobs = append(h.stopJobs, key)
	h.events = append(h.events, "stop:"+key)
}

func (h *fakeHost) MarkOffline(name string) {
	h.mu.Lock()
	h.offline = append(h.offline, name)
	h.events = append(h.events, "offline:"+name)
	if acc, ok := h.accounts[name]; ok {
		acc.Live = false
		h.accounts[name] = acc
	}
	h.mu.Unlock()
	metrics.Bump("batch_offline", 1) // Host-side mark_offline bump
}

func (h *fakeHost) CleanupRetention() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cleanups++
	h.events = append(h.events, "cleanup")
	return 0
}

func (h *fakeHost) Save() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.saves++
	h.events = append(h.events, "save")
}

func (h *fakeHost) Log(level, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, logEntry{level, msg})
}

func (h *fakeHost) SettingsSnapshot() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]any, len(h.settings))
	for k, v := range h.settings {
		out[k] = v
	}
	return out
}

func (h *fakeHost) PollInterval() int64 { return h.poll }

func (h *fakeHost) PacerAdaptive() float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.adaptive
}

func (h *fakeHost) PacerNextGap(string) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nextGap
}

func (h *fakeHost) PushDiscordActivity() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.discord++
	h.events = append(h.events, "discord")
}

func (h *fakeHost) AutoRecordEnabled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.autoRecord
}

func (h *fakeHost) NewGateAPI() GateAPI {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gateNews++
	if h.panicGate {
		panic("gate client unavailable")
	}
	return h.gate
}

// -- test accessors (mutex-guarded)

func (h *fakeHost) checkedCalls() []checkCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]checkCall(nil), h.checked...)
}

func (h *fakeHost) checkedNames() []string {
	out := []string{}
	for _, c := range h.checkedCalls() {
		out = append(out, c.name)
	}
	return out
}

func (h *fakeHost) startedList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.started...)
}

func (h *fakeHost) offlineList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.offline...)
}

func (h *fakeHost) stopList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.stopJobs...)
}

func (h *fakeHost) logList() []logEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]logEntry(nil), h.logs...)
}

func (h *fakeHost) counts() (saves, cleanups, discord int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.saves, h.cleanups, h.discord
}

func (h *fakeHost) eventsList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.events...)
}

func (h *fakeHost) resetCalls() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checked = nil
	h.started = nil
	h.startedAuto = nil
	h.offline = nil
	h.stopJobs = nil
	h.gateNews = 0
}

func (h *fakeHost) clearEvents() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = nil
}

func (h *fakeHost) setLive(key string, live bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	acc := h.accounts[key]
	acc.Live = live
	h.accounts[key] = acc
}

func (h *fakeHost) setProg(key string, p fakeProg) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prog[key] = p
}

func (h *fakeHost) setAutoRecord(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.autoRecord = on
	h.settings["auto_record"] = on
}

func newTestScheduler(h *fakeHost, c *fakeClock) *Scheduler {
	s := New(h)
	s.Now = c.now
	return s
}

func fastSettings(h *fakeHost) {
	h.settings["check_concurrency"] = 8
	h.settings["min_request_gap_ms"] = 0
	h.settings["gap_jitter_ms"] = 0
}

// ---------------------------------------------------------------- helpers

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func metricCount(key string) float64 {
	v, _ := metrics.Snapshot()[key].(float64)
	return v
}

func slicesEq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sameSet(list []string, want ...string) bool {
	if len(list) != len(want) {
		return false
	}
	counts := map[string]int{}
	for _, x := range list {
		counts[x]++
	}
	for _, w := range want {
		if counts[w] != 1 {
			return false
		}
	}
	return true
}

func eventIndex(events []string, ev string) int {
	for i, e := range events {
		if e == ev {
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------- tests

func TestTickFullSweepCadence(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.poll = 65
	fastSettings(h)
	h.settings["rate_saver"] = true
	h.add(AccountRef{Key: "cand", Username: "cand", RoomID: "R1", HasRoom: true}, t0, 0)
	s := newTestScheduler(h, clock)
	metrics.Reset()

	// Cycle 1: gate runs, candidate is offline -> MarkOffline, no check.
	s.Tick()
	if got := h.gate.callCount(); got != 1 {
		t.Fatalf("cycle1 gate calls = %d, want 1", got)
	}
	if got := h.offlineList(); !slicesEq(got, []string{"cand"}) {
		t.Fatalf("cycle1 offline = %v, want [cand]", got)
	}
	if got := h.checkedNames(); len(got) != 0 {
		t.Fatalf("cycle1 checked = %v, want none", got)
	}

	// Cycle 10 (elapsed 9*65): full sweep disables the gate.
	clock.set(t0 + 9*65)
	s.Tick()
	if got := h.gate.callCount(); got != 1 {
		t.Fatalf("cycle10 gate calls = %d, want still 1 (gate disabled)", got)
	}
	if got := h.checkedNames(); !slicesEq(got, []string{"cand"}) {
		t.Fatalf("cycle10 checked = %v, want [cand]", got)
	}
	if got := metricCount("batch_full_sweep"); got != 1 {
		t.Fatalf("batch_full_sweep = %v, want 1", got)
	}

	// Second tick inside cycle 10: sweep already used, gate is back on.
	s.Tick()
	if got := h.gate.callCount(); got != 2 {
		t.Fatalf("post-sweep gate calls = %d, want 2", got)
	}
	if got := metricCount("batch_full_sweep"); got != 1 {
		t.Fatalf("batch_full_sweep after repeat = %v, want 1", got)
	}
}

func TestBatchGateSkipsAndCandidates(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.settings["rate_saver"] = true
	h.add(AccountRef{Key: "rec", RoomID: "R1", HasRoom: true, Recording: true}, t0-10, 0)
	h.add(AccountRef{Key: "sched", RoomID: "R2", HasRoom: true}, t0+1000, 0)
	h.add(AccountRef{Key: "auto", RoomID: "R3", HasRoom: true, AutoRecord: true}, t0-10, 0)
	h.add(AccountRef{Key: "liveacc", RoomID: "R4", HasRoom: true, Live: true}, t0-10, 0)
	h.add(AccountRef{Key: "noroom", HasRoom: false}, t0-10, 0)
	h.add(AccountRef{Key: "off", RoomID: "R5", HasRoom: true}, t0-10, 0)
	h.add(AccountRef{Key: "on", RoomID: "R6", HasRoom: true}, t0-10, 0)
	h.gate.alive = map[string]bool{"R6": true}
	s := newTestScheduler(h, clock)
	metrics.Reset()

	names := h.Order()
	got := s.batchGate(names, 1, false)
	want := []string{"auto", "liveacc", "noroom", "on"}
	if !slicesEq(got, want) {
		t.Fatalf("batchGate = %v, want %v", got, want)
	}
	if off := h.offlineList(); !slicesEq(off, []string{"off"}) {
		t.Fatalf("MarkOffline = %v, want [off]", off)
	}
	if rooms := h.gate.lastCall(); !slicesEq(rooms, []string{"R5", "R6"}) {
		t.Fatalf("gate rooms = %v, want [R5 R6]", rooms)
	}
	if !h.gate.isClosed() {
		t.Fatal("gate client was not closed")
	}
	for key, wantN := range map[string]float64{
		"batch_skipped_recording": 1,
		"batch_skipped_scheduled": 1,
		"batch_candidates":        2,
		"batch_skipped":           1,
		"batch_offline":           1, // via host MarkOffline
	} {
		if got := metricCount(key); got != wantN {
			t.Errorf("metric %s = %v, want %v", key, got, wantN)
		}
	}

	// rate_saver off: gate bypassed entirely.
	h2 := newFakeHost()
	h2.settings["rate_saver"] = false
	h2.add(AccountRef{Key: "off", RoomID: "R5", HasRoom: true}, t0-10, 0)
	s2 := newTestScheduler(h2, clock)
	if got := s2.batchGate([]string{"off"}, 1, false); !slicesEq(got, []string{"off"}) {
		t.Fatalf("rate_saver=false gate = %v, want [off]", got)
	}
	if h2.gateNews != 0 {
		t.Fatalf("rate_saver=false created %d gate clients, want 0", h2.gateNews)
	}
}

// A new LIVE gets a new room ID, so the gate reports the old room as offline
// forever; an old lookup must get a real check instead.
func TestBatchGateStaleRoomGetsRealCheck(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.settings["rate_saver"] = true
	h.add(AccountRef{Key: "stale", RoomID: "R1", HasRoom: true, RoomResolvedAt: t0 - 300}, t0-10, 0)
	h.add(AccountRef{Key: "fresh", RoomID: "R2", HasRoom: true, RoomResolvedAt: t0 - 299}, t0-10, 0)
	h.add(AccountRef{Key: "byhand", RoomID: "R3", HasRoom: true}, t0-10, 0)
	s := newTestScheduler(h, clock)

	if got := s.batchGate(h.Order(), 1, false); !slicesEq(got, []string{"stale"}) {
		t.Fatalf("batchGate = %v, want [stale]", got)
	}
	if off := h.offlineList(); len(off) != 2 || slicesEq(off, []string{"stale"}) {
		t.Fatalf("MarkOffline = %v, want fresh and byhand", off)
	}
}

func TestBatchGateErrorFallsBackToAllNames(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.settings["rate_saver"] = true
	h.add(AccountRef{Key: "rec", RoomID: "R1", HasRoom: true, Recording: true}, t0-10, 0)
	h.add(AccountRef{Key: "cand", RoomID: "R2", HasRoom: true}, t0-10, 0)
	h.add(AccountRef{Key: "auto", RoomID: "R3", HasRoom: true, AutoRecord: true}, t0-10, 0)
	h.gate.err = errors.New("boom")
	s := newTestScheduler(h, clock)
	metrics.Reset()

	names := h.Order()
	got := s.batchGate(names, 1, false)
	// Fallback restores even the recording-excluded account.
	if !slicesEq(got, names) {
		t.Fatalf("error fallback = %v, want all names %v", got, names)
	}
	if !h.gate.isClosed() {
		t.Fatal("gate client was not closed after error")
	}
	if got := metricCount("batch_candidates"); got != 0 {
		t.Fatalf("batch_candidates = %v, want 0 on gate error", got)
	}
	found := false
	for _, l := range h.logList() {
		if l.level == "warn" && strings.Contains(l.msg, "Batch gate failed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing warn log for gate failure, logs=%v", h.logList())
	}
	if off := h.offlineList(); len(off) != 0 {
		t.Fatalf("MarkOffline called on error path: %v", off)
	}
}

func TestBatchGateClientPanicFallsBackToAllNames(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.settings["rate_saver"] = true
	h.add(AccountRef{Key: "cand", RoomID: "R2", HasRoom: true}, t0-10, 0)
	h.panicGate = true
	s := newTestScheduler(h, clock)

	if got := s.batchGate([]string{"cand"}, 1, false); !slicesEq(got, []string{"cand"}) {
		t.Fatalf("panic fallback = %v, want [cand]", got)
	}
}

func TestCheckCycleAutomaticUsesScheduleAndStartsAuto(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	fastSettings(h)
	h.setAutoRecord(true)
	h.add(AccountRef{Key: "dueauto", AutoRecord: true, RoomID: "R1", HasRoom: true}, t0-5, 0)
	h.add(AccountRef{Key: "dueautorecd", AutoRecord: true, RoomID: "R2", HasRoom: true}, t0-5, 0)
	h.add(AccountRef{Key: "dueautooff", AutoRecord: true, RoomID: "R3", HasRoom: true}, t0-5, 0)
	h.add(AccountRef{Key: "duenonauto", Live: true, RoomID: "R4", HasRoom: true}, t0-5, 0)
	h.add(AccountRef{Key: "notdue", AutoRecord: true, RoomID: "R5", HasRoom: true}, t0+5000, 0)
	h.checkRes["dueauto"] = map[string]any{"live": true, "recording": false}
	h.checkRes["dueautorecd"] = map[string]any{"live": true, "recording": true}
	h.checkRes["dueautooff"] = map[string]any{"live": false, "recording": false}
	h.checkRes["duenonauto"] = map[string]any{"live": true, "recording": false}
	h.checkRes["notdue"] = map[string]any{"live": true, "recording": false}
	s := newTestScheduler(h, clock)
	metrics.Reset()

	if !s.checkCycle(true, 1, false) {
		t.Fatal("automatic checkCycle returned false")
	}
	checked := h.checkedNames()
	if !sameSet(checked, "dueauto", "dueautorecd", "dueautooff", "duenonauto") {
		t.Fatalf("automatic checked = %v, want the 4 due accounts only", checked)
	}
	for _, c := range h.checkedCalls() {
		if !c.respect {
			t.Errorf("automatic check for %s used respectSchedule=false, want true", c.name)
		}
	}
	if started := h.startedList(); !slicesEq(started, []string{"dueauto"}) {
		t.Fatalf("automatic starts = %v, want [dueauto] (live result, auto, not recording)", started)
	}
	h.mu.Lock()
	autoFlags := append([]bool(nil), h.startedAuto...)
	h.mu.Unlock()
	if len(autoFlags) != 1 || !autoFlags[0] {
		t.Fatalf("startedAuto = %v, want [true]", autoFlags)
	}

	// Manual (non-automatic) cycle on the same host: due filter, gate
	// and auto-record start are all ignored.
	h.resetCalls()
	h.gate.mu.Lock()
	h.gate.calls = nil
	h.gate.mu.Unlock()
	newsBefore := h.gateNews
	if !s.checkCycle(false, 0, false) {
		t.Fatal("manual checkCycle returned false")
	}
	checked = h.checkedNames()
	if !sameSet(checked, "dueauto", "dueautorecd", "dueautooff", "duenonauto", "notdue") {
		t.Fatalf("manual checked = %v, want all accounts", checked)
	}
	for _, c := range h.checkedCalls() {
		if c.respect {
			t.Errorf("manual check for %s used respectSchedule=true, want false", c.name)
		}
	}
	if started := h.startedList(); len(started) != 0 {
		t.Fatalf("manual starts = %v, want none", started)
	}
	if h.gateNews != newsBefore {
		t.Fatalf("manual cycle created gate clients (%d -> %d), want none", newsBefore, h.gateNews)
	}
}

func TestReconcileAutoRecordings(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.setAutoRecord(true)
	h.add(AccountRef{Key: "liveauto", Live: true, AutoRecord: true}, 0, 0)
	h.add(AccountRef{Key: "manual", Live: true, AutoRecord: true}, 0, 0)
	h.add(AccountRef{Key: "recent", Live: true, AutoRecord: true}, 0, 0)
	h.add(AccountRef{Key: "starting", Live: true, AutoRecord: true}, 0, 0)
	h.add(AccountRef{Key: "recording", Live: true, AutoRecord: true, Recording: true}, 0, 0)
	h.add(AccountRef{Key: "jobrunning", Live: true, AutoRecord: true}, 0, 0)
	h.add(AccountRef{Key: "nonauto", Live: true}, 0, 0)
	h.add(AccountRef{Key: "offauto", AutoRecord: true}, 0, 0)
	h.manualStop["manual"] = true
	h.starting["starting"] = true
	h.lastEnd["liveauto"] = t0 - 120
	h.lastEnd["recent"] = t0 - 30 // < 60s recheck guard
	h.lastEnd["jobrunning"] = t0 - 120
	h.setProg("jobrunning", fakeProg{bytes: 10, running: true, status: "recording"})
	s := newTestScheduler(h, clock)

	if n := s.reconcileAutoRecordings(); n != 1 {
		t.Fatalf("reconcile started %d, want 1", n)
	}
	if got := h.startedList(); !slicesEq(got, []string{"liveauto"}) {
		t.Fatalf("reconcile starts = %v, want [liveauto]", got)
	}

	// Global auto-record off: nothing starts even for a fresh live
	// auto account with an old job end.
	h.add(AccountRef{Key: "freshlive", Live: true, AutoRecord: true}, 0, 0)
	h.lastEnd["freshlive"] = t0 - 3600
	h.setAutoRecord(false)
	h.resetCalls()
	if n := s.reconcileAutoRecordings(); n != 0 {
		t.Fatalf("disabled reconcile started %d, want 0", n)
	}
	if got := h.startedList(); len(got) != 0 {
		t.Fatalf("disabled reconcile starts = %v, want none", got)
	}
}

func TestEnsureInitialPhases(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.poll = 90
	h.add(AccountRef{Key: "autoacc", AutoRecord: true}, 0, 0.5)
	h.add(AccountRef{Key: "plain", Live: false}, 0, 0.25)
	h.add(AccountRef{Key: "setacc"}, t0+500, 0.9)
	s := newTestScheduler(h, clock)

	s.ensureInitialPhases()

	// Auto-record span is min(poll, 60) = 60; 0.5 * 60 = 30.
	if got := h.NextCheck("autoacc"); got != t0+30 {
		t.Fatalf("auto next_check = %v, want %v", got, t0+30)
	}
	// Plain span is the full poll interval; 0.25 * 90 = 22.5.
	if got := h.NextCheck("plain"); got != t0+22.5 {
		t.Fatalf("plain next_check = %v, want %v", got, t0+22.5)
	}
	if got := h.NextCheck("setacc"); got != t0+500 {
		t.Fatalf("preset next_check = %v, want unchanged %v", got, t0+500)
	}

	// phase_spread=false disables assignment.
	h2 := newFakeHost()
	h2.poll = 90
	h2.settings["phase_spread"] = false
	h2.add(AccountRef{Key: "x"}, 0, 0.5)
	s2 := newTestScheduler(h2, clock)
	s2.ensureInitialPhases()
	if got := h2.NextCheck("x"); got != 0 {
		t.Fatalf("phase_spread=false next_check = %v, want 0 (unset)", got)
	}
}

func TestCheckAllCooldown(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	fastSettings(h)
	h.add(AccountRef{Key: "a"}, 0, 0)
	s := newTestScheduler(h, clock)

	if !s.CheckAll() {
		t.Fatal("first CheckAll returned false, want true")
	}
	if s.CheckAll() {
		t.Fatal("second immediate CheckAll returned true, want cooldown false")
	}
	waitFor(t, "first manual check to run", func() bool {
		return len(h.checkedNames()) >= 1
	})
	waitFor(t, "check cycle to finish", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.checkRunning
	})

	clock.set(t0 + 64)
	if s.CheckAll() {
		t.Fatal("CheckAll at +64s returned true, want cooldown false")
	}
	clock.set(t0 + 65)
	if !s.CheckAll() {
		t.Fatal("CheckAll at +65s returned false, want true")
	}
	waitFor(t, "second manual check to run", func() bool {
		return len(h.checkedNames()) >= 2
	})
}

func TestCheckCycleRunningGuard(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	fastSettings(h)
	h.add(AccountRef{Key: "a"}, t0-5, 0)
	h.add(AccountRef{Key: "b"}, t0-5, 0)
	h.blockCh = make(chan struct{})
	s := newTestScheduler(h, clock)

	done := make(chan bool, 1)
	go func() { done <- s.checkCycle(true, 1, false) }()
	waitFor(t, "checks to be in flight", func() bool {
		return len(h.checkedNames()) >= 2
	})
	if s.checkCycle(true, 2, false) {
		t.Fatal("concurrent checkCycle returned true, want running-guard false")
	}
	if s.CheckAll() {
		t.Fatal("CheckAll during a running cycle returned true, want false")
	}
	close(h.blockCh)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("first checkCycle returned false, want true")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("checkCycle did not finish after unblock")
	}
}

func TestReapStuckJobs(t *testing.T) {
	setup := func() (*fakeHost, *fakeClock, *Scheduler) {
		clock := &fakeClock{t: t0}
		h := newFakeHost()
		h.add(AccountRef{Key: "jobby", Username: "jobby"}, 0, 0)
		return h, clock, newTestScheduler(h, clock)
	}

	t.Run("stuck after 90s without progress", func(t *testing.T) {
		h, clock, s := setup()
		h.setProg("jobby", fakeProg{bytes: 100, running: true, status: "recording"})
		s.reapStuckJobs() // first sight: grace period starts
		clock.set(t0 + 89)
		s.reapStuckJobs()
		if got := h.stopList(); len(got) != 0 {
			t.Fatalf("reap at +89s stopped %v, want none", got)
		}
		clock.set(t0 + 91)
		s.reapStuckJobs()
		if got := h.stopList(); !slicesEq(got, []string{"jobby"}) {
			t.Fatalf("reap at +91s stopped %v, want [jobby]", got)
		}
		found := false
		for _, l := range h.logList() {
			if l.level == "warn" && strings.Contains(l.msg, "@jobby recording stopped making progress") {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing stuck-job warn log, logs=%v", h.logList())
		}
	})

	t.Run("progress resets the budget", func(t *testing.T) {
		h, clock, s := setup()
		h.setProg("jobby", fakeProg{bytes: 100, running: true, status: "recording"})
		s.reapStuckJobs()
		clock.set(t0 + 80)
		h.setProg("jobby", fakeProg{bytes: 200, running: true, status: "recording"})
		s.reapStuckJobs() // bytes changed: timer resets here
		clock.set(t0 + 80 + 89)
		s.reapStuckJobs()
		if got := h.stopList(); len(got) != 0 {
			t.Fatalf("reap 89s after progress stopped %v, want none", got)
		}
		clock.set(t0 + 80 + 91)
		s.reapStuckJobs()
		if got := h.stopList(); !slicesEq(got, []string{"jobby"}) {
			t.Fatalf("reap 91s after progress stopped %v, want [jobby]", got)
		}
	})

	t.Run("converting is exempt", func(t *testing.T) {
		h, clock, s := setup()
		h.setProg("jobby", fakeProg{bytes: 100, running: true, status: "recording"})
		s.reapStuckJobs()
		clock.set(t0 + 500)
		h.setProg("jobby", fakeProg{bytes: 100, running: true, status: "converting"})
		s.reapStuckJobs()
		if got := h.stopList(); len(got) != 0 {
			t.Fatalf("converting job stopped: %v, want none", got)
		}
	})

	t.Run("host progress epoch seeds the entry", func(t *testing.T) {
		h, _, s := setup()
		// Job already silent for 200s before the scheduler first sees
		// it, per the Host progress epoch: reap immediately.
		h.setProg("jobby", fakeProg{bytes: 100, updated: t0 - 200, running: true, status: "starting"})
		s.reapStuckJobs()
		if got := h.stopList(); !slicesEq(got, []string{"jobby"}) {
			t.Fatalf("seeded-stuck reap stopped %v, want [jobby]", got)
		}
	})

	t.Run("not running is ignored", func(t *testing.T) {
		h, clock, s := setup()
		h.setProg("jobby", fakeProg{bytes: 100, running: false, status: "recording"})
		s.reapStuckJobs()
		clock.set(t0 + 3600)
		s.reapStuckJobs()
		if got := h.stopList(); len(got) != 0 {
			t.Fatalf("non-running job stopped: %v, want none", got)
		}
	})
}

func TestTickOrder(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.poll = 90
	fastSettings(h)
	h.setAutoRecord(true)
	h.add(AccountRef{Key: "stuck", Username: "stuck", Recording: true, RoomID: "R1", HasRoom: true}, t0+10000, 0)
	h.add(AccountRef{Key: "liveauto2", AutoRecord: true, RoomID: "R2", HasRoom: true}, t0+10000, 0)
	h.add(AccountRef{Key: "duecheck", Live: true, RoomID: "R3", HasRoom: true}, t0, 0)
	h.setProg("stuck", fakeProg{bytes: 10, running: true, status: "recording"})
	s := newTestScheduler(h, clock)

	s.Tick() // prime: reap learns the stuck job's progress entry

	h.clearEvents()
	h.resetCalls()
	h.setLive("liveauto2", true)
	clock.set(t0 + 91) // cycle 2; stuck job now silent >= 90s
	s.Tick()

	events := h.eventsList()
	wantOrder := []string{"discord", "cleanup", "stop:stuck", "start:liveauto2", "check:duecheck", "save"}
	prev := -1
	for _, ev := range wantOrder {
		idx := eventIndex(events, ev)
		if idx < 0 {
			t.Fatalf("tick events %v missing %q (want order %v)", events, ev, wantOrder)
		}
		if idx <= prev {
			t.Fatalf("tick events %v out of order at %q (want order %v)", events, ev, wantOrder)
		}
		prev = idx
	}
}

func TestTickRetentionOncePerCycleAndStatsFlush(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.poll = 90
	fastSettings(h)
	h.add(AccountRef{Key: "a", RoomID: "R1", HasRoom: true}, t0+10000, 0)
	s := newTestScheduler(h, clock)

	s.Tick()
	saves, cleanups, discord := h.counts()
	if saves != 1 || cleanups != 1 || discord != 1 {
		t.Fatalf("tick1 saves=%d cleanups=%d discord=%d, want 1/1/1", saves, cleanups, discord)
	}

	s.Tick() // same cycle, same instant: no new cleanup, no flush
	saves, cleanups, discord = h.counts()
	if saves != 1 || cleanups != 1 || discord != 2 {
		t.Fatalf("tick2 saves=%d cleanups=%d discord=%d, want 1/1/2", saves, cleanups, discord)
	}

	clock.set(t0 + 61) // still cycle 1, but 60s flush is due
	s.Tick()
	saves, cleanups, _ = h.counts()
	if saves != 2 || cleanups != 1 {
		t.Fatalf("tick3 saves=%d cleanups=%d, want 2/1", saves, cleanups)
	}

	clock.set(t0 + 90) // cycle 2: retention again; flush not yet due (29s)
	s.Tick()
	saves, cleanups, _ = h.counts()
	if saves != 2 || cleanups != 2 {
		t.Fatalf("tick4 saves=%d cleanups=%d, want 2/2", saves, cleanups)
	}
}

func TestStartStopLifecycle(t *testing.T) {
	clock := &fakeClock{t: t0}
	h := newFakeHost()
	h.add(AccountRef{Key: "a"}, t0+10000, 0)
	s := newTestScheduler(h, clock)

	if !s.Start() {
		t.Fatal("first Start returned false, want true")
	}
	if s.Start() {
		t.Fatal("second Start returned true, want false (already running)")
	}
	s.Stop()
	waitFor(t, "watcher to save on exit", func() bool {
		saves, _, _ := h.counts()
		return saves >= 1
	})
	waitFor(t, "watcherRunning to clear", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.watcherRunning
	})

	// Restart after a clean exit works (fresh stop signal).
	if !s.Start() {
		t.Fatal("restart Start returned false, want true")
	}
	s.Stop()
	waitFor(t, "restarted watcher to save on exit", func() bool {
		saves, _, _ := h.counts()
		return saves >= 2
	})
	waitFor(t, "restarted watcherRunning to clear", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.watcherRunning
	})
}

func TestFullSweepSkipsAccountsNotDue(t *testing.T) {
	h := newFakeHost()
	fastSettings(h)
	h.add(AccountRef{Key: "later"}, t0+60, 0)
	s := newTestScheduler(h, &fakeClock{t: t0})
	s.checkCycle(true, 10, true)
	if got := h.checkedNames(); len(got) != 0 {
		t.Fatalf("checked = %v, want none", got)
	}
}

func TestReconcileWaitsForACheckAfterTheRecordingEnded(t *testing.T) {
	h := newFakeHost()
	h.setAutoRecord(true)
	h.add(AccountRef{Key: "a", Live: true, AutoRecord: true, LastChecked: t0 - 200}, 0, 0)
	h.lastEnd["a"] = t0 - 120
	s := newTestScheduler(h, &fakeClock{t: t0})
	if n := s.reconcileAutoRecordings(); n != 0 {
		t.Fatalf("started %d on a stale live flag, want 0", n)
	}
	h.add(AccountRef{Key: "a", Live: true, AutoRecord: true, LastChecked: t0 - 100}, 0, 0)
	if n := s.reconcileAutoRecordings(); n != 1 {
		t.Fatalf("started %d after a fresh check, want 1", n)
	}
}

func TestCooldownLeavesAccountsDue(t *testing.T) {
	h := newFakeHost()
	fastSettings(h)
	h.cooldown = 30
	h.add(AccountRef{Key: "a"}, 0, 0)
	s := newTestScheduler(h, &fakeClock{t: t0})
	s.checkCycle(true, 1, false)
	if got := h.checkedNames(); len(got) != 0 {
		t.Fatalf("checked = %v during a cooldown, want none", got)
	}
}

func TestDueAccountsAreOrderedByUrgency(t *testing.T) {
	h := newFakeHost()
	h.add(AccountRef{Key: "plain"}, 5, 0)
	h.add(AccountRef{Key: "older"}, 1, 0)
	h.add(AccountRef{Key: "vip", Priority: 9}, 9, 0)
	h.add(AccountRef{Key: "auto", AutoRecord: true}, 9, 0)
	s := newTestScheduler(h, &fakeClock{t: t0})
	names := h.Order()
	s.sortByUrgency(names)
	if want := []string{"auto", "vip", "older", "plain"}; !slicesEq(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
}
