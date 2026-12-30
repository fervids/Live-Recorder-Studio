// Package recorder is the Go counterpart of RecordingJob in
// src/gui/recorder_service.py (manual mode; automatic/watch mode arrives
// with the Phase 4 scheduler, which reuses this job engine).
package recorder

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/naming"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

const (
	maxNetworkRetries = 5
	maxStallUnknown   = 2
	maxStallAlive     = 3
	// In-place reconnect budgets for a candidate that already delivered a
	// usable segment: a lag or a clean CDN EOF should not end a recording
	// whose creator is still live (maintainer decision 2026-12-14,
	// superseding the Python finish-on-stall semantics).
	maxStallReconnects = 5
	maxEOFReconnects   = 5
	// Periodic liveness verification while chunks are flowing: a CDN can
	// keep delivering bytes (e.g. an ended-room slate) long after the
	// creator went offline, and neither EOF nor stall handling ever fires
	// then. Two consecutive known-ended checks finish the session, so one
	// glitchy room-info response cannot kill a healthy recording.
	maxEndedLiveChecks = 2
	recordFlushBytes   = 128 * 1024
	reconnectBaseS     = 0.1
	reconnectMaxS      = 2.0
	minStreamBytes     = 4096
	// Upstream 3256c34: a connection lasting >=5s resets the quick-close
	// counter; consecutive quick closes back off 4/8/10s (capped at 10s).
	quickCloseWindow = 5 * time.Second
	recoveryStallS   = 5 * time.Second
	reconnectGrace   = 5 * time.Second
)

// API is the subset of tiktok.API the recorder needs (test seam).
type API interface {
	GetRoomAndUserFromURL(ctx context.Context, url string) (string, string, error)
	GetUserFromRoomID(ctx context.Context, roomID string) (string, error)
	GetRoomIDFromUser(ctx context.Context, user string) (string, error)
	ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error)
	DownloadLiveStream(ctx context.Context, url string, emit func([]byte) bool) error
	RefreshSessions()
	Shutdown()
	Close()
}

// Stats mirrors RecordingStats.
type Stats struct {
	Username     string  `json:"username"`
	RoomID       string  `json:"room_id"`
	OutputFile   string  `json:"output_file"`
	Elapsed      float64 `json:"elapsed"`
	BytesWritten int64   `json:"bytes_written"`
	Status       string  `json:"status"`
	Message      string  `json:"message"`
	StartedAt    float64 `json:"started_at"`
	LiveURLIndex int     `json:"live_url_index"`
	LiveURLTotal int     `json:"live_url_total"`
}

// Job mirrors RecordingJob (manual mode).
type Job struct {
	Username  string
	RoomID    string
	LiveURL   string
	Mode      string // "manual" (Phase 2); "automatic" reserved
	OutputDir string
	// FilenameTemplate names the output file (blank = naming.DefaultTemplate);
	// Title is the live title it may reference.
	FilenameTemplate string
	Title            string
	Proxy            string
	Bitrate          string
	FFmpegPath       string
	MinFreeGB        float64
	Encoder          string
	DurationSec      int
	StallTimeout     float64 // seconds; 0 → 30
	// LiveCheckInterval is how often the recorder re-verifies that the
	// room is still live while streaming (seconds; 0 → 30).
	LiveCheckInterval float64

	PrefetchedStreams []tiktok.Stream
	PrefetchedAt      float64

	OnEvent func(kind string, payload map[string]any)
	OnStats func(stats Stats)

	// NewAPI builds an API client for the given proxy ("" = direct).
	// Mirrors RecordingJob._api(proxy_override).
	NewAPI func(proxy string) API

	mu           sync.Mutex
	stats        Stats
	stopCh       chan struct{}
	stopOnce     sync.Once
	doneCh       chan struct{}
	startOnce    sync.Once
	started      bool // guarded by mu; distinguishes never-started from running
	finishedSent bool
	lastPush     time.Time
	apiMu        sync.Mutex
	currentAPI   API
	startTime    float64
	// Single-flight guards and stop-scoped context for long-session
	// re-resolution/reconnect loops.
	resolveMu       sync.Mutex
	refreshMu       sync.Mutex
	lifecycleCtx    context.Context
	cancelLifecycle context.CancelFunc
	// waitFn overrides jittered backoff waits in tests (nil = real time).
	waitFn func(seconds, spread, low float64) bool
}

