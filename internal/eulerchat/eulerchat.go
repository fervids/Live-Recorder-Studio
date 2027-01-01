// Package eulerchat saves a live's chat and gifts from Euler Stream's
// WebSocket service while the stream is being recorded.
package eulerchat

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

// Vars so tests can point them at loopback.
var (
	Endpoint = "wss://ws.eulerstream.com"
	APIBase  = "https://api.eulerstream.com"

	retryDelay = 5 * time.Second
)

// Every connection costs API quota, so give up after this many in a row that
// sent nothing, and after this many reconnects in one recording.
const (
	maxFailures   = 3
	maxReconnects = 10
	maxFrame      = 4 << 20
)

// Euler's close codes that callers handle.
const (
	CodeStreamEnded = 4005
	CodeBadKey      = 4401
	CodeNotLive     = 4404
	CodeRestricted  = 4423
	CodeLimit       = 4429
)

// finalCodes are the closes Euler says not to retry.
var finalCodes = map[int]bool{
	1000: true, CodeStreamEnded: true, 4400: true, CodeBadKey: true, 4403: true,
	CodeNotLive: true, CodeRestricted: true, CodeLimit: true,
}

// ErrRejected means Euler answered that the key is not valid.
var ErrRejected = errors.New("Euler Stream rejected this key")

// CheckKey asks Euler whether apiKey is valid, without joining a room.
func CheckKey(ctx context.Context, apiKey string) error {
	return get(ctx, apiKey, "/accounts/me", nil)
}

// Quota is one of a plan's limits. ResetAt is empty when Euler gives no time.
type Quota struct {
	Max       float64 `json:"max"`
	Remaining float64 `json:"remaining"`
	ResetAt   string  `json:"reset_at"`
}

// Usage is what is left of a key's plan. A nil field was not reported.
type Usage struct {
	RoomsDay     *Quota `json:"rooms_day"`
	RequestsDay  *Quota `json:"requests_day"`
	RequestsHour *Quota `json:"requests_hour"`
}

// GetUsage reads apiKey's limits. Euler does not count these reads against the
// plan, but allows only 10 a minute.
func GetUsage(ctx context.Context, apiKey string) (Usage, error) {
	var requests, rooms struct{ Day, Hour *Quota }
	if err := get(ctx, apiKey, "/accounts/me/rate_limits", &requests); err != nil {
		return Usage{}, err
	}
	if err := get(ctx, apiKey, "/accounts/me/rate_limits?type=ROOMS", &rooms); err != nil {
		return Usage{}, err
	}
	return Usage{RoomsDay: rooms.Day, RequestsDay: requests.Day, RequestsHour: requests.Hour}, nil
}

// get calls Euler's REST API and decodes the reply into out, unless out is nil.
func get(ctx context.Context, apiKey, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, APIBase+path, nil)
	if err != nil {
		return errors.New("could not reach Euler Stream")
	}
	req.Header.Set("x-api-key", apiKey)
	// A redirect would carry the key to another address.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("could not reach Euler Stream")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrRejected
	case http.StatusTooManyRequests:
		return errors.New("Euler Stream is getting too many checks. Try again in a minute")
	default:
		return fmt.Errorf("Euler Stream could not answer (HTTP %d)", resp.StatusCode)
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out) != nil {
		return errors.New("Euler Stream sent an unexpected answer")
	}
	return nil
}

// Message is one saved line. At is Unix seconds in the spool file and
// seconds from the start of the recording in the saved file.
type Message struct {
	At       float64 `json:"at,omitempty"`
	T        float64 `json:"t"`
	Type     string  `json:"type"` // "chat", "gift", "viewers" (Count is how many were watching) or "likes" (Count is the live's total)
	User     string  `json:"user"`
	Avatar   string  `json:"avatar,omitempty"` // TikTok picture link; it expires
	Text     string  `json:"text,omitempty"`
	Gift     string  `json:"gift,omitempty"`
	Count    int64   `json:"count,omitempty"`
	Diamonds int64   `json:"diamonds,omitempty"` // the price in coins; TikTok calls it diamondCount
}

