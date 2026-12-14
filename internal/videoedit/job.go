package videoedit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Job mirrors TrimJob (video_editor.py:58) including the exact public()
// keys the UI polls via GET /api/video/job (server.py:1408). Nilable fields
// marshal to JSON null like Python's None. Fields are guarded by the
// manager; pollers should read through Public() (a locked snapshot) rather
// than the raw fields.
type Job struct {
	mu         sync.Mutex
	ID         string   `json:"id"`
	Source     string   `json:"source"`
	OutputPath string   `json:"output_path"`
	OutputName string   `json:"output_name"`
	Start      float64  `json:"start"`
	End        float64  `json:"end"`
	Mode       string   `json:"mode"`
	Status     string   `json:"status"` // queued | running | done | error
	Progress   float64  `json:"progress"`
	Message    string   `json:"message"`
	Duration   *float64 `json:"duration"`
	Error      *string  `json:"error"`
	CreatedAt  float64  `json:"created_at"`
	FinishedAt *float64 `json:"finished_at"`
}

// TrimJob is the Python name for Job.
type TrimJob = Job

// Public returns a JSON-safe snapshot containing every job field, like
// TrimJob.public() (video_editor.py:80).
func (j *Job) Public() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]any{
		"id":          j.ID,
		"source":      j.Source,
		"output_path": j.OutputPath,
		"output_name": j.OutputName,
		"start":       j.Start,
		"end":         j.End,
		"mode":        j.Mode,
		"status":      j.Status,
		"progress":    j.Progress,
		"message":     j.Message,
		"duration":    nil,
		"error":       nil,
		"created_at":  j.CreatedAt,
		"finished_at": nil,
	}
	if j.Duration != nil {
		out["duration"] = *j.Duration
	}
	if j.Error != nil {
		out["error"] = *j.Error
	}
	if j.FinishedAt != nil {
		out["finished_at"] = *j.FinishedAt
	}
	return out
}

func (j *Job) setProgress(v float64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !isFinite(v) {
		return
	}
	v = clamp100(v)
	if v <= j.Progress {
		return
	}
	j.Progress = v
}

func clamp100(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func (j *Job) setFields(updates func(j *Job)) {
	j.mu.Lock()
	updates(j)
	j.mu.Unlock()
}

// shortMessage mirrors _short_message (video_editor.py:588): one line,
// at most 300 chars plus an ellipsis.
func shortMessage(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	runes := []rune(text)
	if len(runes) > 300 {
		return string(runes[:300]) + "..."
	}
	if text == "" {
		return "Trim failed"
	}
	return text
}

func newJobID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Practically unreachable; fall back to a time-derived id.
		n := uint64(time.Now().UnixNano())
		return hex.EncodeToString([]byte{
			byte(n >> 56), byte(n >> 48), byte(n >> 40), byte(n >> 32),
			byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n),
			byte(n >> 56), byte(n >> 48), byte(n >> 40), byte(n >> 32),
			byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n),
		})
	}
	return hex.EncodeToString(b[:]) // uuid4().hex shape: 32 hex chars
}

// claimKey mirrors _claim_key (video_editor.py:144): resolved absolute
// path, case-folded on Windows so single-flight keys compare equal across
// spellings on case-insensitive filesystems.
func claimKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs
}

// trimFunc is the manager's worker seam (tests stub it; production uses
// trimToPath, i.e. Python's trim_clip).
type trimFunc func(ctx context.Context, ffmpegPath, src, dst string, startSec, endSec float64, mode string, progress func(float64)) (trimOutcome, error)

func defaultTrimFunc(ctx context.Context, ffmpegPath, src, dst string, startSec, endSec float64, mode string, progress func(float64)) (trimOutcome, error) {
	return trimToPath(ctx, ffmpegPath, src, dst, startSec, endSec, mode, progress)
}

// Manager mirrors TrimJobManager (video_editor.py:594): bounded workers
// (extra jobs stay queued), single-flight per output path, monotonic
// progress, retention of the last MaxJobs jobs, and an onComplete hook
// invoked exactly once per finished job. Get/List return the live jobs
// like Python; poll state through Job.Public.
type Manager struct {
	mu      sync.Mutex
	jobs    map[string]*Job
	order   []string // job ids, oldest first
	claimed map[string]struct{}
	sem     chan struct{}
	trimFn  trimFunc
}