func NewJob(j *Job) *Job {
	if j.StallTimeout <= 0 {
		j.StallTimeout = 30
	}
	if j.LiveCheckInterval <= 0 {
		j.LiveCheckInterval = 30
	}
	if j.Mode == "" {
		j.Mode = "manual"
	}
	if j.FFmpegPath == "" {
		j.FFmpegPath = "ffmpeg"
	}
	if j.Encoder == "" {
		j.Encoder = "auto"
	}
	j.stopCh = make(chan struct{})
	j.doneCh = make(chan struct{})
	j.lifecycleCtx, j.cancelLifecycle = context.WithCancel(context.Background())
	j.stats = Stats{Username: j.Username, RoomID: j.RoomID}
	return j
}

func (j *Job) Stats() Stats {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stats
}

// SetStatusMessage updates status/message (watchdog terminal marking).
func (j *Job) SetStatusMessage(status, message string) {
	j.setStats(func(s *Stats) { s.Status = status; s.Message = message })
}

func (j *Job) setStats(fn func(*Stats)) {
	j.mu.Lock()
	fn(&j.stats)
	j.mu.Unlock()
}

func (j *Job) pushStats() {
	if j.OnStats != nil {
		j.OnStats(j.Stats())
	}
}

func (j *Job) pushStatsThrottled() {
	j.mu.Lock()
	now := time.Now()
	if now.Sub(j.lastPush) > 500*time.Millisecond {
		j.lastPush = now
		j.mu.Unlock()
		j.pushStats()
		return
	}
	j.mu.Unlock()
}

func (j *Job) emit(kind, message string) {
	if j.OnEvent != nil {
		j.OnEvent(kind, map[string]any{"message": message})
	}
}

func (j *Job) emitPayload(kind string, payload map[string]any) {
	if j.OnEvent != nil {
		j.OnEvent(kind, payload)
	}
}

func (j *Job) isStopped() bool {
	select {
	case <-j.stopCh:
		return true
	default:
		return false
	}
}

// Start launches the job goroutine (idempotent while running).
func (j *Job) Start() {
	j.startOnce.Do(func() {
		j.mu.Lock()
		j.started = true
		j.mu.Unlock()
		go j.run()
	})
}

// IsRunning reports whether the job goroutine is alive. A never-started
// job is not running (Python: thread is None until start()).
func (j *Job) IsRunning() bool {
	j.mu.Lock()
	started := j.started
	j.mu.Unlock()
	if !started {
		return false
	}
	select {
	case <-j.doneCh:
		return false
	default:
		return true
	}
}

// Done closes when the job goroutine exits.
func (j *Job) Done() <-chan struct{} { return j.doneCh }

func (j *Job) closeStop() {
	j.stopOnce.Do(func() {
		close(j.stopCh)
		if j.cancelLifecycle != nil {
			j.cancelLifecycle()
		}
	})
}

// RequestStop mirrors request_stop (returns True when a stop was requested
// on a running job).
func (j *Job) RequestStop() bool {
	running := j.IsRunning()
	j.closeStop()
	if !running {
		// Still record the stop (matches Python's unconditional set).
		return false
	}
	j.shutdownCurrentAPI()
	j.mu.Lock()
	if j.stats.Status == "starting" || j.stats.Status == "recording" {
		j.stats.Status = "stopping"
		j.stats.Message = "Stopping…"
	}
	j.mu.Unlock()
	j.pushStats()
	return true
}

