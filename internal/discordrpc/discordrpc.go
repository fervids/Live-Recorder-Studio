// Package discordrpc is the Go port of src/gui/webapp/discord_rpc.py:
// a Discord Rich Presence client speaking the local IPC framed-JSON
// protocol of the Discord desktop client.
//
// Discord exposes a per-user pipe/socket (discord-ipc-0 … discord-ipc-9).
// Opening a connection and sending a HANDSHAKE frame with a registered
// application ("Client ID") lets this process publish SET_ACTIVITY
// frames — the status friends see as Playing … with details, an elapsed
// timer, artwork, and buttons. The client keeps quiet when Discord is
// not installed, reconnects with backoff when Discord (re)starts, and
// reports an unregistered Client ID once (state "invalid") instead of
// retrying forever.
//
// Configure/Update/Shutdown may be called from any goroutine; all socket
// work happens on a client-owned goroutine.
package discordrpc

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// SharedClientID mirrors SHARED_CLIENT_ID in discord_rpc.py: the
// project's own Discord application ("Live Recorder Studio"). An
// Application ID is a public identifier, not a secret. A per-user ID in
// Settings overrides it.
const SharedClientID = "1581849652481753111"

// RepoURL mirrors REPO_URL in discord_rpc.py.
const RepoURL = "https://github.com/fervids/TikTokLiveRecorderStudio"

// Client states, mirroring the strings returned by Python's
// DiscordRpc.status()["state"].
const (
	StateOff        = "off"
	StateNoID       = "no-id"
	StateSearching  = "searching"
	StateConnecting = "connecting"
	StateConnected  = "connected"
	StateInvalid    = "invalid"
)

const (
	// backoffStart mirrors _BACKOFF_START_S; the factor (1.6) and cap
	// mirror _main's backoff = min(backoff*1.6, _BACKOFF_MAX_S).
	backoffStartDefault = 1 * time.Second
	backoffMaxDefault   = 15 * time.Second
	backoffFactor       = 1.6
	// handshakeTimeoutDefault mirrors _HANDSHAKE_TIMEOUT_S.
	handshakeTimeoutDefault = 10 * time.Second
	// dialTimeoutDefault mirrors the 3s per-pipe dial timeout in
	// _connect_once.
	dialTimeoutDefault = 3 * time.Second
	// pollIntervalDefault mirrors the 0.5s wait in the connected pump.
	pollIntervalDefault = 500 * time.Millisecond
	// waitIntervalDefault mirrors the 1.0s waits while disabled/idle,
	// invalid, or waiting out the invalid-id backoff.
	waitIntervalDefault = 1 * time.Second
	// shutdownWaitDefault mirrors shutdown()'s thread.join(timeout=4.0).
	shutdownWaitDefault = 4 * time.Second

	// textLimit mirrors _TEXT_LIMIT (Discord caps text fields at 128
	// bytes; Python stays comfortably under).
	textLimit       = 120
	pipeSlotCount   = 10
	maxButtons      = 2
	invalidCloseCod = 4000
)

// Discord text fields are capped at 128 bytes; stay comfortably under.
const truncateEllipsis = "…"

// Button mirrors one entry of an activity's buttons list.
type Button struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Party mirrors the activity "party" object build_activity sets for
// multi-recording sessions.
type Party struct {
	ID   string `json:"id"`
	Size [2]int `json:"size"`
}

