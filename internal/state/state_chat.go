package state

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/eulerchat"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

// chatLimitPause is how long chat stays off for everyone after Euler reports a
// limit, so later recordings do not spend requests on refused connections.
const chatLimitPause = time.Hour

// syncChat keeps job's chat connection open only while video is being recorded
// and the creator has chat switched on. Each job connects at most once.
// shortcut: turning chat off and on again mid-recording does not reconnect;
// give Capture a restart if users ask for it.
func (s *State) syncChat(key string, job *recorder.Job, status string) {
	apiKey, proxied := s.SettingString("euler_api_key"), s.SettingString("proxy") != ""
	s.mu.Lock()
	acc := s.accounts[key]
	want := status == "recording" && apiKey != "" && acc != nil && acc.SaveChat
	chat, tried := s.chats[job]
	if !want || tried {
		s.mu.Unlock()
		if chat != nil && (!want || proxied) && chat.Stop() && status == "recording" {
			s.Log("info", fmt.Sprintf("@%s: chat stopped. It can start again with the next recording.", key))
		}
		return
	}
	s.chats[job] = nil
	if s.watch != nil && s.watch.key == key {
		s.closeChatWatchLocked() // the recording's connection takes over
	}
	username, paused := acc.Username, time.Now().Before(s.chatPausedUntil)
	s.mu.Unlock()

	go func() {
		<-job.Done()
		s.mu.Lock()
		chat := s.chats[job]
		delete(s.chats, job)
		s.mu.Unlock()
		if chat != nil {
			chat.Close()
		}
	}()
	if paused {
		s.Log("warn", fmt.Sprintf("@%s: chat is not saved. Euler Stream's limit was reached less than an hour ago.", username))
		return
	}
	// shortcut: the chat socket cannot use a proxy, so it stays off rather than
	// expose the user's address; add proxy dialing if users ask for both.
	if proxied {
		s.Log("warn", "Chat is not saved while a proxy is set.")
		return
	}
	anchor := filepath.Join(outputFolderFrom(s.SettingsSnapshot()), "chat")
	if err := recordings.EnsureCompanionDir(anchor); err != nil {
		s.Log("warn", "Chat is not saved: could not create its folder.")
		return
	}
	spool := recordings.CompanionPath(anchor, fmt.Sprintf("-%s-%d%s", username, time.Now().UnixNano(), recordings.ChatSpoolSuffix))
	chat = eulerchat.Start(apiKey, username, spool,
		func(messages []eulerchat.Message) {
			s.setChatViewers(key, messages)
			s.Broadcast("chat", map[string]any{"username": username, "messages": messages})
		},
		func(code int) { s.chatEnded(username, apiKey, code) })
	s.mu.Lock()
	s.chats[job] = chat
	s.mu.Unlock()
}

// chatWatch is the chat of the live creator on screen, which is shown but not
// saved. chat is nil if it is not running.
type chatWatch struct {
	key    string
	chat   *eulerchat.Capture
	expiry *time.Timer
}

// chatWatchTTL closes a watched chat once the screen stops asking for it.
const chatWatchTTL = time.Minute

func (s *State) closeChatWatchLocked() {
	if s.watch == nil {
		return
	}
	s.watch.expiry.Stop()
	if s.watch.chat != nil {
		go s.watch.chat.Close() // may wait for a dial to finish
	}
	s.watch = nil
}

// WatchChat connects the chat of the creator on screen, or keeps it connected.
// An empty name disconnects. Only one is watched, so Euler usage stays low.
func (s *State) WatchChat(name string) {
	key := strings.ToLower(name)
	apiKey, proxied := s.SettingString("euler_api_key"), s.SettingString("proxy") != ""
	s.mu.Lock()
	defer s.mu.Unlock()
	acc := s.accounts[key]
	if acc == nil || !acc.Live || !acc.SaveChat || apiKey == "" || proxied || time.Now().Before(s.chatPausedUntil) {
		s.closeChatWatchLocked()
		return
	}
	if s.watch != nil && s.watch.key == key {
		s.watch.expiry.Reset(chatWatchTTL) // one connection per visit, even if it ended
		return
	}
	s.closeChatWatchLocked()
	watch := &chatWatch{key: key}
	watch.expiry = time.AfterFunc(chatWatchTTL, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.watch == watch {
			s.closeChatWatchLocked()
		}
	})
	username := acc.Username
	watch.chat = eulerchat.Start(apiKey, username, "",
		func(messages []eulerchat.Message) {
			s.setChatViewers(key, messages)
			s.Broadcast("chat", map[string]any{"username": username, "messages": messages})
		},
		func(code int) { s.chatEnded(username, apiKey, code) })
	s.watch = watch
}

// setChatViewers keeps the account's count as fresh as the chat's, so a later
// account update does not put an older number back on screen.
func (s *State) setChatViewers(key string, messages []eulerchat.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acc := s.accounts[key]; acc != nil && acc.Live {
		for _, m := range messages {
			if m.Type == "viewers" {
				acc.Viewers = m.Count
			}
		}
	}
}

// chatEnded explains why Euler ended a chat, and stops spending on a dead key
// or a used-up plan.
func (s *State) chatEnded(username, apiKey string, code int) {
	reason := "the connection kept failing"
	switch code {
	case eulerchat.CodeStreamEnded, eulerchat.CodeNotLive, 1000:
		return // the live is over
	case eulerchat.CodeLimit:
		s.mu.Lock()
		s.chatPausedUntil = time.Now().Add(chatLimitPause)
		s.mu.Unlock()
		reason = "your Euler Stream plan's limit was reached. Chat is paused for an hour"
	case eulerchat.CodeRestricted:
		reason = "this live is restricted"
	case eulerchat.CodeBadKey:
		reason = "Euler Stream refused the connection"
		// The code also covers plan limits, so ask before dropping the key.
		if errors.Is(eulerchat.CheckKey(context.Background(), apiKey), eulerchat.ErrRejected) && s.SettingString("euler_api_key") == apiKey {
			s.ApplySettings(map[string]any{"euler_api_key": ""})
			s.Broadcast("euler_key_removed", nil)
			reason = "your Euler Stream key is no longer valid. Add a new one in Settings"
		}
	}
	s.Log("warn", fmt.Sprintf("@%s: chat stopped: %s.", username, reason))
}

// saveChat puts the chat captured so far beside a finished recording.
func (s *State) saveChat(job *recorder.Job, stats recorder.Stats) {
	s.mu.Lock()
	chat := s.chats[job]
	s.mu.Unlock()
	if chat == nil || stats.OutputFile == "" || stats.StartedAt == 0 {
		return
	}
	if err := recordings.EnsureCompanionDir(stats.OutputFile); err != nil {
		s.Log("warn", "Could not save the chat for this recording.")
		return
	}
	if _, err := chat.Save(recordings.CompanionPath(stats.OutputFile, recordings.ChatSuffix), stats.StartedAt); err != nil {
		s.Log("warn", fmt.Sprintf("Could not save the chat for this recording: %s", err.Error()))
	}
}
