package telemetry

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Ordered JSON encoding matching Python's json.dumps defaults
// (separators ", " and ": ", ensure_ascii=False) so payloads and the
// queue file are byte-compatible with the Python client. Events are
// encoded as ordered key/value pairs; loaded events are kept as raw
// bytes and re-emitted verbatim.

type kvPair struct {
	k string
	v any
}

func encodeState(installID string, queue []json.RawMessage) []byte {
	var b strings.Builder
	b.WriteString(`{"install_id": `)
	writeJSONString(&b, installID)
	b.WriteString(`, "queue": [`)
	for i, ev := range queue {
		if i > 0 {
			b.WriteString(", ")
		}
		b.Write(ev)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func encodePayload(events []json.RawMessage) []byte {
	var b strings.Builder
	b.WriteString(`{"events": [`)
	for i, ev := range events {
		if i > 0 {
			b.WriteString(", ")
		}
		b.Write(ev)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func encodeObject(pairs []kvPair) []byte {
	var b strings.Builder
	b.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			b.WriteString(", ")
		}
		writeJSONString(&b, p.k)
		b.WriteString(": ")
		writeJSONValue(&b, p.v)
	}
	b.WriteByte('}')
	return []byte(b.String())
}

func writeJSONValue(b *strings.Builder, v any) {
	switch t := v.(type) {
	case string:
		writeJSONString(b, t)
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		b.WriteString(formatPythonFloat(t))
	case []string:
		b.WriteByte('[')
		for i, s := range t {
			if i > 0 {
				b.WriteString(", ")
			}
			writeJSONString(b, s)
		}
		b.WriteByte(']')
	case []kvPair:
		b.Write(encodeObject(t))
	case []json.RawMessage:
		b.WriteByte('[')
		for i, ev := range t {
			if i > 0 {
				b.WriteString(", ")
			}
			b.Write(ev)
		}
		b.WriteByte(']')
	case json.RawMessage:
		b.Write(t)
	case nil:
		b.WriteString("null")
	default:
		data, err := json.Marshal(t)
		if err != nil {
			b.WriteString("null")
			return
		}
		b.Write(data)
	}
}

// writeJSONString mirrors Python json.dumps(..., ensure_ascii=False):
// quotes, backslashes and control characters are escaped; everything else
// (including non-ASCII) is emitted raw as UTF-8.
func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\\' || c < 0x20 {
			b.WriteString(s[start:i])
			switch c {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			default:
				b.WriteString(`\u00`)
				const hexDigits = "0123456789abcdef"
				b.WriteByte(hexDigits[c>>4])
				b.WriteByte(hexDigits[c&0xf])
			}
			start = i + 1
		}
	}
	b.WriteString(s[start:])
	b.WriteByte('"')
}

// formatPythonFloat renders a finite float the way Python's json does for
// the bounded magnitudes this client sends (all values are pre-rounded to
// 3 decimals and clamped well below 1e16, where Python switches to
// exponent notation): integral floats keep a trailing ".0".
func formatPythonFloat(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "null"
	}
	if v == 0 && math.Signbit(v) {
		return "-0.0"
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}