// Activity is the desired Rich Presence payload. It carries the fields
// src/gui/webapp/state.py's _discord_activity ultimately publishes
// (details, state, artwork, buttons, start timestamp), plus optional
// fields for the extras Python's build_activity sets (type,
// status_display_type, details_url/state_url, instance, large_url,
// party); those marshal only when set, so a plain Activity{...} yields
// exactly {details, state, assets, buttons, timestamps}.
type Activity struct {
	Details string
	State   string

	LargeImage string
	LargeText  string
	SmallImage string
	SmallText  string

	Buttons []Button

	// StartEpoch is the elapsed-timer start as milliseconds since the
	// Unix epoch — the exact value Discord expects in
	// timestamps.start and the value Python's _timestamps produces
	// from a float-seconds epoch (int(epoch*1000)). 0 means no
	// timestamps.start. BuildActivity takes float seconds like the
	// Python started_at/since values and converts.
	StartEpoch int64

	// Optional Python build_activity extras; omitted from the wire
	// JSON when zero/nil.
	Type              *int
	StatusDisplayType int
	DetailsURL        string
	StateURL          string
	Instance          *bool
	LargeURL          string
	Party             *Party
}

func (a Activity) isZero() bool {
	return a.Details == "" && a.State == "" &&
		a.LargeImage == "" && a.LargeText == "" &&
		a.SmallImage == "" && a.SmallText == "" &&
		len(a.Buttons) == 0 && a.StartEpoch == 0 &&
		a.Type == nil && a.StatusDisplayType == 0 &&
		a.DetailsURL == "" && a.StateURL == "" &&
		a.Instance == nil && a.LargeURL == "" && a.Party == nil
}

func (a Activity) clone() Activity {
	out := a
	if a.Buttons != nil {
		out.Buttons = append([]Button(nil), a.Buttons...)
	}
	if a.Type != nil {
		v := *a.Type
		out.Type = &v
	}
	if a.Instance != nil {
		v := *a.Instance
		out.Instance = &v
	}
	if a.Party != nil {
		p := *a.Party
		out.Party = &p
	}
	return out
}

// MarshalJSON renders the Discord activity object: details/state,
// assets{large_image,large_text,large_url,small_image,small_text}
// (non-empty fields only, present only when some asset field is set),
// buttons[{label,url}] (empty-label/url entries dropped, capped at
// two like Python's _buttons), and timestamps{start} when StartEpoch
// is positive. Truncation to Discord's byte limits is BuildActivity's
// job, mirroring Python (build_activity truncates; the client passes
// the dict through).
func (a Activity) MarshalJSON() ([]byte, error) {
	type timestamps struct {
		Start int64 `json:"start"`
	}
	type assets struct {
		LargeImage string `json:"large_image,omitempty"`
		LargeText  string `json:"large_text,omitempty"`
		LargeURL   string `json:"large_url,omitempty"`
		SmallImage string `json:"small_image,omitempty"`
		SmallText  string `json:"small_text,omitempty"`
	}
	type partyWire struct {
		ID   string `json:"id"`
		Size [2]int `json:"size"`
	}
	type wire struct {
		Type              *int        `json:"type,omitempty"`
		StatusDisplayType int         `json:"status_display_type,omitempty"`
		State             string      `json:"state,omitempty"`
		StateURL          string      `json:"state_url,omitempty"`
		Instance          *bool       `json:"instance,omitempty"`
		Details           string      `json:"details,omitempty"`
		DetailsURL        string      `json:"details_url,omitempty"`
		Timestamps        *timestamps `json:"timestamps,omitempty"`
		Assets            *assets     `json:"assets,omitempty"`
		Buttons           []Button    `json:"buttons,omitempty"`
		Party             *partyWire  `json:"party,omitempty"`
	}

	w := wire{
		Type:              a.Type,
		StatusDisplayType: a.StatusDisplayType,
		State:             a.State,
		StateURL:          a.StateURL,
		Instance:          a.Instance,
		Details:           a.Details,
		DetailsURL:        a.DetailsURL,
	}
	if a.StartEpoch > 0 {
		w.Timestamps = &timestamps{Start: a.StartEpoch}
	}
	assetVals := assets{
		LargeImage: a.LargeImage,
		LargeText:  a.LargeText,
		LargeURL:   a.LargeURL,
		SmallImage: a.SmallImage,
		SmallText:  a.SmallText,
	}
	if assetVals != (assets{}) {
		w.Assets = &assetVals
	}
	for _, b := range a.Buttons {
		if b.Label == "" || b.URL == "" {
			continue
		}
		w.Buttons = append(w.Buttons, b)
		if len(w.Buttons) >= maxButtons {
			break
		}
	}
	if a.Party != nil {
		w.Party = &partyWire{ID: a.Party.ID, Size: a.Party.Size}
	}
	return json.Marshal(w)
}

