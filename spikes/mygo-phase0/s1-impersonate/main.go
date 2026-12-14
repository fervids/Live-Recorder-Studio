// S1 probe: same targets and header set as pyprobe.py, via stdlib and via
// uTLS (Chrome ClientHello). Cookie values are never printed.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

var markers = []string{"captcha", "please wait a moment", "challenge", "sigi_state",
	"__universal_data_for_rehydration__", "webapp.user-detail", "status_code", "secsdk"}

type result struct {
	Client      string          `json:"client"`
	URL         string          `json:"url"`
	Status      int             `json:"status,omitempty"`
	Len         int             `json:"len,omitempty"`
	ContentType string          `json:"content_type,omitempty"`
	Markers     map[string]bool `json:"markers,omitempty"`
	Error       string          `json:"error,omitempty"`
	Peet        map[string]any  `json:"peet,omitempty"`
}

func loadCookies(path string) map[string]string {
	if path == "" || path == "none" {
		return nil
	}
	if path == "biggest" {
		cands, _ := filepath.Glob(filepath.Join(os.Getenv("LOCALAPPDATA"), "TikTokLiveRecorder", "cookies-*.json"))
		best := map[string]string(nil)
		for _, p := range cands {
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var doc struct {
				Cookies map[string]string `json:"cookies"`
			}
			if json.Unmarshal(data, &doc) == nil && len(doc.Cookies) > len(best) {
				best = doc.Cookies
			}
		}
		return best
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Cookies map[string]string `json:"cookies"`
	}
	if json.Unmarshal(data, &doc) == nil && len(doc.Cookies) > 0 {
		return doc.Cookies
	}
	var flat map[string]string
	if json.Unmarshal(data, &flat) == nil {
		return flat
	}
	return nil
}

func cookieHeader(c map[string]string) string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+c[k])
	}
	return strings.Join(parts, "; ")
}

func probe(client *http.Client, name, url string, headers map[string]string, cookies map[string]string, useCookies bool) result {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if useCookies && cookies != nil && strings.Contains(url, "tiktok.com") {
		req.Header.Set("Cookie", cookieHeader(cookies))
	}
	resp, err := client.Do(req)
	if err != nil {
		return result{Client: name, URL: url, Error: fmt.Sprintf("%T: %v", err, err)[:240]}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	low := strings.ToLower(string(body))
	if len(low) > 200000 {
		low = low[:200000]
	}
	m := map[string]bool{}
	for _, mk := range markers {
		m[mk] = strings.Contains(low, mk)
	}
	return result{Client: name, URL: url, Status: resp.StatusCode, Len: len(body),
		ContentType: resp.Header.Get("Content-Type"), Markers: m}
}

func peet(client *http.Client, name string) result {
	resp, err := client.Get("https://tls.peet.ws/api/all")
	if err != nil {
		return result{Client: name, URL: "https://tls.peet.ws/api/all", Error: fmt.Sprintf("%T: %v", err, err)[:240]}
	}
	defer resp.Body.Close()
	var d map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		return result{Client: name, URL: "peet", Error: err.Error()}
	}
	fp := map[string]any{}
	var walk func(obj any, prefix string)
	walk = func(obj any, prefix string) {
		m, ok := obj.(map[string]any)
		if !ok {
			return
		}
		for k, v := range m {
			lk := strings.ToLower(k)
			if _, isMap := v.(map[string]any); isMap {
				walk(v, prefix+k+".")
				continue
			}
			if _, isList := v.([]any); isList {
				continue
			}
			if strings.Contains(lk, "ja3") || strings.Contains(lk, "ja4") || strings.Contains(lk, "peet") ||
				strings.Contains(lk, "http_version") || strings.Contains(lk, "tls_version") {
				s := fmt.Sprint(v)
				if len(s) > 220 {
					s = s[:220]
				}
				fp[prefix+k] = s
			}
		}
	}
	walk(d, "")
	return result{Client: name, URL: "https://tls.peet.ws/api/all", Status: resp.StatusCode, Peet: fp}
}

func utlsClient() *http.Client {
	dialTLS := func(ctx context.Context, network, addr string, cfg *tls.Config) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if cfg != nil && cfg.ServerName != "" {
			host = cfg.ServerName
		}
		raw, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		uconn := utls.UClient(raw, &utls.Config{ServerName: host, RootCAs: nil, NextProtos: []string{"h2", "http/1.1"}}, utls.HelloChrome_131)
		if err := uconn.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, err
		}
		return uconn, nil
	}
	_ = tls.VersionTLS13
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http2.Transport{DialTLSContext: dialTLS, AllowHTTP: false},
	}
}

func main() {
	mode := flag.String("mode", "utls", "std|utls")
	cookiesPath := flag.String("cookies", "biggest", "biggest|none|<path>")
	headersPath := flag.String("headers", "headers.json", "profile headers exported by pyprobe.py")
	roomID := flag.String("roomid", "", "if set, also probe webcast room/info for this room")
	flag.Parse()

	headers := map[string]string{}
	if *headersPath != "none" {
		hdata, err := os.ReadFile(*headersPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "headers:", err)
			os.Exit(2)
		}
		if err := json.Unmarshal(hdata, &headers); err != nil {
			fmt.Fprintln(os.Stderr, "headers json:", err)
			os.Exit(2)
		}
	}
	cookies := loadCookies(*cookiesPath)
	fmt.Printf("mode=%s cookies=%v\n", *mode, cookies != nil)

	var client *http.Client
	name := "go-" + *mode
	if *mode == "utls" {
		client = utlsClient()
	} else {
		client = &http.Client{Timeout: 30 * time.Second}
	}

	targets := []string{
		"https://www.tiktok.com/@tiktok",
		"https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=0",
	}
	if *roomID != "" {
		targets = append(targets, "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id="+*roomID)
	}
	useHdr := headers
	if *mode == "std" {
		useHdr = headers // same header values: isolates TLS effect
	}
	out := []result{}
	for _, t := range targets {
		out = append(out, probe(client, name, t, useHdr, cookies, true))
	}
	out = append(out, peet(client, name))
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", " ")
	_ = enc.Encode(out)
}
