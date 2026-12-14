package cookiehelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// rawResult is a raw CDP JSON-RPC result payload.
type rawResult = json.RawMessage

// cdpCookie is one cookie entry from Network.getAllCookies.
type cdpCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

// cdpProtocolError is a DevTools error response (as opposed to a
// transport failure). Its message comes from the browser and never
// contains cookie values for getAllCookies failures.
type cdpProtocolError struct {
	Code    int
	Message string
}

func (e *cdpProtocolError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("DevTools error %d: %s", e.Code, e.Message)
	}
	return "DevTools error: " + e.Message
}

func parseCookiesResult(raw rawResult) (map[string]any, error) {
	var parsed struct {
		Cookies []cdpCookie `json:"cookies"`
	}
	if len(raw) == 0 {
		raw = rawResult("{}")
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse DevTools cookies: %w", err)
	}
	return filterTikTokCookies(parsed.Cookies), nil
}

// debugTarget is one entry of the HTTP /json/list response.
type debugTarget struct {
	Type                 string `json:"type"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	URL                  string `json:"url"`
}

// pickPageTarget mirrors Python _target's selection: the first target of
// type "page" with a webSocketDebuggerUrl.
func pickPageTarget(targets []debugTarget) (string, bool) {
	for _, t := range targets {
		if t.Type == "page" && t.WebSocketDebuggerURL != "" {
			return t.WebSocketDebuggerURL, true
		}
	}
	return "", false
}

// discoverTargetLocked polls http://127.0.0.1:<port>/json/list until a
// page target appears (Python _target: 12s deadline, 0.4s interval, 1s
// per-request timeout), or returns ErrBrowserDidNotStart.
func (im *Importer) discoverTargetLocked(port int) (string, error) {
	if im.discoverTarget != nil {
		return im.discoverTarget(port)
	}
	timeout := im.targetTimeout
	if timeout <= 0 {
		timeout = defaultTargetTimeout
	}
	poll := im.targetPoll
	if poll <= 0 {
		poll = defaultTargetPoll
	}
	deadline := time.Now().Add(timeout)
	for {
		if wsURL, ok := im.fetchPageTargetOnce(port); ok {
			return wsURL, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", ErrBrowserDidNotStart
		}
		if poll < remaining {
			time.Sleep(poll)
		} else {
			time.Sleep(remaining)
		}
	}
}

func (im *Importer) fetchPageTargetOnce(port int) (string, bool) {
	client := im.httpClientOrDefault()
	url := fmt.Sprintf("http://127.0.0.1:%d/json/list", port)
	resp, err := client.Get(url)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", false
	}
	var targets []debugTarget
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&targets); err != nil {
		return "", false
	}
	wsURL, ok := pickPageTarget(targets)
	return wsURL, ok
}

func (im *Importer) httpClientOrDefault() *http.Client {
	if im.httpClient != nil {
		return im.httpClient
	}
	return &http.Client{
		Timeout:   defaultHTTPTimeout,
		Transport: &http.Transport{Proxy: nil},
	}
}

// cdpClient is a tiny WebSocket JSON-RPC client for the DevTools
// protocol (Python _CDP).
type cdpClient struct {
	conn    *websocket.Conn
	timeout time.Duration
	nextID  int
}

func dialCDP(wsURL string, timeout time.Duration) (*cdpClient, error) {
	if timeout <= 0 {
		timeout = defaultCDPTimeout
	}
	parsed, err := url.Parse(wsURL)
	if err != nil {
		return nil, fmt.Errorf("parse DevTools url: %w", err)
	}
	origin := "http://" + parsed.Host
	if parsed.Host == "" {
		origin = "http://127.0.0.1"
	}
	config, err := websocket.NewConfig(wsURL, origin)
	if err != nil {
		return nil, err
	}
	config.Dialer = &net.Dialer{Timeout: timeout}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := config.DialContext(ctx)
	if err != nil {
		// DialError embeds the debugger URL (loopback host/port only,
		// no session material); keep the message generic like Python's
		// handshake failures.
		return nil, errors.New("DevTools WebSocket handshake failed")
	}
	return &cdpClient{conn: conn, timeout: timeout}, nil
}

func (c *cdpClient) close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

type cdpRequest struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type cdpErrorDetail struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cdpResponse struct {
	ID     *int            `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *cdpErrorDetail `json:"error"`
}

// call sends one JSON-RPC request and waits for the response with the
// matching id, skipping unsolicited DevTools events in between (Python
// _CDP.call).
func (c *cdpClient) call(method string, params any) (rawResult, error) {
	c.nextID++
	callID := c.nextID

	var paramsRaw json.RawMessage
	if params == nil {
		paramsRaw = json.RawMessage("{}")
	} else {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("encode DevTools %s params: %w", method, err)
		}
		paramsRaw = b
	}

	if err := c.conn.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return nil, err
	}
	if err := websocket.JSON.Send(c.conn, cdpRequest{ID: callID, Method: method, Params: paramsRaw}); err != nil {
		return nil, fmt.Errorf("send DevTools %s: %w", method, err)
	}
	if err := c.conn.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return nil, err
	}
	for {
		var resp cdpResponse
		if err := websocket.JSON.Receive(c.conn, &resp); err != nil {
			return nil, fmt.Errorf("read DevTools %s response: %w", method, err)
		}
		if resp.ID == nil || *resp.ID != callID {
			continue // DevTools event, not our response
		}
		if resp.Error != nil {
			return nil, &cdpProtocolError{Code: resp.Error.Code, Message: strings.TrimSpace(resp.Error.Message)}
		}
		if len(resp.Result) == 0 {
			return rawResult("{}"), nil
		}
		return resp.Result, nil
	}
}