// Status mirrors DiscordRpc.status() exactly.
type Status struct {
	Enabled     bool   `json:"enabled"`
	State       string `json:"state"`
	HasClientID bool   `json:"has_client_id"`
	Connected   bool   `json:"connected"`
}

// SetActivityArgs is the "args" object of a SET_ACTIVITY payload
// (_set_activity_payload). Activity is nil to clear the presence
// (Python sends activity=None, JSON null).
type SetActivityArgs struct {
	PID      int       `json:"pid"`
	Activity *Activity `json:"activity"`
}

// SetActivityRequest is the full SET_ACTIVITY payload.
type SetActivityRequest struct {
	Cmd   string          `json:"cmd"`
	Args  SetActivityArgs `json:"args"`
	Nonce string          `json:"nonce"`
}

// NewSetActivityRequest builds a SET_ACTIVITY payload for activity
// (nil clears) with this process's pid and a fresh UUID nonce,
// mirroring _set_activity_payload.
func NewSetActivityRequest(activity *Activity) SetActivityRequest {
	return newSetActivityRequest(activity, os.Getpid(), newUUIDString())
}

func newSetActivityRequest(activity *Activity, pid int, nonce string) SetActivityRequest {
	var act *Activity
	if activity != nil {
		cp := activity.clone()
		act = &cp
	}
	return SetActivityRequest{
		Cmd:   "SET_ACTIVITY",
		Args:  SetActivityArgs{PID: pid, Activity: act},
		Nonce: nonce,
	}
}

func newUUIDString() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is all but impossible; fall back to a
		// time-mixed nonce rather than failing the publish.
		n := uint64(time.Now().UnixNano())
		for i := range b {
			b[i] = byte(n >> (8 * (i % 8)))
		}
	}
	return formatUUID(b)
}

// formatUUID formats b as an RFC 4122 version-4 UUID string, like
// str(uuid.uuid4()) in Python.
func formatUUID(b [16]byte) string {
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var buf [36]byte
	hex.Encode(buf[0:8], b[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], b[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], b[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], b[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], b[10:16])
	return string(buf[:])
}

// truncateText mirrors _truncate: strip, and if over limit bytes cut
// to limit-3 bytes (dropping a split rune), rstrip, append "…".
func truncateText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	if limit <= 3 {
		return truncateEllipsis
	}
	raw := []byte(text)[:limit-3]
	s := strings.ToValidUTF8(string(raw), "")
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	return s + truncateEllipsis
}

// timestampsStartMs mirrors _timestamps: int(float(epoch)*1000) when
// positive, else 0 (no timestamps.start). Non-finite input yields 0
// (Python catches TypeError/ValueError; int(inf) would raise
// OverflowError there — treating it as "none" is the sane port).
func timestampsStartMs(epochSeconds float64) int64 {
	if math.IsNaN(epochSeconds) || math.IsInf(epochSeconds, 0) {
		return 0
	}
	start := int64(epochSeconds * 1000)
	if start > 0 {
		return start
	}
	return 0
}

func makeButtons(buttons ...Button) []Button {
	out := []Button{}
	for _, b := range buttons {
		if b.Label != "" && b.URL != "" {
			out = append(out, Button{Label: truncateText(b.Label, 32), URL: b.URL})
		}
		if len(out) >= maxButtons {
			break
		}
	}
	return out
}

// ActivityJob mirrors one (username, started_at, status) triple
// build_activity consumes. StartedAt is float seconds since the Unix
// epoch (Python time.time() style), as in the Go recorder's
// Stats.StartedAt.
type ActivityJob struct {
	Username  string
	StartedAt float64
	Status    string
}

