// Package telemetry is a port of src/gui/webapp/telemetry.py: the
// anonymous telemetry client for Live Recorder Studio. It is on by
// default; users can turn it off with the telemetry_enabled setting.
//
// Wire and disk formats are byte-compatible with the Python client so the
// existing admin collector (admin/) needs no changes:
//
//   - Events are built field-by-field from an allowlist (see Track); any
//     other field a caller passes is silently dropped, never sent.
//   - The on-disk queue is telemetry_state.json with the keys
//     {"install_id", "queue"} (plus an optional "forget_pending" flag once
//     erasure has been attempted), serialized with Python json.dumps
//     separators (", ", ": ") and no trailing newline.
//   - Flush payloads are {"events": [...]} POSTed to /api/telemetry and
//     erasure requests are {"install_id": ...} POSTed to
//     /api/telemetry/forget, both with the Python User-Agent.
//
// Every network call has a short timeout and every failure is swallowed:
// telemetry can never break or slow a recording. Event payloads are never
// logged.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/paths"
)

// DefaultEndpoint is the production collector (telemetry.DEFAULT_ENDPOINT).
const DefaultEndpoint = "https://telemetry.ianlab.net.eu.org"

// DefaultAppVersion mirrors utils.enums.Info.VERSION at port time. The
// application should override it with WithAppVersion(state.Version) so the
// value cannot drift from the real app version.
const DefaultAppVersion = "7.9.11"

const (
	endpointEnv = "TLR_TELEMETRY_ENDPOINT"
	enabledEnv  = "TLR_TELEMETRY"
)

// Port constants mirroring telemetry.py.
const (
	MaxQueueEvents    = 500
	BatchSize         = 20
	MaxPayloadBytes   = 60000
	DefaultHeartbeatS = 300.0
	DefaultFlushS     = 30.0
	NetworkTimeoutS   = 5.0
	ErrorDedupeS      = 60.0
)

// DefaultHeartbeatInterval mirrors HEARTBEAT_INTERVAL_S (5 minutes).
const DefaultHeartbeatInterval = 300 * time.Second

// DefaultFlushInterval mirrors FLUSH_INTERVAL_S.
const DefaultFlushInterval = 30 * time.Second

// DefaultNetworkTimeout mirrors NETWORK_TIMEOUT_S.
const DefaultNetworkTimeout = 5 * time.Second

const forgetTimeoutS = 2.0 // _forget_best_effort

// forgetMu serializes erasure attempts and their state writes across clients.
var forgetMu sync.Mutex

var eventTypes = map[string]bool{
	"app_started":         true,
	"app_shutdown":        true,
	"heartbeat":           true,
	"recording_started":   true,
	"recording_completed": true,
	"recording_failed":    true,
	"app_error":           true,
}

type numericField struct {
	name      string
	low, high float64
	integer   bool
}

// eventNumericFields mirrors _NUMERIC_FIELDS (order matters for output).
var eventNumericFields = []numericField{
	{name: "duration_sec", low: 0, high: 7 * 24 * 3600},
	{name: "recording_seconds", low: 0, high: 7 * 24 * 3600},
	{name: "file_size_mb", low: 0, high: 1024 * 1024},
	{name: "automatic", low: 0, high: 1, integer: true},
	{name: "concurrent_recordings", low: 0, high: 64, integer: true},
	{name: "account_count", low: 0, high: 100000, integer: true},
	{name: "cdn_index", low: 0, high: 64, integer: true},
	{name: "cdn_count", low: 0, high: 64, integer: true},
}

var (
	versionRe   = regexp.MustCompile(`^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$`)
	tokenRe     = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	uuidDashRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	uuidPlainRe = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
)

// TransportFunc performs one POST and reports the outcome as "ok",
// "too_large" (HTTP 413) or "fail". The default implementation uses an
// *http.Client; this hook exists for tests and custom transports. Like the
// Python transport it must never raise: failures are reported as "fail".
type TransportFunc func(url string, payload []byte, timeoutS float64) string

// Option customizes a Client. Options are applied before validation, so
// e.g. WithAppVersion values that fail the Python version check fall back
// to "0.0.0" exactly like the Python constructor.
type Option func(*Client)

// WithAppVersion sets the app_version stamped on every event.
func WithAppVersion(v string) Option { return func(c *Client) { c.appVersion = v } }