func (j *Job) shutdownCurrentAPI() {
	j.apiMu.Lock()
	api := j.currentAPI
	j.apiMu.Unlock()
	if api != nil {
		api.Shutdown()
	}
}

func (j *Job) setCurrentAPI(api API) {
	j.apiMu.Lock()
	j.currentAPI = api
	j.apiMu.Unlock()
}

func (j *Job) closeCurrentAPI() {
	j.apiMu.Lock()
	api := j.currentAPI
	j.currentAPI = nil
	j.apiMu.Unlock()
	if api != nil {
		api.Shutdown()
		api.Close()
	}
}

func (j *Job) resetSessionStats(status, message string) {
	j.mu.Lock()
	j.stats.Status = status
	j.stats.Message = message
	j.stats.Elapsed = 0
	j.stats.BytesWritten = 0
	j.stats.StartedAt = 0
	j.stats.OutputFile = ""
	j.mu.Unlock()
	j.pushStats()
}

func (j *Job) waitJittered(seconds, spread, low float64) bool {
	base := seconds
	if base < 0 {
		base = 0
	}
	if spread < 0 {
		spread = 0
	}
	if spread > 1 {
		spread = 1
	}
	lower := 1 - spread
	if low != 0 || spread == 0.5 {
		// Python distinguishes low=None (1-spread) from explicit low; the
		// recorder always passes low explicitly (0.75 / 0.8).
		lower = low
	}
	if lower < 0 {
		lower = 0
	}
	delay := base * (lower + randFloat()*(1+spread-lower))
	select {
	case <-j.stopCh:
		return true
	case <-time.After(time.Duration(delay * float64(time.Second))):
		return false
	}
}

func randFloat() float64 {
	// Auto-seeded per-process entropy avoids lockstep jitter across several
	// concurrent recordings that start at the same instant.
	return rand.Float64()
}

// --- stream URL helpers (mirror _is_usable_stream_url/_usable_stream_urls) --

func isUsableStreamURL(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	lowered := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(lowered, "rtmp://") || strings.HasPrefix(lowered, "rtmps://") {
		return false
	}
	// HLS playlists are valid capture inputs, so they stay in the usable
	// set. Only RTMP is excluded here, as before.
	return true
}

func usableFromStreams(streams []tiktok.Stream) []string {
	urls := []string{}
	seen := map[string]bool{}
	for _, s := range streams {
		format := strings.ToLower(strings.TrimSpace(s.Format))
		if format != "" && format != "flv" && format != "hls" && format != "m3u8" {
			continue
		}
		if !isUsableStreamURL(s.URL) || seen[s.URL] {
			continue
		}
		seen[s.URL] = true
		urls = append(urls, s.URL)
	}
	return urls
}

func usableFromStrings(strs []string) []string {
	urls := []string{}
	seen := map[string]bool{}
	for _, s := range strs {
		if !isUsableStreamURL(s) || seen[s] {
			continue
		}
		seen[s] = true
		urls = append(urls, s)
	}
	return urls
}

func (j *Job) buildOutputPath(user string) (string, error) {
	safe, err := naming.CreatorFolder(user)
	if err != nil {
		return "", err
	}
	root := "."
	if j.OutputDir != "" {
		root = filepath.Join(j.OutputDir, safe)
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
	}
	base := naming.Render(j.FilenameTemplate, safe, j.Title, time.Now())
	for suffix := 0; ; suffix++ {
		extra := ""
		if suffix > 0 {
			extra = fmt.Sprintf("_%d", suffix)
		}
		filename := fmt.Sprintf("%s%s_flv.mp4", base, extra)
		raw := filepath.Join(root, filename)
		final := ffconv.Renamed(raw, ".mp4")
		honest := ffconv.Renamed(raw, ".flv")
		sidecar := recordings.CompanionPath(final, ".json")
		thumb := recordings.CompanionPath(final, ".jpg")
		collision := false
		for _, p := range []string{raw, final, honest, sidecar, thumb} {
			if _, err := os.Lstat(p); err == nil {
				collision = true
				break
			}
		}
		if collision {
			continue
		}
		f, err := os.OpenFile(raw, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", err
		}
		f.Close()
		if j.OutputDir != "" {
			return raw, nil
		}
		return filename, nil
	}
}