// Watching mirrors build_activity's watching (username, since) pair;
// Since is float seconds since the Unix epoch.
type Watching struct {
	Username string
	Since    float64
}

// BuildActivityOptions mirrors build_activity's keyword arguments.
type BuildActivityOptions struct {
	Recordings    []ActivityJob
	Converting    []ActivityJob
	Watching      *Watching // nil = none
	LiveCount     int
	MaxConcurrent int
	// BootAt mirrors Python's (currently unused) boot_at argument,
	// kept for signature parity with build_activity.
	BootAt float64
	// Now is float seconds since the Unix epoch; 0 means time.Now(),
	// mirroring Python's `now or time.time()`.
	Now float64
}

// BuildActivity mirrors build_activity: priority recording,
// converting, watching, any creators live, idle. The elapsed timer
// comes from timestamps.start (StartEpoch, milliseconds).
func BuildActivity(opts BuildActivityOptions) Activity {
	_ = opts.BootAt // unused in Python too
	now := opts.Now
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	github := Button{Label: "GitHub repository", URL: RepoURL}

	base := func(details, state, detailsURL string) Activity {
		// type 0 (Playing) is the documented SET_ACTIVITY default;
		// status_display_type 2 puts `details` in the member-list
		// status text. details/state URLs make the text itself link
		// out where custom buttons do not render.
		zero := 0
		inst := false
		activity := Activity{
			Type:              &zero,
			StatusDisplayType: 2,
			State:             truncateText(state, textLimit),
			StateURL:          RepoURL,
			Instance:          &inst,
		}
		if details != "" {
			activity.Details = truncateText(details, textLimit)
			activity.DetailsURL = detailsURL
		}
		return activity
	}
	sorted := func(items []ActivityJob) []ActivityJob {
		out := append([]ActivityJob(nil), items...)
		key := func(item ActivityJob) float64 {
			if item.StartedAt != 0 {
				return item.StartedAt
			}
			return now
		}
		sort.SliceStable(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
		return out
	}
	tiktok := func(username string) string {
		return fmt.Sprintf("https://www.tiktok.com/@%s", username)
	}
	applyAssets := func(activity *Activity, smallText string) {
		activity.LargeImage = "logo"
		activity.LargeText = "Live Recorder Studio"
		activity.LargeURL = RepoURL
		if smallText != "" {
			activity.SmallImage = "live"
			activity.SmallText = truncateText(smallText, 32)
		}
	}
	startFor := func(started float64) int64 {
		if started == 0 {
			started = now
		}
		return timestampsStartMs(started)
	}

	if rec := sorted(opts.Recordings); len(rec) > 0 {
		username := rec[0].Username
		var activity Activity
		if len(rec) == 1 {
			activity = base(fmt.Sprintf("Recording @%s", username), "Capturing the stream", tiktok(username))
			activity.Buttons = makeButtons(
				github,
				Button{Label: fmt.Sprintf("View @%s on TikTok", username), URL: tiktok(username)},
			)
		} else {
			activity = base(fmt.Sprintf("Recording %d creators", len(rec)), "Multi-recording session", RepoURL)
			activity.Buttons = makeButtons(github)
			maxConc := opts.MaxConcurrent
			if maxConc == 0 {
				maxConc = len(rec)
			}
			sizeMax := len(rec)
			if maxConc > sizeMax {
				sizeMax = maxConc
			}
			activity.Party = &Party{ID: "tiktok-live-recorder-recordings", Size: [2]int{len(rec), sizeMax}}
		}
		activity.StartEpoch = startFor(rec[0].StartedAt)
		applyAssets(&activity, "Recording")
		return activity
	}

	if conv := sorted(opts.Converting); len(conv) > 0 {
		username := conv[0].Username
		activity := base(fmt.Sprintf("Converting @%s's recording", username), "Finishing the MP4", tiktok(username))
		activity.StartEpoch = startFor(conv[0].StartedAt)
		applyAssets(&activity, "Converting")
		activity.Buttons = makeButtons(github)
		return activity
	}

	if opts.Watching != nil {
		username := opts.Watching.Username
		activity := base(fmt.Sprintf("Watching @%s", username), "Live preview", tiktok(username))
		activity.StartEpoch = startFor(opts.Watching.Since)
		applyAssets(&activity, "")
		activity.Buttons = makeButtons(
			github,
			Button{Label: fmt.Sprintf("View @%s on TikTok", username), URL: tiktok(username)},
		)
		return activity
	}

	var state string
	if opts.LiveCount != 0 {
		if opts.LiveCount == 1 {
			state = "1 creator live now"
		} else {
			state = fmt.Sprintf("%d creators live now", opts.LiveCount)
		}
	} else {
		state = "Browsing the Studio"
	}
	// Idle: app-name line + state only, no details repeat, no timer.
	activity := base("", state, "")
	activity.StatusDisplayType = 1
	applyAssets(&activity, "")
	activity.Buttons = makeButtons(github)
	return activity
}

// ---------------------------------------------------------------------------
// Client

type handshakePayload struct {
	V        int    `json:"v"`
	ClientID string `json:"client_id"`
}

type closeInfo struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// session is one connection's shared state, the Go counterpart of
// Python's conn dict + _Protocol. The reader goroutine resolves
// ready/lost exactly once; writes are serialized so frames never
// interleave.
type session struct {
	conn      net.Conn
	writeMu   sync.Mutex
	readyCh   chan bool
	readyOnce sync.Once
	lostCh    chan struct{}
	lostOnce  sync.Once

	mu        sync.Mutex
	closeInfo *closeInfo
}

func newSession(conn net.Conn) *session {
	return &session{
		conn:    conn,
		readyCh: make(chan bool, 1),
		lostCh:  make(chan struct{}),
	}
}

func (s *session) resolveReady(ready bool) {
	s.readyOnce.Do(func() { s.readyCh <- ready })
}

func (s *session) markLost() {
	s.lostOnce.Do(func() { close(s.lostCh) })
}

func (s *session) isLost() bool {
	select {
	case <-s.lostCh:
		return true
	default:
		return false
	}
}

func (s *session) setCloseInfo(ci closeInfo) {
	s.mu.Lock()
	s.closeInfo = &ci
	s.mu.Unlock()
}

func (s *session) closeInfoSnapshot() *closeInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closeInfo == nil {
		return nil
	}
	cp := *s.closeInfo
	return &cp
}