// WithClock overrides the time source (default time.Now).
func WithClock(fn func() time.Time) Option { return func(c *Client) { c.clock = fn } }

// WithHTTPClient sets the HTTP client used by the default transport.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpClient = h } }

// WithTransport replaces the default HTTP transport.
func WithTransport(fn TransportFunc) Option { return func(c *Client) { c.transport = fn } }

// WithSessionID pins the per-launch session id; invalid values (not a UUID)
// are replaced with a fresh one, mirroring the Python constructor.
func WithSessionID(id string) Option { return func(c *Client) { c.sessionID = id } }

// WithOSArch overrides the os/arch stamps (normalized like Python's
// _normalize_os/_normalize_arch).
func WithOSArch(osName, arch string) Option {
	return func(c *Client) { c.osName, c.arch = osName, arch }
}

// Client is the background telemetry sender with a persistent install id
// and an offline on-disk queue. It is safe for concurrent use.
type Client struct {
	mu            sync.Mutex // guards queue/installID/forgetPending/endpoint/provider/running/backoff/errorSeen
	sendMu        sync.Mutex // serializes flushes (Python _send_lock)
	installID     string
	forgetPending *bool // nil: no erasure recorded; true: retry needed; false: acknowledged
	sessionID     string
	queue         []json.RawMessage
	statePath     string
	endpoint      string
	enabledFn     func() bool
	appVersion    string
	osName        string
	arch          string
	clock         func() time.Time
	httpClient    *http.Client
	transport     TransportFunc
	snapshotFn    func() Snapshot
	startedAt     time.Time
	errorSeen     map[string]float64 // "kind\x00stage\x00detail" -> clock seconds
	backoffS      float64
	wake          chan struct{}
	running       bool
	stopCh        chan struct{}
	doneCh        chan struct{}
	heartbeatInt  time.Duration
	flushInterval time.Duration
}

// NewClient creates a client persisting state to stateFilePath.
//
// stateFilePath may be the state file itself (…/telemetry_state.json) or a
// directory, in which case telemetry_state.json is appended, mirroring
// Python's data_dir handling. An empty path uses
// ~/.local/share/TikTokLiveRecorder/telemetry_state.json.
//
// endpoint "" means "use the built-in collector": resolution order is the
// endpoint argument, then TLR_TELEMETRY_ENDPOINT, then DefaultEndpoint —
// the same as the Python settings/env/default chain.
//
// enabled is consulted on every Track/flush (nil means true), combined
// with the Python env kill switches (TLR_TELEMETRY falsey, CI truthy,
// PYTEST_CURRENT_TEST set). A freshly generated install id is persisted
// immediately, so two clients created back-to-back share one install id.
func NewClient(stateFilePath string, enabled func() bool, endpoint string, opts ...Option) *Client {
	c := &Client{
		enabledFn:     enabled,
		appVersion:    DefaultAppVersion,
		osName:        normalizeOSName(runtime.GOOS),
		arch:          normalizeArchName(runtime.GOARCH),
		clock:         time.Now,
		httpClient:    &http.Client{},
		errorSeen:     map[string]float64{},
		wake:          make(chan struct{}, 1),
		heartbeatInt:  DefaultHeartbeatInterval,
		flushInterval: DefaultFlushInterval,
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.clock == nil {
		c.clock = time.Now
	}
	if c.httpClient == nil {
		c.httpClient = &http.Client{}
	}
	if !versionRe.MatchString(c.appVersion) {
		c.appVersion = "0.0.0"
	}
	c.osName = normalizeOSName(c.osName)
	c.arch = normalizeArchName(c.arch)
	if !validUUID(c.sessionID) {
		c.sessionID = newUUID()
	}
	c.startedAt = c.clock()
	c.endpoint = resolveEndpoint(endpoint)
	c.statePath = resolveStatePath(stateFilePath)
	c.installID, c.queue, c.forgetPending = c.loadState()
	c.saveLocked()
	return c
}

func resolveEndpoint(endpoint string) string {
	if ep := strings.TrimSpace(endpoint); ep != "" {
		return ep
	}
	return defaultEndpoint()
}

// DefaultEndpointFromEnv mirrors Python's default_endpoint().
func DefaultEndpointFromEnv() string { return defaultEndpoint() }

func defaultEndpoint() string {
	if ep := strings.TrimSpace(os.Getenv(endpointEnv)); ep != "" {
		return ep
	}
	return DefaultEndpoint
}

var falseyEnv = map[string]bool{"0": true, "false": true, "no": true, "off": true, "": true}

// TestBuildHeader is sent by test builds so the collector can drop their
// events even if a build somehow bypasses the client-side block.
const TestBuildHeader = "X-TLR-Test-Build"

// IsTestBuild reports whether this binary is a test build, using the same
// signals as main.go's testBuild(): TLR_TEST_BUILD or a test_build marker
// beside the executable (staged by scripts/build-go.ps1 for the installer
// and portable zip).
func IsTestBuild() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TLR_TEST_BUILD"))) {
	case "1", "true", "yes", "on":
		return true
	}
	for _, dir := range []string{paths.ExeDir(), "."} {
		if _, err := os.Stat(filepath.Join(dir, "test_build")); err == nil {
			return true
		}
	}
	return false
}