// --- run ---------------------------------------------------------------------

var errFatalHandled = errors.New("fatal handled")

func (j *Job) run() {
	defer close(j.doneCh)
	j.setStats(func(s *Stats) { s.Status = "starting"; s.Message = "Resolving stream…" })
	j.pushStats()
	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				runErr = fmt.Errorf("%v", r)
			}
		}()
		runErr = j.runOnce()
	}()
	if errors.Is(runErr, errFatalHandled) {
		runErr = nil
	} else if runErr != nil {
		if j.isStopped() {
			j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = "Stopped by user" })
			j.emit("log", "Stopped: "+runErr.Error())
		} else {
			j.setStats(func(s *Stats) { s.Status = "error"; s.Message = runErr.Error() })
			j.emit("error", runErr.Error())
		}
	}
	j.closeCurrentAPI()
	st := j.Stats()
	if st.Status == "starting" || st.Status == "recording" || st.Status == "stopping" {
		stopped := j.isStopped()
		j.setStats(func(s *Stats) {
			if stopped {
				s.Status = "stopped"
				s.Message = "Stopped"
			} else {
				s.Status = "error"
				s.Message = "Recording ended unexpectedly"
			}
		})
	}
	j.pushStats()
	j.finish("")
}

func (j *Job) finish(file string) {
	j.mu.Lock()
	if j.finishedSent {
		j.mu.Unlock()
		return
	}
	j.finishedSent = true
	j.mu.Unlock()
	payload := map[string]any{"stats": j.Stats()}
	if file != "" {
		payload["file"] = file
	}
	j.emitPayload("finished", payload)
}

func (j *Job) sessionDone(file string) {
	if j.Mode != "automatic" {
		j.finish(file)
		return
	}
	j.emitPayload("session_saved", map[string]any{"stats": j.Stats(), "file": file})
}