func (s *session) sendFrame(opcode uint32, payload []byte) error {
	if s.isLost() {
		return fmt.Errorf("discordrpc: connection lost")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return writeFrame(s.conn, opcode, payload)
}

// Client is a thread-safe Rich Presence publisher with auto-reconnect,
// mirroring DiscordRpc.
type Client struct {
	logFn func(level, msg string)

	// dialPipe is the connection seam: it tries the platform pipe
	// slots in order and returns the first live connection. Tests
	// replace it with a net.Pipe-backed fake Discord.
	dialPipe func() (net.Conn, error)

	// pid is stamped into SET_ACTIVITY payloads; os.Getpid() by
	// default. Tests override it for golden payloads.
	pid int

	mu         sync.Mutex
	enabled    bool
	clientID   string
	state      string
	invalidID  string
	desired    *Activity
	desiredKey string
	hasDesired bool
	sentKey    string
	hasSent    bool
	running    bool
	stopCh     chan struct{}
	stopClosed bool
	wakeCh     chan struct{}
	doneCh     chan struct{}

	// Timing knobs (Python module constants). Tests shrink these.
	backoffStart     time.Duration
	backoffMax       time.Duration
	handshakeTimeout time.Duration
	dialTimeout      time.Duration
	pollInterval     time.Duration
	waitInterval     time.Duration
	shutdownWait     time.Duration
}

// NewClient creates a client. log may be nil (logging discarded); it is
// called as log(level, message) for notable transitions only, like
// DiscordRpc's log.
func NewClient(log func(level, msg string)) *Client {
	c := &Client{
		logFn:            log,
		pid:              os.Getpid(),
		state:            StateOff,
		backoffStart:     backoffStartDefault,
		backoffMax:       backoffMaxDefault,
		handshakeTimeout: handshakeTimeoutDefault,
		dialTimeout:      dialTimeoutDefault,
		pollInterval:     pollIntervalDefault,
		waitInterval:     waitIntervalDefault,
		shutdownWait:     shutdownWaitDefault,
	}
	c.dialPipe = func() (net.Conn, error) {
		return c.defaultDial()
	}
	return c
}

// Configure mirrors DiscordRpc.configure.
func (c *Client) Configure(enabled bool, clientID string) {
	clientID = strings.TrimSpace(clientID)

	c.mu.Lock()
	changed := enabled != c.enabled || clientID != c.clientID
	c.enabled = enabled
	c.clientID = clientID
	switch {
	case !enabled:
		c.state = StateOff
	case clientID == "":
		c.state = StateNoID
	case clientID == c.invalidID:
		c.state = StateInvalid
	case c.state == StateOff || c.state == StateNoID || c.state == StateInvalid:
		c.state = StateSearching
	}
	var stop, wake, done chan struct{}
	start := false
	// Python starts the thread only when the config changed; after a
	// Shutdown that leaves a same-value Configure unable to restart
	// (changed == false). Starting whenever no loop is running is a
	// deliberate deviation fixing that zombie state: the only way to
	// be enabled with an id and not running is post-Shutdown.
	if enabled && clientID != "" && !c.running {
		stop = make(chan struct{})
		wake = make(chan struct{}, 1)
		done = make(chan struct{})
		c.stopCh = stop
		c.stopClosed = false
		c.wakeCh = wake
		c.doneCh = done
		c.running = true
		start = true
	}
	c.mu.Unlock()

	if start {
		go c.run(stop, wake, done)
	} else if changed {
		c.wake()
	}
}

// Update queues a new desired activity. The zero Activity{} clears the
// presence (Python's update(None)). No-op when the activity is
// unchanged from the last update.
func (c *Client) Update(activity Activity) {
	var desired *Activity
	key := "null"
	if !activity.isZero() {
		body, err := json.Marshal(activity)
		if err != nil {
			return
		}
		key = string(body)
		cp := activity.clone()
		desired = &cp
	}
	c.mu.Lock()
	if c.hasDesired && key == c.desiredKey {
		c.mu.Unlock()
		return
	}
	c.desired = desired
	c.desiredKey = key
	c.hasDesired = true
	c.mu.Unlock()
	c.wake()
}

// Clear removes the desired activity (Python's update(None)).
func (c *Client) Clear() {
	c.Update(Activity{})
}

// Status mirrors DiscordRpc.status().
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{
		Enabled:     c.enabled,
		State:       c.state,
		HasClientID: c.clientID != "",
		Connected:   c.state == StateConnected,
	}
}