// EnvDisabled reports whether the environment disables telemetry
// (test builds, TLR_TELEMETRY falsey, CI truthy, or PYTEST_CURRENT_TEST set),
// mirroring Python's env_disabled() plus the test-build guard.
func EnvDisabled() bool { return envDisabled() }

func envDisabled() bool {
	if IsTestBuild() {
		return true
	}
	if raw, ok := os.LookupEnv(enabledEnv); ok && falseyEnv[strings.ToLower(strings.TrimSpace(raw))] {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CI"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return os.Getenv("PYTEST_CURRENT_TEST") != ""
}

func resolveStatePath(p string) string {
	if p == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, ".local", "share", "TikTokLiveRecorder", "telemetry_state.json")
		}
		return "telemetry_state.json"
	}
	if strings.HasSuffix(strings.ToLower(p), ".json") {
		return p
	}
	return filepath.Join(p, "telemetry_state.json")
}

func normalizeOSName(s string) string {
	name := strings.ToLower(strings.TrimSpace(s))
	if tokenRe.MatchString(name) {
		return name
	}
	return "other"
}

func normalizeArchName(s string) string {
	raw := strings.ToLower(strings.TrimSpace(s))
	switch raw {
	case "amd64", "x64":
		raw = "x86_64"
	case "arm64":
		raw = "aarch64"
	}
	if tokenRe.MatchString(raw) {
		return raw
	}
	return "other"
}

func validUUID(s string) bool {
	if uuidDashRe.MatchString(s) || uuidPlainRe.MatchString(s) {
		return true
	}
	// Python's uuid.UUID also accepts braced forms.
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		inner := s[1 : len(s)-1]
		return uuidDashRe.MatchString(inner) || uuidPlainRe.MatchString(inner)
	}
	return false
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fallback should never happen; derive from time+pid entropy
		// rather than failing construction.
		n := time.Now().UnixNano() ^ int64(os.Getpid())<<32
		for i := range b {
			b[i] = byte(n >> (8 * (i % 8)))
			n = n*6364136223846793005 + 1442695040888963407
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant RFC 4122
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func randomHex8() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", uint32(time.Now().UnixNano()))
	}
	return hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------- identity

// InstallID returns the persistent installation UUID.
func (c *Client) InstallID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.installID
}

// SessionID returns this launch's session UUID.
func (c *Client) SessionID() string { return c.sessionID }

// Queued returns the number of events waiting in the on-disk queue.
func (c *Client) Queued() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue)
}

// Endpoint returns the resolved collector base URL.
func (c *Client) Endpoint() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endpoint
}

// SetEndpoint updates the collector URL ("" resolves via env/default),
// mirroring refresh(endpoint=...).
func (c *Client) SetEndpoint(endpoint string) {
	c.mu.Lock()
	c.endpoint = resolveEndpoint(endpoint)
	c.mu.Unlock()
}

// Enabled mirrors Python's enabled property: endpoint present, not
// env-disabled, and the enabled func (nil = true) currently true.
func (c *Client) Enabled() bool { return c.isEnabled() }

func (c *Client) isEnabled() bool {
	c.mu.Lock()
	ep := c.endpoint
	c.mu.Unlock()
	if ep == "" || envDisabled() {
		return false
	}
	if c.enabledFn == nil {
		return true
	}
	return c.enabledFn()
}

