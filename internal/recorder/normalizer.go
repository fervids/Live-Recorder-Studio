package recorder

// FlvTimestampNormalizer is the Go port of FlvTimestampNormalizer
// (src/gui/recorder_service.py), byte-verified against the Python original
// in Phase 0 (spikes/mygo-phase0/s3-normalizer, 110/110 differential runs).

import "bytes"

const maxTagDataSize = 8 * 1024 * 1024

type FlvTimestampNormalizer struct {
	buffer           []byte
	headerDone       bool
	firstTagSizeDone bool
	passthrough      bool
	lastTS           int64
	lastTSByType     map[byte]int64
	tsOffset         int64
	tagCount         int
	splices          int
	reconnects       int
	pendingResync    bool
	gapMs            int64
	stepMs           int64
	onSplice         func(int)
	firstAvcc        []byte
	avcConfigChanged bool
}

// Splices/Reconnects/AvcConfigChanged expose counters for callers outside
// the recorder package (preview piping lives in internal/stream).
func (n *FlvTimestampNormalizer) Splices() int { return n.splices }

func (n *FlvTimestampNormalizer) Reconnects() int { return n.reconnects }

func (n *FlvTimestampNormalizer) AvcConfigChanged() bool { return n.avcConfigChanged }

func NewFlvTimestampNormalizer() *FlvTimestampNormalizer {
	return &FlvTimestampNormalizer{
		lastTSByType: map[byte]int64{},
		gapMs:        2000,
		stepMs:       40,
	}
}

func (n *FlvTimestampNormalizer) Feed(chunk []byte) []byte {
	if len(chunk) == 0 {
		return nil
	}
	n.buffer = append(n.buffer, chunk...)
	var out []byte

	if !n.headerDone {
		if len(n.buffer) < 9 {
			return nil
		}
		if string(n.buffer[:3]) != "FLV" {
			n.passthrough = true
			n.headerDone = true
			out = append(out, n.buffer...)
			n.buffer = n.buffer[:0]
			return out
		}
		out = append(out, n.buffer[:9]...)
		n.buffer = n.buffer[9:]
		n.headerDone = true
	}

	if !n.firstTagSizeDone {
		if len(n.buffer) < 4 {
			return out
		}
		out = append(out, n.buffer[:4]...)
		n.buffer = n.buffer[4:]
		n.firstTagSizeDone = true
	}

	if n.passthrough {
		out = append(out, n.buffer...)
		n.buffer = n.buffer[:0]
		return out
	}

	for {
		n.drainTags(&out)
		idx, skip, found := n.findReconnectHeader()
		if !found {
			break
		}
		n.buffer = n.buffer[idx+skip:]
		n.reconnects++
		n.pendingResync = true
	}
	return out
}

func (n *FlvTimestampNormalizer) partialHeaderPending() bool {
	tail := n.buffer
	if len(tail) > 12 {
		tail = tail[len(tail)-12:]
	}
	i := bytes.LastIndex(tail, []byte("FLV"))
	return i >= 0 && len(tail)-i < 13
}

func (n *FlvTimestampNormalizer) findReconnectHeader() (int, int, bool) {
	start := 0
	for {
		rel := bytes.Index(n.buffer[start:], []byte("FLV"))
		if rel < 0 {
			return 0, 0, false
		}
		idx := start + rel
		start = idx + 1
		if idx+9 > len(n.buffer) {
			return 0, 0, false
		}
		if n.buffer[idx+4]&0xFA != 0 {
			continue
		}
		offset := int(n.buffer[idx+5])<<24 | int(n.buffer[idx+6])<<16 | int(n.buffer[idx+7])<<8 | int(n.buffer[idx+8])
		if offset < 9 {
			continue
		}
		if idx+offset+4 > len(n.buffer) {
			return 0, 0, false
		}
		if string(n.buffer[idx+offset:idx+offset+4]) != "\x00\x00\x00\x00" {
			continue
		}
		return idx, offset + 4, true
	}
}

func (n *FlvTimestampNormalizer) headerAtStartPendingOrValid() bool {
	if len(n.buffer) < 3 || string(n.buffer[:3]) != "FLV" {
		return false
	}
	if len(n.buffer) < 9 {
		return true
	}
	if n.buffer[4]&0xFA != 0 {
		return false
	}
	offset := int(n.buffer[5])<<24 | int(n.buffer[6])<<16 | int(n.buffer[7])<<8 | int(n.buffer[8])
	if offset < 9 {
		return false
	}
	if len(n.buffer) < offset+4 {
		return true
	}
	return string(n.buffer[offset:offset+4]) == "\x00\x00\x00\x00"
}

func (n *FlvTimestampNormalizer) noteAvcConfig(tag []byte) {
	if len(tag) >= 20 && tag[0] == 9 && tag[11] == 0x17 && tag[12] == 0x00 {
		avcc := append([]byte(nil), tag[16:len(tag)-4]...)
		if n.firstAvcc == nil {
			n.firstAvcc = avcc
		} else if !bytes.Equal(avcc, n.firstAvcc) {
			n.avcConfigChanged = true
		}
	}
}

func isPlausibleBoundary(data []byte) bool {
	if len(data) >= 3 && string(data[:3]) == "FLV" {
		return true
	}
	if len(data) >= 11 && (data[0] == 8 || data[0] == 9 || data[0] == 18) {
		size := int(data[1])<<16 | int(data[2])<<8 | int(data[3])
		return size <= maxTagDataSize
	}
	return false
}