// Shutdown mirrors DiscordRpc.shutdown: it stops the reconnect loop
// (clearing the activity on a still-open connection first, via the
// loop's normal exit path), waits up to shutdownWait for the loop to
// finish, and leaves the client in state "off".
func (c *Client) Shutdown() {
	c.mu.Lock()
	stop := c.stopCh
	done := c.doneCh
	if stop != nil && !c.stopClosed {
		c.stopClosed = true
		close(stop)
	}
	c.mu.Unlock()

	c.wake()

	if done != nil {
		wait := c.shutdownWait
		if wait <= 0 {
			wait = shutdownWaitDefault
		}
		timer := time.NewTimer(wait)
		select {
		case <-done:
		case <-timer.C:
		}
		timer.Stop()
	}

	c.mu.Lock()
	if done == nil || c.doneCh == done {
		// No newer loop generation has replaced ours meanwhile.
		if done != nil {
			c.running = false
			c.doneCh = nil
			c.stopCh = nil
			c.wakeCh = nil
		}
		c.state = StateOff
	}
	c.mu.Unlock()
}

// ---------------------------------------------------------------------------
// internals

func (c *Client) wake() {
	c.mu.Lock()
	ch := c.wakeCh
	c.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (c *Client) config() (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled, c.clientID
}

func (c *Client) setState(state string) {
	c.mu.Lock()
	c.state = state
	c.mu.Unlock()
}

func (c *Client) note(level, message string) {
	if c.logFn == nil {
		return
	}
	defer func() { _ = recover() }()
	c.logFn(level, message)
}

func isStopped(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// waitChanged mirrors _wait_changed: block until woken, stopped, or
// the timeout elapses (whichever is first).
func waitChanged(stop, wake <-chan struct{}, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-wake:
	case <-stop:
	case <-timer.C:
	}
}

func (c *Client) run(stop, wake <-chan struct{}, done chan struct{}) {
	defer close(done)
	defer func() {
		c.mu.Lock()
		if c.doneCh == done {
			c.running = false
		}
		c.mu.Unlock()
	}()

	backoff := c.backoffStart
	for !isStopped(stop) {
		enabled, clientID := c.config()
		if !enabled || clientID == "" {
			waitChanged(stop, wake, c.waitInterval)
			continue
		}
		c.mu.Lock()
		invalid := clientID == c.invalidID
		c.mu.Unlock()
		if invalid {
			c.setState(StateInvalid)
			waitChanged(stop, wake, c.waitInterval)
			continue
		}
		outcome := c.connectOnce(clientID, stop, wake)
		if isStopped(stop) {
			break
		}
		if outcome == "invalid" {
			waitChanged(stop, wake, c.waitInterval)
			continue
		}
		if outcome == "connected" {
			backoff = c.backoffStart
		}
		backoff = time.Duration(float64(backoff) * backoffFactor)
		if backoff > c.backoffMax {
			backoff = c.backoffMax
		}
		waitChanged(stop, wake, backoff)
	}
}

// connectOnce is one connection attempt; it returns
// "connected"/"invalid"/"" like the Python _connect_once.
func (c *Client) connectOnce(clientID string, stop, wake <-chan struct{}) string {
	dial := c.dialPipe
	if dial == nil {
		dial = c.defaultDial
	}
	conn, err := dial()
	if err != nil {
		c.setState(StateSearching)
		return ""
	}
	if isStopped(stop) {
		_ = conn.Close()
		return ""
	}
	if enabled, id := c.config(); !enabled || id != clientID {
		_ = conn.Close()
		return ""
	}

	sess := newSession(conn)
	go c.readLoop(sess)

	c.setState(StateConnecting)
	c.mu.Lock()
	c.sentKey = ""
	c.hasSent = false
	c.mu.Unlock()

	body, _ := json.Marshal(handshakePayload{V: 1, ClientID: clientID})
	_ = sess.sendFrame(OpHandshake, body)

	ready := false
	stopped := false
	timer := time.NewTimer(c.handshakeTimeout)
	select {
	case ready = <-sess.readyCh:
	case <-sess.lostCh:
		// A READY processed just before the drop still counts
		// (Python's ready future wins in that race).
		select {
		case ready = <-sess.readyCh:
		default:
			ready = false
		}
	case <-stop:
		stopped = true
	}
	timer.Stop()

	if !ready {
		if stopped {
			_ = conn.Close()
			return ""
		}
		ci := sess.closeInfoSnapshot()
		invalid := ci != nil && (ci.Code == invalidCloseCod ||
			strings.Contains(strings.ToLower(ci.Message), "invalid"))
		_ = conn.Close()
		if invalid {
			c.mu.Lock()
			c.invalidID = clientID
			c.state = StateInvalid
			c.mu.Unlock()
			c.note("warn", "Discord rejected the Application ID — check Settings → Discord Application ID.")
			return "invalid"
		}
		return ""
	}

	c.setState(StateConnected)
	c.note("info", "Connected to Discord — Rich Presence is on.")
	c.sendDesired(sess, true)

	// Pump until the connection drops, we are stopped, or the
	// configuration changes under us.
pump:
	for {
		if sess.isLost() || isStopped(stop) {
			break
		}
		if enabled, id := c.config(); !enabled || id != clientID {
			break
		}
		t := time.NewTimer(c.pollInterval)
		select {
		case <-sess.lostCh:
			t.Stop()
			break pump
		case <-wake:
			t.Stop()
		case <-stop:
			t.Stop()
			break pump
		case <-t.C:
		}
		if sess.isLost() {
			break
		}
		if isStopped(stop) {
			break
		}
		if enabled, id := c.config(); !enabled || id != clientID {
			break
		}
		c.sendDesired(sess, false)
	}

	connectedStill := !sess.isLost()
	if connectedStill {
		// Disabling/shutdown/new id: clear so Discord drops the
		// status immediately, then close.
		c.sendActivity(sess, nil)
	}
	_ = conn.Close()
	c.mu.Lock()
	c.sentKey = ""
	c.hasSent = false
	if c.state == StateConnected {
		if c.enabled {
			c.state = StateSearching
		} else {
			c.state = StateOff
		}
	}
	c.mu.Unlock()
	if connectedStill {
		return "connected"
	}
	return ""
}

func (c *Client) readLoop(sess *session) {
	defer sess.markLost()
	for {
		opcode, payload, err := DecodeFrame(sess.conn)
		if err != nil {
			sess.resolveReady(false)
			return
		}
		switch opcode {
		case OpPing:
			_ = sess.sendFrame(OpPong, payload)
		case OpClose:
			var ci closeInfo
			_ = json.Unmarshal(payload, &ci)
			sess.setCloseInfo(ci)
			sess.markLost()
			sess.resolveReady(false)
			return
		case OpFrame:
			var obj struct {
				Evt string `json:"evt"`
				Cmd string `json:"cmd"`
			}
			if err := json.Unmarshal(payload, &obj); err == nil {
				if obj.Evt == "READY" || obj.Cmd == "DISPATCH" {
					sess.resolveReady(true)
				}
			}
		default:
			// Unknown opcodes are ignored, like Python.
		}
	}
}

func (c *Client) sendDesired(sess *session, force bool) {
	c.mu.Lock()
	var desired *Activity
	if c.desired != nil {
		cp := c.desired.clone()
		desired = &cp
	}
	key := c.desiredKey
	if !c.hasDesired {
		key = "null"
	}
	sentKey := c.sentKey
	hasSent := c.hasSent
	c.mu.Unlock()

	if !force && hasSent && key == sentKey {
		return
	}
	if desired == nil && !hasSent {
		return
	}
	if c.sendActivity(sess, desired) {
		c.mu.Lock()
		c.sentKey = key
		c.hasSent = true
		c.mu.Unlock()
	}
}

func (c *Client) sendActivity(sess *session, activity *Activity) bool {
	if sess == nil || sess.isLost() {
		return false
	}
	req := newSetActivityRequest(activity, c.pid, newUUIDString())
	body, err := json.Marshal(req)
	if err != nil {
		return false
	}
	return sess.sendFrame(OpFrame, body) == nil
}

// defaultDial tries the platform pipe slots in order (0..9), like the
// path scan in _connect_once.
func (c *Client) defaultDial() (net.Conn, error) {
	timeout := c.dialTimeout
	if timeout <= 0 {
		timeout = dialTimeoutDefault
	}
	var lastErr error
	for _, path := range pipePaths() {
		conn, err := dialPipePath(path, timeout)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("discordrpc: no pipe paths")
	}
	return nil, lastErr
}