func (c *Client) loadState() (string, []json.RawMessage, *bool) {
	installID := newUUID()
	var queue []json.RawMessage
	data, err := os.ReadFile(c.statePath)
	if err != nil {
		return installID, queue, nil
	}
	var raw struct {
		InstallID     string            `json:"install_id"`
		Queue         []json.RawMessage `json:"queue"`
		ForgetPending *bool             `json:"forget_pending"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return installID, queue, nil
	}
	if validUUID(raw.InstallID) {
		installID = raw.InstallID
	}
	for _, ev := range raw.Queue {
		var probe struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(ev, &probe); err == nil && eventTypes[probe.Type] {
			queue = append(queue, ev)
		}
	}
	if len(queue) > MaxQueueEvents {
		queue = queue[len(queue)-MaxQueueEvents:]
	}
	return installID, queue, raw.ForgetPending
}

// saveLocked persists install id + queue atomically. Caller holds c.mu.
func (c *Client) saveLocked() {
	if err := os.MkdirAll(filepath.Dir(c.statePath), 0o755); err != nil {
		return
	}
	tmp := c.statePath + ".tmp-" + randomHex8()
	pairs := []kvPair{
		{k: "install_id", v: c.installID},
		{k: "queue", v: c.queue},
	}
	if c.forgetPending != nil {
		pairs = append(pairs, kvPair{k: "forget_pending", v: *c.forgetPending})
	}
	content := encodeObject(pairs)
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, c.statePath); err != nil {
		// Windows rename-over-existing fallback (loses strict atomicity
		// only in the rare case the direct rename was refused).
		_ = os.Remove(c.statePath)
		if err2 := os.Rename(tmp, c.statePath); err2 != nil {
			_ = os.Remove(tmp)
		}
	}
}

func (c *Client) urlSuffix(suffix string) string {
	c.mu.Lock()
	ep := c.endpoint
	c.mu.Unlock()
	return strings.TrimRight(ep, "/") + suffix
}

// -------------------------------------------------------------- lifecycle

// SetSnapshotProvider registers the snapshot source for heartbeats and
// app_started. A nil func clears it. The provider is called outside the
// client lock and its panics are contained (Python catches them too).
func (c *Client) SetSnapshotProvider(fn func() Snapshot) {
	c.mu.Lock()
	c.snapshotFn = fn
	c.mu.Unlock()
}

func (c *Client) providerSnapshot() (Snapshot, bool) {
	c.mu.Lock()
	fn := c.snapshotFn
	c.mu.Unlock()
	if fn == nil {
		return Snapshot{}, false
	}
	var snap Snapshot
	func() {
		defer func() { _ = recover() }()
		snap = fn()
	}()
	return snap, true
}

// SetHeartbeatInterval overrides the heartbeat cadence (tests).
func (c *Client) SetHeartbeatInterval(d time.Duration) {
	if d <= 0 {
		return
	}
	c.mu.Lock()
	c.heartbeatInt = d
	c.mu.Unlock()
}

// SetFlushInterval overrides the worker flush cadence (tests).
func (c *Client) SetFlushInterval(d time.Duration) {
	if d <= 0 {
		return
	}
	c.mu.Lock()
	c.flushInterval = d
	c.mu.Unlock()
}

func (c *Client) wakeWorker() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Start launches the background worker (heartbeat + flush loop). It is
// idempotent and a no-op while telemetry is disabled.
func (c *Client) Start() {
	if !c.isEnabled() {
		// Mirror Python: still persist a freshly generated install id,
		// which the constructor already did.
		return
	}
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return
	}
	c.running = true
	c.forgetPending = nil // re-enabling starts a new collection cycle
	c.stopCh = make(chan struct{})
	c.doneCh = make(chan struct{})
	stopCh, doneCh := c.stopCh, c.doneCh
	c.saveLocked()
	c.mu.Unlock()
	go c.worker(stopCh, doneCh)
}

// Stop flushes best-effort within flushTimeoutS seconds (<=0 means the
// Python default of 2s), then stops the worker. It never panics and waits
// at most ~1s for the worker to exit, mirroring Python's stop().
func (c *Client) Stop(flushTimeoutS float64) {
	if flushTimeoutS <= 0 {
		flushTimeoutS = 2.0
	}
	func() {
		defer func() { _ = recover() }()
		if c.isEnabled() && c.Queued() > 0 {
			c.FlushSync(flushTimeoutS)
		}
	}()
	c.mu.Lock()
	stopCh := c.stopCh
	doneCh := c.doneCh
	c.running = false
	c.stopCh = nil
	c.doneCh = nil
	c.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(1 * time.Second):
		}
	}
}

// Erase implements the opt-out: wipe the local queue (persisting the same
// install id with an empty queue, exactly like Python's refresh when
// turning off) and best-effort POST the erasure request
// {"install_id": ...} to /api/telemetry/forget. It runs synchronously
// with a 2s timeout (Python uses a daemon thread with the same timeout);
// all errors are swallowed.
func (c *Client) Erase() {
	forgetMu.Lock()
	defer forgetMu.Unlock()
	// Wait for any in-flight flush so no batch can be posted after the forget.
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	pending := true
	c.mu.Lock()
	c.queue = nil
	c.forgetPending = &pending
	install := c.installID
	ep := c.endpoint
	c.saveLocked()
	c.mu.Unlock()
	if IsTestBuild() || ep == "" {
		return
	}
	payload := encodeObject([]kvPair{{k: "install_id", v: install}})
	ok := c.postOutcome(c.urlSuffix("/api/telemetry/forget"), payload, forgetTimeoutS) == "ok"
	ack := !ok
	c.mu.Lock()
	// Re-enabling during the request clears the marker; never overwrite it
	// with an acknowledgement for the old collection cycle.
	if c.forgetPending != nil {
		c.forgetPending = &ack
		c.saveLocked()
	}
	c.mu.Unlock()
}

// ErasePendingIfNeeded attempts POST /api/telemetry/forget for an install id
// already persisted in stateFilePath when telemetry is disabled. It never
// constructs a telemetry client, generates an install id, or queues events.
// The local queue is wiped before the request; a failed attempt persists
// "forget_pending": true so later launches retry, and an acknowledged request
// records "forget_pending": false. Test builds never contact the server.
// It returns true when the server acknowledged erasure.
func ErasePendingIfNeeded(stateFilePath, endpoint string) bool {
	forgetMu.Lock()
	defer forgetMu.Unlock()
	if IsTestBuild() {
		return false
	}
	path := resolveStatePath(stateFilePath)
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var raw struct {
		InstallID     string            `json:"install_id"`
		Queue         []json.RawMessage `json:"queue"`
		ForgetPending *bool             `json:"forget_pending"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return false
	}
	if !validUUID(raw.InstallID) {
		return false
	}
	if raw.ForgetPending != nil && !*raw.ForgetPending {
		return false
	}
	pending := true
	c := &Client{
		installID:     raw.InstallID,
		forgetPending: &pending,
		statePath:     path,
		endpoint:      resolveEndpoint(endpoint),
		httpClient:    &http.Client{},
	}
	c.saveLocked()
	payload := encodeObject([]kvPair{{k: "install_id", v: raw.InstallID}})
	ok := c.postOutcome(c.urlSuffix("/api/telemetry/forget"), payload, forgetTimeoutS) == "ok"
	ack := !ok
	c.forgetPending = &ack
	c.saveLocked()
	return ok
}