// Capture is one creator's running chat connection.
type Capture struct {
	spool      string
	onMessages func([]Message)
	stop       chan struct{}
	done       chan struct{}
	once       sync.Once

	mu   sync.Mutex
	conn *websocket.Conn
	file *os.File
}

// Start connects in the background and appends messages to spool (if not empty), passing each
// batch to onMessages as it arrives. onEnd runs if Euler ends the capture for
// good, with the close code (0 when unknown).
func Start(apiKey, username, spool string, onMessages func([]Message), onEnd func(code int)) *Capture {
	c := &Capture{spool: spool, onMessages: onMessages, stop: make(chan struct{}), done: make(chan struct{})}
	target := Endpoint + "?" + url.Values{"uniqueId": {username}, "apiKey": {apiKey}}.Encode()
	go c.run(target, onEnd)
	return c
}

func (c *Capture) run(target string, onEnd func(code int)) {
	defer close(c.done)
	failures, delay := 0, retryDelay
	for reconnects := 0; ; reconnects++ {
		began := time.Now()
		received, code := c.session(target)
		if received {
			failures = 0
		} else {
			failures++
		}
		select {
		case <-c.stop:
			return
		default:
		}
		if finalCodes[code] || failures >= maxFailures || reconnects >= maxReconnects {
			onEnd(code)
			return
		}
		if time.Since(began) > 10*time.Minute {
			delay = retryDelay
		}
		select {
		case <-c.stop:
			return
		case <-time.After(delay):
		}
		delay = min(delay*3, 60*retryDelay)
	}
}

// session reads one connection until it drops, and reports whether it sent
// anything and the close code, if any.
func (c *Capture) session(target string) (received bool, code int) {
	cfg, err := websocket.NewConfig(target, "http://localhost")
	if err != nil {
		return false, 0
	}
	cfg.Dialer = &net.Dialer{Timeout: 15 * time.Second}
	conn, err := websocket.DialConfig(cfg)
	if err != nil {
		return false, 0
	}
	defer conn.Close()

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	select {
	case <-c.stop: // stopped while dialing
		return false, 0
	default:
	}
	for {
		frame, code, err := readFrame(conn)
		if err != nil {
			return received, code
		}
		if frame != nil {
			received = true
			if messages := Parse(frame); len(messages) > 0 {
				c.write(messages)
				c.onMessages(messages)
			}
		}
	}
}

// readFrame is websocket.Message.Receive that keeps the close code, which
// that function drops. It returns nil for pings and oversized frames.
func readFrame(conn *websocket.Conn) (data []byte, code int, err error) {
	// Pings count as life, so a quiet chat is not reconnected.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
	frame, err := conn.NewFrameReader()
	if err != nil {
		return nil, 0, err
	}
	if frame.PayloadType() == websocket.CloseFrame {
		reason, _ := io.ReadAll(io.LimitReader(frame, 125))
		if len(reason) >= 2 {
			code = int(binary.BigEndian.Uint16(reason))
		}
		return nil, code, io.EOF
	}
	if frame, err = conn.HandleFrame(frame); err != nil || frame == nil {
		return nil, 0, err
	}
	if data, err = io.ReadAll(io.LimitReader(frame, maxFrame+1)); err != nil {
		return nil, 0, err
	}
	if len(data) > maxFrame {
		_, err = io.Copy(io.Discard, frame)
		return nil, 0, err
	}
	return data, 0, nil
}

func (c *Capture) write(messages []Message) {
	// Likes are a running total for the screen, not part of the chat.
	messages = slices.DeleteFunc(slices.Clone(messages), func(m Message) bool { return m.Type == "likes" })
	if c.spool == "" || len(messages) == 0 {
		return // shown on screen only
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		f, err := os.OpenFile(c.spool, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		c.file = f
	}
	now := float64(time.Now().UnixMilli()) / 1000
	enc := json.NewEncoder(c.file)
	for _, m := range messages {
		m.At = now
		_ = enc.Encode(m)
	}
}

// Save moves what was captured so far to dest, timed from startedAt, and
// reports how many messages it wrote. Capture keeps running.
func (c *Capture) Save(dest string, startedAt float64) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return 0, nil
	}
	_ = c.file.Close()
	c.file = nil
	messages, err := Read(c.spool)
	if err != nil {
		return 0, err
	}
	out, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	enc := json.NewEncoder(out)
	for _, m := range messages {
		m.T, m.At = max(0, m.At-startedAt), 0
		if err = enc.Encode(m); err != nil {
			break
		}
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	_ = os.Remove(c.spool)
	return len(messages), nil
}