func (j *Job) runOnce() error {
	if j.isStopped() {
		return nil
	}
	j.resetSessionStats("starting", "Resolving stream…")
	api := j.makeAPI(j.Proxy)
	j.setCurrentAPI(api)
	defer func() {
		// Python closes the per-iteration API in _run_once's finally; the
		// run() finally also clears current — double-close is guarded by
		// clearing current here.
		j.apiMu.Lock()
		cur := j.currentAPI
		j.currentAPI = nil
		j.apiMu.Unlock()
		if cur != nil {
			cur.Shutdown()
			cur.Close()
		}
	}()

	user := j.Username
	roomID := j.RoomID
	url := j.LiveURL
	ctx := j.stopContext()

	if url != "" && user == "" && roomID == "" {
		u, r, err := api.GetRoomAndUserFromURL(ctx, url)
		if err != nil {
			return err
		}
		user, roomID = u, r
	}
	if user == "" && roomID != "" {
		if u, err := api.GetUserFromRoomID(ctx, roomID); err == nil {
			user = u
		} else {
			user = j.Username
		}
	}
	if roomID == "" && user != "" {
		r, err := api.GetRoomIDFromUser(ctx, user)
		if err != nil {
			return err
		}
		roomID = r
	}
	if roomID == "" {
		return &tiktok.UserLiveError{Msg: "Could not resolve room — user may have never been live."}
	}
	if user == "" {
		user = j.Username
		if user == "" {
			user = "unknown"
		}
	}
	j.setStats(func(s *Stats) { s.Username = user; s.RoomID = roomID })

	// Direct download connection when a proxy was used for checks.
	if j.Proxy != "" && j.NewAPI != nil {
		direct := j.makeAPI("")
		// Construct replacement first; only then close the old client.
		j.setCurrentAPI(direct)
		api.Shutdown()
		api.Close()
		api = direct
		if j.isStopped() {
			j.shutdownCurrentAPI()
			return nil
		}
	}
	if j.isStopped() {
		return nil
	}

	var liveURLs []string
	usedPrefetch := false
	if len(j.PrefetchedStreams) > 0 && j.PrefetchedAt > 0 && time.Now().Unix()-int64(j.PrefetchedAt) <= 30 {
		liveURLs = usableFromStreams(j.PrefetchedStreams)
		usedPrefetch = len(liveURLs) > 0
		j.PrefetchedStreams = nil
	}
	if len(liveURLs) == 0 {
		if j.isStopped() {
			return nil
		}
		// Initial resolution can itself hit a transient WAF/rate-limit;
		// retry a bounded number of times with jittered backoff rather than
		// failing a multi-hour watch-mode session on one throttle blip.
		var alive bool
		var streams []tiktok.Stream
		var err error
		for attempt := 1; attempt <= maxInitialResolveAttempts; attempt++ {
			alive, _, streams, err = api.ResolveStream(ctx, roomID, user)
			if err == nil || j.isStopped() {
				break
			}
			if isPermanentResolveError(err) || attempt == maxInitialResolveAttempts {
				return err
			}
			j.emit("log", fmt.Sprintf("Room check throttled (%s) — retrying… (%d/%d)",
				truncateStr(err.Error(), 80), attempt, maxInitialResolveAttempts))
			if j.waitBackoff(refreshBackoff(attempt, true, retryAfterOf(err)), 0.25, 0.75) {
				return nil
			}
		}
		if err != nil {
			return err
		}
		if !alive {
			return &tiktok.UserLiveError{Msg: fmt.Sprintf("@%s is not live right now.", user)}
		}
		liveURLs = usableFromStreams(streams)
	}
	if len(liveURLs) == 0 {
		return &tiktok.LiveNotFoundError{Msg: "Unable to retrieve live stream URL."}
	}
	j.setStats(func(s *Stats) { s.LiveURLTotal = len(liveURLs) })

	output, err := j.buildOutputPath(user)
	if err != nil {
		return err
	}
	j.setStats(func(s *Stats) { s.OutputFile = output })
	defer j.discardEmptyOutput()
	if j.isStopped() {
		return nil
	}
	j.emit("log", fmt.Sprintf("Recording @%s → %s (1/%d streams)", user, filepath.Base(output), len(liveURLs)))

	err = j.recordURLs(ctx, api, user, roomID, liveURLs, output)
	if errors.Is(err, errFatalHandled) {
		return err
	}
	var notFound *tiktok.LiveNotFoundError
	if errors.As(err, &notFound) {
		if !usedPrefetch || j.isStopped() {
			return err
		}
		alive, _, streams, rerr := api.ResolveStream(ctx, roomID, user)
		if rerr != nil {
			return rerr
		}
		if !alive {
			return &tiktok.UserLiveError{Msg: fmt.Sprintf("@%s is not live right now.", user)}
		}
		fresh := usableFromStreams(streams)
		if len(fresh) == 0 {
			return err
		}
		j.setStats(func(s *Stats) { s.LiveURLTotal = len(fresh) })
		output2, berr := j.buildOutputPath(user)
		if berr != nil {
			return berr
		}
		j.setStats(func(s *Stats) { s.OutputFile = output2 })
		return j.recordURLs(ctx, api, user, roomID, fresh, output2)
	}
	return err
}