// Forget asks the server to delete this installation's data (best effort).
// timeoutS <= 0 means the Python NETWORK_TIMEOUT_S default of 5s.
func (c *Client) Forget(timeoutS float64) bool {
	if timeoutS <= 0 {
		timeoutS = NetworkTimeoutS
	}
	c.mu.Lock()
	install := c.installID
	ep := c.endpoint
	c.mu.Unlock()
	if ep == "" {
		return false
	}
	payload := encodeObject([]kvPair{{k: "install_id", v: install}})
	return c.postOutcome(c.urlSuffix("/api/telemetry/forget"), payload, timeoutS) == "ok"
}

// ------------------------------------------------------------------ events

func (c *Client) sessionDurationS() float64 {
	c.mu.Lock()
	started := c.startedAt
	c.mu.Unlock()
	d := c.clock().Sub(started).Seconds()
	if d < 0 {
		return 0
	}
	return d
}

// AppStarted resets the session start time and queues an app_started
// event carrying the provider snapshot (if any).
func (c *Client) AppStarted() {
	c.mu.Lock()
	c.startedAt = c.clock()
	c.mu.Unlock()
	c.track("app_started", nil)
}

// AppShutdown queues app_shutdown with the session duration.
func (c *Client) AppShutdown() {
	c.track("app_shutdown", map[string]any{"duration_sec": c.sessionDurationS()})
}

