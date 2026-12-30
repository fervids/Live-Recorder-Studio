package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Bounded heavy-operation registry (mirror _heavy_submit/_heavy_snapshot:
// 3 slots, 30 s slot wait, inflight de-dup by key, pollable history capped).

type heavyJob struct {
	Status   string
	Kind     string
	Token    string
	Created  float64
	Finished *float64
	Ready    *bool
	OK       *bool
	Error    *string
	Job      map[string]any
	Path     string
	Name     string
}

func (j *heavyJob) snapshot() map[string]any {
	out := map[string]any{
		"status":  j.Status,
		"kind":    j.Kind,
		"token":   j.Token,
		"created": j.Created,
	}
	if j.Finished != nil {
		out["finished"] = *j.Finished
	}
	if j.Ready != nil {
		out["ready"] = *j.Ready
	}
	if j.OK != nil {
		out["ok"] = *j.OK
	}
	if j.Error != nil {
		out["error"] = *j.Error
	}
	if j.Job != nil {
		out["job"] = j.Job
	}
	if j.Path != "" {
		out["path"] = j.Path
	}
	if j.Name != "" {
		out["name"] = j.Name
	}
	return out
}

func newHeavyToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return strings.ReplaceAll(time.Now().String(), " ", "")
	}
	return hex.EncodeToString(b)
}

// submitHeavy queues work; returns (snapshot, token, created).
func (s *Server) submitHeavy(key string, work func() map[string]any) (map[string]any, string, bool) {
	token := newHeavyToken()
	s.heavyMu.Lock()
	if existing, ok := s.heavyInflight[key]; ok {
		if job, has := s.heavy[tokenKey(existing)]; has {
			snap := job.snapshot()
			s.heavyMu.Unlock()
			return snap, existing, false
		}
	}
	if len(s.heavy) >= 200 {
		// Prune oldest finished first (mirror Python _heavy_submit): retain
		// the newest 150 finished jobs so a just-finished job the UI is
		// polling is never the one evicted. Unfinished jobs are never
		// pruned (they may be the in-flight dedup targets).
		finished := []*heavyJob{}
		for _, job := range s.heavy {
			if job.Finished != nil {
				finished = append(finished, job)
			}
		}
		sort.Slice(finished, func(i, j int) bool {
			if *finished[i].Finished != *finished[j].Finished {
				return *finished[i].Finished < *finished[j].Finished
			}
			return finished[i].Created < finished[j].Created
		})
		for _, job := range finished[:max(0, len(finished)-150)] {
			delete(s.heavy, job.Token)
		}
	}
	job := &heavyJob{
		Status:  "queued",
		Kind:    key,
		Token:   token,
		Created: float64(time.Now().UnixMilli()) / 1000,
	}
	s.heavy[token] = job
	s.heavyInflight[key] = token
	snap := job.snapshot()
	s.heavyMu.Unlock()

	go func() {
		select {
		case s.heavySem <- struct{}{}:
		case <-time.After(30 * time.Second):
			s.heavyMu.Lock()
			if cur, ok := s.heavy[token]; ok {
				cur.Status = "error"
				msg := "All job slots are busy"
				cur.Error = &msg
				now := float64(time.Now().UnixMilli()) / 1000
				cur.Finished = &now
			}
			delete(s.heavyInflight, key)
			s.heavyMu.Unlock()
			return
		}
		defer func() { <-s.heavySem }()

		func() {
			defer func() {
				if r := recover(); r != nil {
					// Scrub before heavyMu: scrubText snapshots settings.
					msg := truncateStr(strings.Join(strings.Fields(s.scrubText(fmt.Sprint(r))), " "), 200)
					s.heavyMu.Lock()
					if cur, ok := s.heavy[token]; ok {
						cur.Status = "error"
						cur.Error = &msg
					}
					s.heavyMu.Unlock()
				}
			}()
			result := work()
			s.heavyMu.Lock()
			if cur, ok := s.heavy[token]; ok {
				applyHeavyResult(cur, result)
			}
			s.heavyMu.Unlock()
		}()
		s.heavyMu.Lock()
		if cur, ok := s.heavy[token]; ok {
			now := float64(time.Now().UnixMilli()) / 1000
			cur.Finished = &now
		}
		delete(s.heavyInflight, key)
		s.heavyMu.Unlock()
	}()
	return snap, token, true
}

// publishHeavy records a running job's interim result for pollers.
func (s *Server) publishHeavy(key string, result map[string]any) {
	s.heavyMu.Lock()
	defer s.heavyMu.Unlock()
	if job, ok := s.heavy[s.heavyInflight[key]]; ok {
		applyHeavyResult(job, result)
	}
}

func tokenKey(t string) string { return t }

func applyHeavyResult(job *heavyJob, result map[string]any) {
	if result == nil {
		job.Status = "done"
		return
	}
	ok, hasOK := result["ok"].(bool)
	if hasOK {
		job.OK = &ok
	}
	if v, ok := result["status"].(string); ok && v != "" {
		job.Status = v
	} else {
		job.Status = "done"
	}
	// Workers report ok:false with status:"done" when ffmpeg failed; never
	// let a finished job with ok:false masquerade as a success.
	if hasOK && !ok && job.Status == "done" {
		job.Status = "error"
	}
	if v, ok := result["ready"].(bool); ok {
		job.Ready = &v
	}
	if v, present := result["error"]; present && v != nil {
		if s, ok := v.(string); ok {
			job.Error = &s
		}
	}
	if job.Status == "error" && job.Error == nil {
		msg := "Operation failed — check Activity"
		job.Error = &msg
	}
	if v, ok := result["job"].(map[string]any); ok {
		job.Job = v
	}
	if v, ok := result["path"].(string); ok {
		job.Path = v
	}
	if v, ok := result["name"].(string); ok {
		job.Name = v
	}
}

func truncateStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (s *Server) heavySnapshot(token string) (map[string]any, bool) {
	s.heavyMu.Lock()
	defer s.heavyMu.Unlock()
	job, ok := s.heavy[token]
	if !ok {
		return nil, false
	}
	return job.snapshot(), true
}