// discardEmptyOutput removes a capture that ended without receiving any data,
// and the creator folder if that leaves it empty.
func (j *Job) discardEmptyOutput() {
	output := j.Stats().OutputFile
	if output == "" {
		return
	}
	if st, err := os.Lstat(output); err == nil {
		if !st.Mode().IsRegular() || st.Size() > 0 || os.Remove(output) != nil {
			return
		}
		j.setStats(func(s *Stats) { s.OutputFile = "" })
	}
	if j.OutputDir == "" {
		return
	}
	// A junction is not IsDir, so a creator folder linked elsewhere stays.
	dir := filepath.Dir(output)
	if st, err := os.Lstat(dir); err == nil && st.IsDir() {
		_ = os.Remove(dir)
	}
}

// protocolGroup is a run of consecutive candidate URLs with the same capture
// protocol. Both HLS and FLV capture now write raw connection FLV bytes into
// output; the conversion layer stitches the connections.
type protocolGroup struct {
	hls  bool
	urls []string
}

func groupByProtocol(liveURLs []string) []protocolGroup {
	usable := usableFromStrings(liveURLs)
	var groups []protocolGroup
	for _, u := range usable {
		hls := isHLSURL(u)
		if n := len(groups); n > 0 && groups[n-1].hls == hls {
			groups[n-1].urls = append(groups[n-1].urls, u)
		} else {
			groups = append(groups, protocolGroup{hls: hls, urls: []string{u}})
		}
	}
	return groups
}

// recordURLs picks the capture path for each candidate URL rather than only
// the first one: HLS playlists (.m3u8) go to ffmpeg, FLV candidates keep the
// byte-level recorder. A group that captures no data hands off to the next
// protocol group; a group with data finalises the recording.
func (j *Job) recordURLs(ctx context.Context, api API, user, roomID string, liveURLs []string, output string) error {
	groups := groupByProtocol(liveURLs)
	if len(groups) == 0 {
		return &tiktok.LiveNotFoundError{Msg: "Unable to retrieve live stream URL."}
	}
	var lastErr error
	for i, g := range groups {
		if j.isStopped() {
			return nil
		}
		if g.hls {
			lastErr = j.recordHLS(ctx, api, user, roomID, g.urls, output)
		} else {
			lastErr = j.recordStream(api, user, roomID, g.urls, output)
		}
		if fileSizeOf(output) >= minStreamBytes || j.isStopped() ||
			strings.HasPrefix(j.Stats().Message, "Stopped:") {
			return lastErr
		}
		if lastErr != nil && i < len(groups)-1 {
			continue
		}
		return lastErr
	}
	return lastErr
}

func isHLSURL(raw string) bool {
	lowered := strings.ToLower(raw)
	if i := strings.IndexAny(lowered, "?#"); i >= 0 {
		lowered = lowered[:i]
	}
	return strings.HasSuffix(lowered, ".m3u8") || strings.HasSuffix(lowered, ".m3u")
}

func (j *Job) makeAPI(proxy string) API {
	if j.NewAPI == nil {
		return nil
	}
	return j.NewAPI(proxy)
}

// reconnectDelay mirrors _reconnect_delay.
func reconnectDelay(failures int) float64 {
	exp := failures - 1
	if exp < 0 {
		exp = 0
	}
	d := reconnectBaseS * float64(int64(1)<<uint(exp))
	if d > reconnectMaxS {
		d = reconnectMaxS
	}
	return d
}

// quickCloseDelay mirrors upstream's 4/8/10s backoff for consecutive server
// closes within 5s of connecting (a single quick close reconnects at once).
func quickCloseDelay(quickCloses int) float64 {
	if quickCloses <= 1 {
		return 0
	}
	d := 4.0
	for i := 2; i < quickCloses; i++ {
		d *= 2
		if d >= 10 {
			return 10
		}
	}
	return d
}

// httpStatusOf extracts an HTTP status from typed errors / message text.
func httpStatusOf(err error) int {
	var hs *tiktok.HTTPStatusError
	if errors.As(err, &hs) {
		return hs.Code
	}
	return 0
}