// Heartbeat queues a heartbeat with the session duration and the provider
// snapshot (if any). Python's worker calls this on its 5-minute cadence.
func (c *Client) Heartbeat() {
	c.track("heartbeat", map[string]any{"duration_sec": c.sessionDurationS()})
}

// RecordingStarted mirrors Python's recording_started() helper.
func (c *Client) RecordingStarted(automatic bool, concurrentRecordings, accountCount int, username string) bool {
	auto := 0
	if automatic {
		auto = 1
	}
	return c.track("recording_started", map[string]any{
		"automatic":             auto,
		"concurrent_recordings": concurrentRecordings,
		"account_count":         accountCount,
		"username":              username,
	})
}

// RecordingCompleted mirrors Python's recording_completed() helper:
// file_size_mb is derived from size_bytes here (Track itself drops a raw
// size_bytes field, like Python's track()).
func (c *Client) RecordingCompleted(durationSec float64, sizeBytes int64, cdnIndex, cdnCount int, username string) bool {
	sizeMB := 0.0
	if sizeBytes > 0 {
		sizeMB = float64(sizeBytes) / (1024 * 1024)
	}
	return c.track("recording_completed", map[string]any{
		"duration_sec":      durationSec,
		"recording_seconds": durationSec,
		"file_size_mb":      sizeMB,
		"cdn_index":         cdnIndex,
		"cdn_count":         cdnCount,
		"username":          username,
	})
}

// RecordingFailed mirrors Python's recording_failed() helper, including
// its sanitization fallbacks (kind -> "other", stage -> "recording",
// invalid detail dropped).
func (c *Client) RecordingFailed(durationSec float64, errorKind, errorStage, errorDetail string, cdnIndex, cdnCount int, username string) bool {
	if !errorKinds[errorKind] {
		errorKind = "other"
	}
	if !errorStages[errorStage] {
		errorStage = "recording"
	}
	fields := map[string]any{
		"duration_sec":      durationSec,
		"recording_seconds": durationSec,
		"error_kind":        errorKind,
		"error_stage":       errorStage,
		"cdn_index":         cdnIndex,
		"cdn_count":         cdnCount,
		"username":          username,
	}
	if errorDetailRe.MatchString(errorDetail) {
		fields["error_detail"] = errorDetail
	}
	return c.track("recording_failed", fields)
}

// AppError mirrors Python's app_error() helper, including the 60s dedupe
// per (kind, stage, detail). Returns false when deduped, disabled, or the
// event was otherwise dropped. It never panics.
func (c *Client) AppError(errorKind, errorStage, errorDetail string) bool {
	if !errorKinds[errorKind] {
		errorKind = "other"
	}
	if !errorStages[errorStage] {
		errorStage = "app"
	}
	detail := ""
	if errorDetailRe.MatchString(errorDetail) {
		detail = errorDetail
	}
	now := float64(c.clock().UnixNano()) / 1e9
	key := errorKind + "\x00" + errorStage + "\x00" + detail
	c.mu.Lock()
	last, seen := c.errorSeen[key]
	if seen && now-last < ErrorDedupeS {
		c.mu.Unlock()
		return false
	}
	c.errorSeen[key] = now
	c.mu.Unlock()
	fields := map[string]any{"error_kind": errorKind, "error_stage": errorStage}
	if detail != "" {
		fields["error_detail"] = detail
	}
	return c.track("app_error", fields)
}

// Track validates and queues one event. Unknown event types are dropped
// silently (nothing queued, nothing persisted), exactly like Python.
// Allowed fields are copied field-by-field through the allowlist with the
// Python bounds/clamps; every other key in fields (url, filename, cookie,
// message, size_bytes, …) is silently dropped. Recognized keys:
//
//	username string; duration_sec, recording_seconds, file_size_mb float;
//	automatic, concurrent_recordings, account_count, cdn_index, cdn_count
//	numeric (ints); error_kind, error_stage, error_detail strings (only
//	allowlisted values survive); snapshot as Snapshot, *Snapshot or
//	map[string]any.
//
// For app_started/heartbeat without an explicit "snapshot" key, the
// snapshot provider (if registered) supplies it. When disabled, Track
// drops the event and persists nothing.
func (c *Client) Track(eventType string, fields map[string]any) {
	c.track(eventType, fields)
}