func (n *FlvTimestampNormalizer) drainTags(out *[]byte) {
	for len(n.buffer) >= 11 {
		if n.headerAtStartPendingOrValid() {
			break
		}
		dataSize := int(n.buffer[1])<<16 | int(n.buffer[2])<<8 | int(n.buffer[3])
		if (n.buffer[0] == 8 || n.buffer[0] == 9 || n.buffer[0] == 18) && dataSize <= maxTagDataSize {
			// plausible tag header: process below
		} else {
			candidate := -1
			searchFrom := 1
			end := len(n.buffer) - 10
			for searchFrom < end {
				best := -1
				for _, tt := range []byte{8, 9, 18} {
					rel := bytes.IndexByte(n.buffer[searchFrom:end], tt)
					if rel >= 0 {
						hit := searchFrom + rel
						if best < 0 || hit < best {
							best = hit
						}
					}
				}
				if best < 0 {
					break
				}
				size := int(n.buffer[best+1])<<16 | int(n.buffer[best+2])<<8 | int(n.buffer[best+3])
				if size <= maxTagDataSize {
					candidate = best
					break
				}
				searchFrom = best + 1
			}
			foundIdx, _, found := n.findReconnectHeader()
			if found && (candidate < 0 || foundIdx < candidate) {
				break
			}
			if candidate > 0 {
				n.buffer = n.buffer[candidate:]
			} else {
				if len(n.buffer) > 10 {
					n.buffer = n.buffer[len(n.buffer)-10:]
				} else {
					break
				}
			}
			continue
		}
		total := 11 + dataSize + 4
		if len(n.buffer) < total {
			break
		}
		if bytes.Index(n.buffer[1:total], []byte("FLV")) >= 0 {
			foundIdx, _, found := n.findReconnectHeader()
			if found && foundIdx > 0 && foundIdx < total {
				remainder := n.buffer[total:]
				if len(remainder) > 0 && !isPlausibleBoundary(remainder) {
					break
				}
			}
		}
		tag := append([]byte(nil), n.buffer[:total]...)
		n.buffer = n.buffer[total:]

		n.noteAvcConfig(tag)

		ts := int64(tag[4])<<16 | int64(tag[5])<<8 | int64(tag[6]) | int64(tag[7])<<24
		prevTypeTS, hasPrev := n.lastTSByType[tag[0]]
		adjusted := ts + n.tsOffset
		if n.pendingResync {
			n.tsOffset = n.lastTS + n.stepMs - ts
			adjusted = n.lastTS + n.stepMs
			n.pendingResync = false
			n.splices++
			if n.onSplice != nil {
				n.onSplice(n.splices)
			}
		} else if hasPrev && (adjusted < prevTypeTS || adjusted-prevTypeTS > n.gapMs) {
			anchor := n.lastTS
			if prevTypeTS > anchor {
				anchor = prevTypeTS
			}
			n.tsOffset = anchor + n.stepMs - ts
			adjusted = anchor + n.stepMs
			n.splices++
			if n.onSplice != nil {
				n.onSplice(n.splices)
			}
		}
		if adjusted < 0 {
			adjusted = 0
		}
		if hasPrev && adjusted <= prevTypeTS {
			n.tsOffset += prevTypeTS + n.stepMs - adjusted
			adjusted = prevTypeTS + n.stepMs
		}
		n.lastTSByType[tag[0]] = adjusted
		if adjusted > n.lastTS {
			n.lastTS = adjusted
		}
		tag[4] = byte((adjusted >> 16) & 0xFF)
		tag[5] = byte((adjusted >> 8) & 0xFF)
		tag[6] = byte(adjusted & 0xFF)
		tag[7] = byte((adjusted >> 24) & 0xFF)
		*out = append(*out, tag...)
		n.tagCount++
	}
}

func (n *FlvTimestampNormalizer) Finish() []byte {
	if n.passthrough {
		out := append([]byte(nil), n.buffer...)
		n.buffer = n.buffer[:0]
		return out
	}
	var out []byte
	if !n.headerDone {
		if len(n.buffer) >= 9 && string(n.buffer[:3]) == "FLV" {
			out = append(out, n.buffer[:9]...)
			n.buffer = n.buffer[9:]
			n.headerDone = true
		} else if len(n.buffer) > 0 && (len(n.buffer) >= 3 && string(n.buffer[:3]) != "FLV" || len(n.buffer) < 3 && string(n.buffer) != "FLV"[:len(n.buffer)]) {
			out = append(out, n.buffer...)
			n.buffer = n.buffer[:0]
			return out
		} else {
			n.buffer = n.buffer[:0]
			return out
		}
	}
	if !n.firstTagSizeDone {
		if len(n.buffer) >= 4 {
			out = append(out, n.buffer[:4]...)
			n.buffer = n.buffer[4:]
			n.firstTagSizeDone = true
		} else {
			n.buffer = n.buffer[:0]
			return out
		}
	}
	for len(n.buffer) > 0 {
		before := len(n.buffer)
		n.drainTags(&out)
		if len(n.buffer) == before {
			idx, skip, found := n.findReconnectHeader()
			if !found {
				break
			}
			n.buffer = n.buffer[idx+skip:]
			n.reconnects++
			n.pendingResync = true
			continue
		}
		if len(n.buffer) == 0 {
			break
		}
		if n.headerAtStartPendingOrValid() {
			idx, skip, found := n.findReconnectHeader()
			if !found {
				break
			}
			n.buffer = n.buffer[idx+skip:]
			n.reconnects++
			n.pendingResync = true
		}
	}
	n.buffer = n.buffer[:0]
	return out
}