var (
	// Strong TLS phrases only. Python matches text markers solely on
	// OSError instances (ssl.SSLError is itself an OSError); a plain
	// application error merely mentioning "ssl"/"tls"/"handshake" stays
	// fatal there (ValueError("ssl config missing")). Go has no OSError
	// type to gate on, so the bare words are dropped from text matching
	// and typed transport/TLS errors (handled before text) carry the
	// general case. Underscores are normalized to spaces before matching
	// so OpenSSL-style "[SSL: WRONG_VERSION_NUMBER]" text still hits.
	tlsTextMarkers  = []string{"decryption failed", "bad record mac", "certificate verify", "unknown protocol", "wrong version number", "record layer", "unexpected eof", "eof occurred in violation", "handshake failure"}
	connTextMarkers = []string{"connection reset", "connection aborted", "connection refused", "broken pipe", "network is unreachable", "host is unreachable"}
	// Winsock WSAETIMEDOUT (10060) text on Windows:
	// "read tcp ...: wsarecv: A connection attempt failed because the
	// connected party did not properly respond after a period of time, or
	// established connection failed because connected host has failed to respond."
	// Go's Windows syscall.Errno.Timeout() does not include WSAETIMEDOUT,
	// so net.Error.Timeout() and httpclient.IsTransientTransportError miss it.
	wsaTextMarkers     = []string{"wsarecv", "wsasend", "wsaconnect", "wsaetimedout", "a connection attempt failed because the connected party did not properly respond", "connected host has failed to respond"}
	networkNameMarkers = []string{"SSLError", "ProtocolError", "ReadTimeout", "MaxRetryError", "ChunkedEncoding", "ConnectionError", "IncompleteRead", "RemoteDisconnected", "BadStatusLine", "TimeoutError"}
)

func errorChainText(err error) string {
	parts := []string{}
	for e := err; e != nil; e = errors.Unwrap(e) {
		parts = append(parts, fmt.Sprintf("%T: %s", e, e.Error()))
	}
	return strings.Join(parts, " | ")
}

func isSSLError(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		name := strings.ToLower(fmt.Sprintf("%T", e))
		if strings.Contains(name, "ssl") || strings.Contains(name, "tls") {
			return true
		}
	}
	text := strings.ReplaceAll(strings.ToLower(errorChainText(err)), "_", " ")
	for _, m := range tlsTextMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// winsockTransientErrno matches Winsock transport errnos in an error chain.
// Go's Windows syscall package does not define WSAETIMEDOUT (10060) and
// syscall.Errno.Timeout() only covers EAGAIN/EWOULDBLOCK/ETIMEDOUT.
func winsockTransientErrno(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		var errno syscall.Errno
		if !errors.As(e, &errno) {
			continue
		}
		switch uintptr(errno) {
		// WSAENETUNREACH, WSAENETRESET, WSAECONNABORTED, WSAECONNRESET,
		// WSAETIMEDOUT, WSAEHOSTDOWN, WSAEHOSTUNREACH.
		case 10051, 10052, 10053, 10054, 10060, 10064, 10065:
			return true
		}
	}
	return false
}

// isRetryableNetworkError mirrors _is_retryable_network_error (Go adaptation:
// transport classification + TLS/connection/Winsock text markers on wrapped chains).
func isRetryableNetworkError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var hs *tiktok.HTTPStatusError
	if errors.As(err, &hs) {
		return false
	}
	if httpclient.IsTransientTransportError(err) || winsockTransientErrno(err) {
		return true
	}
	text := strings.ReplaceAll(strings.ToLower(errorChainText(err)), "_", " ")
	for _, markers := range [][]string{tlsTextMarkers, connTextMarkers, wsaTextMarkers} {
		for _, m := range markers {
			if strings.Contains(text, m) {
				return true
			}
		}
	}
	for _, m := range networkNameMarkers {
		if strings.Contains(errorChainText(err), m) {
			return true
		}
	}
	return false
}