func (c *Client) track(eventType string, fields map[string]any) bool {
	if !eventTypes[eventType] {
		return false
	}
	if !c.isEnabled() {
		return false
	}
	if fields == nil {
		fields = map[string]any{}
	}
	var clean []kvPair

	if raw, ok := fields["username"].(string); ok {
		if name, valid := normalizeUsername(raw); valid {
			clean = append(clean, kvPair{k: "username", v: name})
		}
	}
	for _, f := range eventNumericFields {
		raw, present := fields[f.name]
		if !present {
			continue
		}
		v, ok := finiteNumber(raw, f.low, f.high)
		if !ok {
			continue
		}
		if f.integer {
			clean = append(clean, kvPair{k: f.name, v: int64(int(v))})
		} else {
			clean = append(clean, kvPair{k: f.name, v: round3(v)})
		}
	}

	var snapRaw any
	hasSnap := false
	if v, present := fields["snapshot"]; present {
		snapRaw, hasSnap = v, true
	} else if eventType == "app_started" || eventType == "heartbeat" {
		if snap, ok := c.providerSnapshot(); ok {
			snapRaw, hasSnap = snap, true
		}
	}
	if hasSnap {
		if ks := cleanSnapshotValue(snapRaw); len(ks) > 0 {
			clean = append(clean, kvPair{k: "snapshot", v: ks})
		}
	}

	if v, ok := fields["error_kind"].(string); ok && errorKinds[v] {
		clean = append(clean, kvPair{k: "error_kind", v: v})
	}
	if v, ok := fields["error_stage"].(string); ok && errorStages[v] {
		clean = append(clean, kvPair{k: "error_stage", v: v})
	}
	if v, ok := fields["error_detail"].(string); ok && errorDetailRe.MatchString(v) {
		clean = append(clean, kvPair{k: "error_detail", v: v})
	}

	event := c.buildEvent(eventType, clean)
	c.mu.Lock()
	c.forgetPending = nil
	c.queue = append(c.queue, event)
	if overflow := len(c.queue) - MaxQueueEvents; overflow > 0 {
		c.queue = append([]json.RawMessage(nil), c.queue[overflow:]...)
	}
	c.saveLocked()
	c.mu.Unlock()
	c.wakeWorker()
	return true
}

func (c *Client) buildEvent(eventType string, clean []kvPair) json.RawMessage {
	c.mu.Lock()
	install := c.installID
	c.mu.Unlock()
	ts := c.clock().UTC().Format("2006-01-02T15:04:05") + "Z"
	pairs := []kvPair{
		{k: "event_id", v: newUUID()},
		{k: "install_id", v: install},
		{k: "session_id", v: c.sessionID},
		{k: "type", v: eventType},
		{k: "ts", v: ts},
		{k: "app_version", v: c.appVersion},
		{k: "os", v: c.osName},
		{k: "arch", v: c.arch},
	}
	pairs = append(pairs, clean...)
	return json.RawMessage(encodeObject(pairs))
}

// ----------------------------------------------------------------- sending

// FlushSync sends queued events now (bounded to 10 batches of <=20 events,
// each payload under MAX_PAYLOAD_BYTES), mirroring Python's flush_sync.
// timeoutS <= 0 means 5s. It returns the number of accepted events; on
// failure unsent events are requeued in order. A 413 splits the batch and
// drops a single event that is still too large.
func (c *Client) FlushSync(timeoutS float64) int {
	if timeoutS <= 0 {
		timeoutS = NetworkTimeoutS
	}
	if !c.isEnabled() {
		return 0
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	accepted := 0
	for batchIter := 0; batchIter < 10; batchIter++ {
		if !c.isEnabled() {
			break
		}
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.mu.Unlock()
			break
		}
		batch := c.takeBatchLocked(BatchSize)
		c.mu.Unlock()

		todo := [][]json.RawMessage{batch}
		failed := false
		for len(todo) > 0 {
			current := todo[0]
			todo = todo[1:]
			outcome := c.postOutcome(c.urlSuffix("/api/telemetry"), encodePayload(current), timeoutS)
			switch outcome {
			case "ok":
				accepted += len(current)
				c.mu.Lock()
				c.backoffS = 0
				c.saveLocked()
				c.mu.Unlock()
			case "too_large":
				if len(current) > 1 {
					mid := (len(current) + 1) / 2
					todo = append([][]json.RawMessage{current[:mid], current[mid:]}, todo...)
					continue
				}
				// Drop the single oversize event and persist the
				// drained queue (Python drops it in memory too).
				c.mu.Lock()
				c.saveLocked()
				c.mu.Unlock()
			default: // fail
				pending := append([]json.RawMessage(nil), current...)
				for _, part := range todo {
					pending = append(pending, part...)
				}
				c.mu.Lock()
				c.requeueFrontLocked(pending)
				c.saveLocked()
				c.mu.Unlock()
				failed = true
			}
			if failed {
				break
			}
		}
		if failed {
			break
		}
	}
	return accepted
}