// TrimJobManager is the Python name for Manager.
type TrimJobManager = Manager

// NewManager returns an empty job registry.
func NewManager() *Manager {
	return &Manager{
		jobs:    map[string]*Job{},
		claimed: map[string]struct{}{},
		sem:     make(chan struct{}, MaxTrimWorkers),
		trimFn:  defaultTrimFunc,
	}
}

// NewTrimJobManager is the Python-style constructor name.
func NewTrimJobManager() *Manager { return NewManager() }

// Start validates synchronously (TrimError → callers map to HTTP 400, like
// Python), queues the job, and returns its live snapshot. onComplete, when
// non-nil, runs exactly once outside all locks when the job reaches a
// terminal state; its panics are swallowed (video_editor.py:694-695).
func (m *Manager) Start(source, outputPath, outputName string, startSec, endSec float64, mode, ffmpegPath string, onComplete func(*Job)) (*Job, error) {
	normalized, err := validateTrimArgsFull(source, outputPath, startSec, endSec, mode)
	if err != nil {
		return nil, err
	}
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	job := &Job{
		ID:         newJobID(),
		Source:     source,
		OutputPath: outputPath,
		OutputName: outputName,
		Start:      startSec,
		End:        endSec,
		Mode:       normalized,
		Status:     "queued",
		Message:    "Queued",
		CreatedAt:  float64(time.Now().UnixNano()) / 1e9,
	}
	claim := claimKey(outputPath)
	m.mu.Lock()
	if _, dup := m.claimed[claim]; dup {
		m.mu.Unlock()
		return nil, trimErr("That output file is already being trimmed")
	}
	m.claimed[claim] = struct{}{}
	m.jobs[job.ID] = job
	m.order = append(m.order, job.ID)
	// Evict finished jobs first; never orphan a queued/running job
	// (video_editor.py:660-670).
	for len(m.order) > MaxJobs {
		evicted := false
		for i, id := range m.order {
			existing := m.jobs[id]
			if existing == nil || isTerminal(existingStatus(existing)) {
				m.order = append(m.order[:i], m.order[i+1:]...)
				delete(m.jobs, id)
				evicted = true
				break
			}
		}
		if !evicted {
			break
		}
	}
	m.mu.Unlock()

	go m.run(job, source, outputPath, startSec, endSec, normalized, ffmpegPath, onComplete)
	return job, nil
}

func isTerminal(status string) bool { return status == "done" || status == "error" }

func existingStatus(j *Job) string {
	if j == nil {
		return ""
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.Status
}

func (m *Manager) run(job *Job, src, dst string, startSec, endSec float64, mode, ffmpegPath string, onComplete func(*Job)) {
	m.sem <- struct{}{}
	defer func() {
		<-m.sem
		m.mu.Lock()
		delete(m.claimed, claimKey(dst))
		m.mu.Unlock()
	}()
	job.setFields(func(j *Job) {
		j.Status = "running"
		j.Message = "Trimming clip"
	})
	outcome, err := m.trimFn(context.Background(), ffmpegPath, src, dst, startSec, endSec, mode,
		func(v float64) { job.setProgress(v) })
	if err != nil {
		msg := "Unexpected trim error"
		var te *TrimError
		if errors.As(err, &te) {
			msg = shortMessage(te)
		}
		m.finish(job, onComplete, func(j *Job) {
			j.Status = "error"
			j.Message = "Trim failed"
			j.Error = &msg
		})
		return
	}
	m.finish(job, onComplete, func(j *Job) {
		j.Status = "done"
		j.Progress = 100
		j.Message = "Clip ready"
		d := outcome.duration
		j.Duration = &d
		j.Error = nil
	})
}

func (m *Manager) finish(job *Job, onComplete func(*Job), apply func(j *Job)) {
	now := float64(time.Now().UnixNano()) / 1e9
	job.setFields(func(j *Job) {
		apply(j)
		j.FinishedAt = &now
	})
	if onComplete == nil {
		return
	}
	defer func() { _ = recover() }()
	onComplete(job)
}

// Get returns the live job by id, or nil when unknown/evicted.
func (m *Manager) Get(id string) *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}

// List returns retained jobs, most recently started first.
func (m *Manager) List() []*Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Job, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if job := m.jobs[m.order[i]]; job != nil {
			out = append(out, job)
		}
	}
	return out
}
