package state

import (
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/discordrpc"
)

// Discord Rich Presence wiring (mirror _discord/_push_discord_activity/
// _discord_activity/note_preview/refresh_discord_presence).

type previewActivity struct {
	username string
	since    float64
	seen     float64
}

func (s *State) discord() *discordrpc.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discordClient == nil {
		s.discordClient = discordrpc.NewClient(func(level, msg string) {
			s.Log(level, msg)
		})
	}
	return s.discordClient
}

// RefreshDiscordPresence mirrors refresh_discord_presence.
func (s *State) RefreshDiscordPresence() {
	defer func() { _ = recover() }()
	enabled := s.SettingBool("discord_presence", false)
	s.mu.Lock()
	hasClient := s.discordClient != nil
	s.mu.Unlock()
	if !enabled && !hasClient {
		return
	}
	client := s.discord()
	client.Configure(enabled, s.effectiveDiscordClientID())
	s.pushDiscordActivity()
}

func (s *State) shutdownDiscord() {
	defer func() { _ = recover() }()
	s.mu.Lock()
	client := s.discordClient
	s.discordClient = nil
	s.mu.Unlock()
	if client != nil {
		client.Shutdown()
	}
}

// PushDiscordActivity mirrors _push_discord_activity (scheduler.Host).
func (s *State) PushDiscordActivity() { s.pushDiscordActivity() }

// (delegates to pushDiscordActivity below)

func (s *State) pushDiscordActivity() {
	defer func() { _ = recover() }()
	if !s.SettingBool("discord_presence", false) {
		s.mu.Lock()
		hasClient := s.discordClient != nil
		s.mu.Unlock()
		if !hasClient {
			return
		}
	}
	client := s.discord()
	client.Update(s.discordActivity())
}

// discordActivity mirrors _discord_activity (nil-equivalent zero Activity
// when presence is off, which the client sends as a clear).
func (s *State) discordActivity() discordrpc.Activity {
	if !s.SettingBool("discord_presence", false) {
		return discordrpc.Activity{}
	}
	s.mu.Lock()
	recordings := []discordrpc.ActivityJob{}
	converting := []discordrpc.ActivityJob{}
	for key, job := range s.jobs {
		if !job.IsRunning() {
			continue
		}
		username := key
		if acc, ok := s.accounts[key]; ok {
			username = acc.Username
		}
		st := job.Stats()
		item := discordrpc.ActivityJob{Username: username, StartedAt: st.StartedAt, Status: st.Status}
		if st.Status == "converting" {
			converting = append(converting, item)
		} else {
			recordings = append(recordings, item)
		}
	}
	liveCount := 0
	for _, acc := range s.accounts {
		if acc.Live {
			liveCount++
		}
	}
	var watching *discordrpc.Watching
	now := epochNow()
	if s.previewActivity != nil && s.previewActivity.username != "" && now-s.previewActivity.seen <= 90 {
		since := s.previewActivity.since
		if since == 0 {
			since = now
		}
		watching = &discordrpc.Watching{Username: s.previewActivity.username, Since: since}
	}
	maxConcurrent := int(toIntLoose(s.Settings["max_concurrent"], 9))
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	s.mu.Unlock()
	return discordrpc.BuildActivity(discordrpc.BuildActivityOptions{
		Recordings:    recordings,
		Converting:    converting,
		Watching:      watching,
		LiveCount:     liveCount,
		MaxConcurrent: maxConcurrent,
		Now:           now,
	})
}

// NotePreview mirrors note_preview (Discord following + activity push).
func (s *State) NotePreview(username string) {
	name := strings.TrimSpace(username)
	if name == "" {
		return
	}
	now := epochNow()
	s.mu.Lock()
	if s.previewActivity != nil && s.previewActivity.username == name {
		s.previewActivity.seen = now
	} else {
		s.previewActivity = &previewActivity{username: name, since: now, seen: now}
	}
	s.mu.Unlock()
	s.pushDiscordActivity()
}

// DiscordPublic mirrors discord_public.
func (s *State) DiscordPublic() map[string]any {
	enabled := s.SettingBool("discord_presence", false)
	s.mu.Lock()
	client := s.discordClient
	s.mu.Unlock()
	if client == nil {
		stateName := "off"
		if enabled {
			stateName = "no-id"
		}
		return map[string]any{
			"enabled":       enabled,
			"state":         stateName,
			"has_client_id": s.effectiveDiscordClientID() != "",
			"connected":     false,
		}
	}
	st := client.Status()
	return map[string]any{
		"enabled":       st.Enabled,
		"state":         st.State,
		"has_client_id": st.HasClientID,
		"connected":     st.Connected,
	}
}

var _ = time.Now