// takeBatchLocked removes up to size events staying under MAX_PAYLOAD_BYTES
// (at least one event, mirroring Python's _take_batch_locked).
func (c *Client) takeBatchLocked(size int) []json.RawMessage {
	n := size
	if n > len(c.queue) {
		n = len(c.queue)
	}
	var batch []json.RawMessage
	for _, ev := range c.queue[:n] {
		if len(batch) > 0 && len(encodePayload(append(append([]json.RawMessage(nil), batch...), ev))) > MaxPayloadBytes {
			break
		}
		batch = append(batch, ev)
	}
	c.queue = append([]json.RawMessage(nil), c.queue[len(batch):]...)
	return batch
}

func (c *Client) requeueFrontLocked(batch []json.RawMessage) {
	merged := append(append([]json.RawMessage(nil), batch...), c.queue...)
	if overflow := len(merged) - MaxQueueEvents; overflow > 0 {
		merged = append([]json.RawMessage(nil), merged[overflow:]...)
	}
	c.queue = merged
}

// postOutcome performs one POST and classifies the result as
// "ok" / "too_large" / "fail". It never panics.
func (c *Client) postOutcome(url string, payload []byte, timeoutS float64) (outcome string) {
	defer func() {
		if recover() != nil {
			outcome = "fail"
		}
	}()
	if timeoutS < 0.1 {
		timeoutS = 0.1
	}
	if c.transport != nil {
		switch c.transport(url, payload, timeoutS) {
		case "ok":
			return "ok"
		case "too_large", "413":
			return "too_large"
		default:
			return "fail"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutS*float64(time.Second)))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "fail"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "LiveRecorderStudio-Telemetry/1")
	if IsTestBuild() {
		req.Header.Set(TestBuildHeader, "1")
	}
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "fail"
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return "ok"
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return "too_large"
	default:
		return "fail"
	}
}

func (c *Client) worker(stopCh, doneCh chan struct{}) {
	defer close(doneCh)
	nextHeartbeat := time.Now().Add(c.heartbeatInt)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		now := time.Now()
		if !now.Before(nextHeartbeat) {
			func() {
				defer func() { _ = recover() }()
				c.Heartbeat()
			}()
			c.mu.Lock()
			interval := c.heartbeatInt
			c.mu.Unlock()
			nextHeartbeat = time.Now().Add(interval)
		}
		c.mu.Lock()
		flushInterval := c.flushInterval
		c.mu.Unlock()
		// Python: timeout = min(FLUSH_INTERVAL_S, max(0.5, remaining))
		wait := flushInterval
		hbWait := time.Until(nextHeartbeat)
		if hbWait < 500*time.Millisecond {
			hbWait = 500 * time.Millisecond
		}
		if hbWait < wait {
			wait = hbWait
		}
		select {
		case <-stopCh:
			return
		case <-c.wake:
		case <-time.After(wait):
		}
		select {
		case <-stopCh:
			return
		default:
		}
		if !c.isEnabled() {
			continue
		}
		sent := c.FlushSync(0)
		if sent > 0 {
			c.mu.Lock()
			c.backoffS = 0
			c.mu.Unlock()
		} else if c.Queued() > 0 {
			c.mu.Lock()
			b := c.backoffS * 2
			if b < 5 {
				b = 5
			}
			if b > 300 {
				b = 300
			}
			c.backoffS = b
			c.mu.Unlock()
			// Like Python's _stop.wait(backoff): new events do not
			// interrupt the backoff sleep, only Stop does.
			select {
			case <-stopCh:
				return
			case <-time.After(time.Duration(b * float64(time.Second))):
			}
		}
	}
}