// Stop disconnects but keeps what was captured for Save. It reports whether
// this was the first call.
func (c *Capture) Stop() (first bool) {
	c.once.Do(func() { close(c.stop); first = true })
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		_ = c.conn.Close()
	}
	return first
}

// Close disconnects and discards anything not saved.
func (c *Capture) Close() {
	c.Stop()
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file != nil {
		_ = c.file.Close()
		c.file = nil
	}
	_ = os.Remove(c.spool)
}

// Read loads a chat file, skipping lines cut short by a crash.
func Read(path string) ([]Message, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := []Message{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m Message
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Type != "" {
			out = append(out, m)
		}
	}
	return out, sc.Err()
}

type event struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

// Parse reads one frame: a bundle {"messages":[...]} or a single event.
// Euler does not document the exact field spellings, so each is read under
// every name its schema packages use.
func Parse(frame []byte) []Message {
	var bundle struct {
		event
		Messages []event `json:"messages"`
	}
	if json.Unmarshal(frame, &bundle) != nil {
		return nil
	}
	events := bundle.Messages
	if events == nil {
		events = []event{bundle.event}
	}
	var out []Message
	for _, e := range events {
		user, _ := e.Data["user"].(map[string]any)
		m := Message{User: text(user, "nickname", "nickName", "uniqueId", "displayId"), Avatar: avatar(user)}
		switch e.Type {
		case "WebcastChatMessage":
			m.Type = "chat"
			if m.Text = text(e.Data, "comment", "content"); m.Text == "" {
				continue
			}
		case "WebcastGiftMessage":
			gift, ok := e.Data["giftDetails"].(map[string]any)
			if !ok {
				gift, _ = e.Data["gift"].(map[string]any)
			}
			// A streak (type 1) repeats until repeatEnd; keep only its total.
			if (number(gift, "giftType", "type") == 1) && !truthy(e.Data["repeatEnd"]) {
				continue
			}
			m.Type = "gift"
			m.Gift = text(gift, "giftName", "name")
			m.Count = max(1, number(e.Data, "repeatCount"))
			m.Diamonds = number(gift, "diamondCount") * m.Count
		case "WebcastLikeMessage":
			m.Type = "likes"
			if m.Count = number(e.Data, "total", "totalLikeCount"); m.Count <= 0 {
				continue
			}
		case "WebcastRoomUserSeqMessage":
			m.Type = "viewers"
			if m.Count = number(e.Data, "viewerCount"); m.Count <= 0 {
				continue
			}
		default:
			continue
		}
		out = append(out, m)
	}
	return out
}

// avatar is the user's smallest picture link. Only https is kept.
func avatar(user map[string]any) string {
	for _, k := range []string{"avatarThumb", "profilePictureThumb", "profilePicture"} {
		image, _ := user[k].(map[string]any)
		for _, list := range []string{"urlList", "url", "urls", "url_list"} {
			urls, _ := image[list].([]any)
			for _, u := range urls {
				if s, ok := u.(string); ok && strings.HasPrefix(s, "https://") {
					return s
				}
			}
		}
	}
	return ""
}

func text(data map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := data[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// number accepts JSON numbers and the strings protobuf JSON uses for int64.
func number(data map[string]any, keys ...string) int64 {
	for _, k := range keys {
		switch v := data[k].(type) {
		case float64:
			return int64(v)
		case string:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n
			}
		}
	}
	return 0
}

func truthy(v any) bool {
	return v == true || v == float64(1) || v == "1"
}
