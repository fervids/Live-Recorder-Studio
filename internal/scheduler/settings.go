package scheduler

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// Settings coercion helpers mirroring Python _number/_integer and the
// truthiness Python applies to JSON settings values. The Host's
// SettingsSnapshot() map is the same map[string]any the rest of the Go
// port uses (numbers arrive as float64, plus int forms in tests).

func (s *Scheduler) settings() map[string]any {
	if s == nil || s.Host == nil {
		return nil
	}
	return s.Host.SettingsSnapshot()
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case int32:
		return x != 0
	case uint64:
		return x != 0
	case uint:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array, reflect.String:
		return rv.Len() != 0
	case reflect.Ptr, reflect.Interface:
		return !rv.IsNil()
	}
	return true
}

func toFloatValue(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case uint32:
		return float64(x), true
	case bool: // Python float(True) == 1.0
		if x {
			return 1, true
		}
		return 0, true
	case string:
		str := strings.TrimSpace(x)
		if str == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// settingFloat mirrors _number(value, default): missing/nil/blank or
// unparseable values yield the default.
func settingFloat(m map[string]any, key string, def float64) float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if str, isStr := v.(string); isStr && strings.TrimSpace(str) == "" {
		return def
	}
	f, ok := toFloatValue(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	return f
}

// settingInt mirrors _integer(value, default) (truncation via float).
func settingInt(m map[string]any, key string, def int64) int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if str, isStr := v.(string); isStr && strings.TrimSpace(str) == "" {
		return def
	}
	f, ok := toFloatValue(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	return int64(f)
}

func settingBool(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	return truthy(v)
}

// concurrencyFromSettings mirrors
// max(1, min(8, int(settings.get("check_concurrency") or 3)))
// with the Python except-branch default of 3 on garbage.
func concurrencyFromSettings(m map[string]any) int {
	raw, present := m["check_concurrency"]
	if !present || !truthy(raw) {
		return 3
	}
	f, ok := toFloatValue(raw)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 3
	}
	n := int(f)
	if n < 1 {
		return 1
	}
	if n > 8 {
		return 8
	}
	return n
}

// pollIntervalSeconds mirrors _poll_interval via the Host. The Host's
// PollInterval is authoritative when positive; a zero value falls back
// to the Python settings computation (max(65, poll_interval or 90),
// 65 on garbage).
func (s *Scheduler) pollIntervalSeconds() float64 {
	if s != nil && s.Host != nil {
		if v := s.Host.PollInterval(); v > 0 {
			return float64(v)
		}
	}
	m := s.settings()
	raw, present := m["poll_interval"]
	if !present || !truthy(raw) {
		return 90
	}
	f, ok := toFloatValue(raw)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 65
	}
	if n := int(f); n > 65 {
		return float64(n)
	}
	return 65
}

// schedulerTickSeconds mirrors the watcher tick:
// max(1, min(10, interval, int(scheduler_tick_s or 10))).
func (s *Scheduler) schedulerTickSeconds() float64 {
	interval := int(s.pollIntervalSeconds())
	tickSetting := settingInt(s.settings(), "scheduler_tick_s", 10)
	tick := interval
	if 10 < tick {
		tick = 10
	}
	if tickSetting < int64(tick) {
		tick = int(tickSetting)
	}
	if tick < 1 {
		tick = 1
	}
	return float64(tick)
}

// autoRecordEnabled mirrors settings.get("auto_record"). The Host
// method is the primary source; the settings map is consulted as a
// fallback so a host that only surfaces the raw setting still works
// (in the real adapter both read the same setting).
func (s *Scheduler) autoRecordEnabled() bool {
	if s != nil && s.Host != nil && s.Host.AutoRecordEnabled() {
		return true
	}
	return settingBool(s.settings(), "auto_record", false)
}

func (s *Scheduler) pacerAdaptive() float64 {
	if s == nil || s.Host == nil {
		return 1.0
	}
	v, ok := safePacerAdaptive(s.Host)
	if !ok || v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 1.0
	}
	if v < 0.5 {
		return 0.5
	}
	if v > 2.0 {
		return 2.0
	}
	return v
}

func safePacerAdaptive(h Host) (v float64, ok bool) {
	defer func() {
		if recover() != nil {
			v, ok = 0, false
		}
	}()
	return h.PacerAdaptive(), true
}

func (s *Scheduler) pacerNextGap() float64 {
	if s == nil || s.Host == nil {
		return 0
	}
	v, ok := safePacerNextGap(s.Host)
	if !ok || math.IsNaN(v) {
		return 0
	}
	return v
}

func safePacerNextGap(h Host) (v float64, ok bool) {
	defer func() {
		if recover() != nil {
			v, ok = 0, false
		}
	}()
	return h.PacerNextGap("check-cycle"), true
}
