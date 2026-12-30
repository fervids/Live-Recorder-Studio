// Package flvstitch ports the upstream FLV connection stitcher and MP4
// dimension/codec-configuration repair to Go.
package flvstitch

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

const (
	audioTag   = 8
	videoTag   = 9
	scriptTag  = 18
	tagHdrSize = 11
	prevTagSz  = 4
	flvHdrSize = 13 // 9-byte header and the first PreviousTagSize

	resendLimitMS = 10_000
	longResendMS  = 5_000
	zeroStartMS   = 1_000
	gapMS         = 1_000
	maxPartialTag = 1 << 20
	searchBlock   = 1 << 20
	bufferSize    = 1 << 20
	noCut         = math.MaxInt
)

var (
	flvSignature  = []byte("FLV\x01")
	videoSetups   = [][]byte{{0x17, 0x00}, {0x1c, 0x00}}
	onMetaData    = []byte{0x02, 0x00, 0x0a, 'o', 'n', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a'}
	emptyFLVHead  = []byte{0, 0, 0, 0}
	emptyStreamID = []byte{0, 0, 0}
)

// StitchReport describes what the stitch found and why it may have lost media.
type StitchReport struct {
	Connections int
	ResentMS    int // media sent again by a reconnect, kept once
	MissingMS   int // media not recorded between two connections
	Restarts    int // connections whose timestamps started over
	Duration    *float64
	Problems    []string
}

// FlvStitch is the plan for joining the connections of one FLV recording.
type FlvStitch struct {
	Header      []byte
	connections []*connection
	Parts       int // FLV streams in the file, with or without frames
	Report      StitchReport
	VideoSetups int           // different video setup tags in the recording
	VideoCodecs map[byte]bool // FLV codec ids of those tags
	// TrailingBytes is an incomplete tag or unreadable tail left when capture
	// stopped mid-write; piping the stitch drops it.
	TrailingBytes int
}

type connection struct {
	start       int
	end         int
	first       map[byte]int // track -> first frame (video: keyframe)
	last        map[byte]int // track -> last frame
	earliest    map[byte]int // track -> first frame of any kind
	zeroStart   bool
	zeroTracks  map[byte]bool
	offset      int               // ms added to the connection's timestamps
	cut         map[byte]int      // track -> first timestamp dropped
	skip        map[byte]bool     // tracks earlier connections cover
	spans       map[byte][][2]int // track -> [start, end) without holes
	rewound     bool
	videoSetups map[string]struct{}
}

func newConnection(start int) *connection {
	return &connection{
		start:       start,
		first:       map[byte]int{},
		last:        map[byte]int{},
		earliest:    map[byte]int{},
		zeroTracks:  map[byte]bool{},
		cut:         map[byte]int{},
		skip:        map[byte]bool{},
		spans:       map[byte][][2]int{},
		videoSetups: map[string]struct{}{},
	}
}

func (c *connection) clone() *connection {
	out := newConnection(c.start)
	out.end = c.end
	out.zeroStart = c.zeroStart
	out.rewound = c.rewound
	out.offset = c.offset
	for k, v := range c.first {
		out.first[k] = v
	}
	for k, v := range c.last {
		out.last[k] = v
	}
	for k, v := range c.earliest {
		out.earliest[k] = v
	}
	for k, v := range c.zeroTracks {
		out.zeroTracks[k] = v
	}
	for k, v := range c.cut {
		out.cut[k] = v
	}
	for k, v := range c.skip {
		out.skip[k] = v
	}
	for k, v := range c.spans {
		out.spans[k] = append([][2]int(nil), v...)
	}
	for k := range c.videoSetups {
		out.videoSetups[k] = struct{}{}
	}
	return out
}

// PlanFLVStitch decides how to join the FLV streams that connections appended
// to src. It returns nil when src is not FLV.
func PlanFLVStitch(src string) (*FlvStitch, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	header := make([]byte, flvHdrSize)
	n, err := io.ReadFull(f, header)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	if !isFLVHeader(header[:n]) {
		return nil, nil
	}
	connections, skipped, err := index(f, st.Size())
	if err != nil {
		return nil, err
	}
	report := plan(connections)
	if skipped > 0 {
		report.Problems = append(report.Problems, fmt.Sprintf("%d bytes of unreadable data were skipped", skipped))
	}
	if report.Connections == 0 {
		report.Problems = append(report.Problems, "the recording holds no audio or video frames")
	} else {
		for _, c := range connections {
			if len(c.zeroTracks) > 0 && len(c.earliest) == 0 {
				report.Problems = append(report.Problems, "a stream connection was left out although it holds frames stamped 0")
				break
			}
		}
	}
	setups := map[string]struct{}{}
	codecs := map[byte]bool{}
	for _, c := range connections {
		for setup := range c.videoSetups {
			setups[setup] = struct{}{}
			codecs[setup[0]&0x0f] = true
		}
	}
	if len(codecs) > 1 {
		report.Problems = append(report.Problems, "its video changes codec mid-stream and the MP4 holds only the first one")
	}
	if report.Connections > 1 {
		for _, c := range connections {
			if c.rewound {
				report.Problems = append(report.Problems, "timestamps went back inside a stream connection")
				break
			}
		}
	}
	withFrames := make([]*connection, 0, report.Connections)
	for _, c := range connections {
		if len(c.first) > 0 {
			withFrames = append(withFrames, c)
		}
	}
	trailing := 0
	if n := len(connections); n > 0 {
		if end := connections[n-1].end; end > 0 && int64(end) < st.Size() {
			trailing = int(st.Size()) - end
		}
	}
	return &FlvStitch{
		Header:        header,
		connections:   withFrames,
		Parts:         len(connections),
		Report:        report,
		VideoSetups:   len(setups),
		VideoCodecs:   codecs,
		TrailingBytes: trailing,
	}, nil
}

// WriteFLVStitch writes the joined stream to out, one whole tag per Write.
func WriteFLVStitch(src string, stitch *FlvStitch, out io.Writer) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := out.Write(stitch.Header); err != nil {
		return err
	}
	return copyTags(f, out, stitch.connections)
}

func isFLVHeader(data []byte) bool {
	return len(data) >= flvHdrSize &&
		bytes.Equal(data[:4], flvSignature) &&
		be32(data[5:9]) == 9 &&
		bytes.Equal(data[9:13], emptyFLVHead)
}

func be16(b []byte) int  { return int(b[0])<<8 | int(b[1]) }
func be24(b []byte) int  { return int(b[0])<<16 | int(b[1])<<8 | int(b[2]) }
func be32(b []byte) uint { return uint(b[0])<<24 | uint(b[1])<<16 | uint(b[2])<<8 | uint(b[3]) }

func timestamp(head []byte) int {
	return be24(head[4:7]) | int(head[7])<<24
}

func index(f *os.File, fileSize int64) ([]*connection, int, error) {
	connections := []*connection{}
	var c *connection
	skipped := 0
	pos := int64(flvHdrSize)
	head := make([]byte, flvHdrSize)
	prev := make([]byte, prevTagSz)
	var (
		hasMedia     bool
		setupStart   *int
		newest       map[byte]int
		beforeResend *connection
	)
	for {
		if c == nil {
			c = newConnection(int(pos))
			connections = append(connections, c)
			hasMedia = false
			setupStart = nil
			newest = map[byte]int{}
			beforeResend = nil
		}
		n, err := f.ReadAt(head, pos)
		if n < tagHdrSize || (err != nil && !errors.Is(err, io.EOF)) {
			break
		}
		if isFLVHeader(head) {
			c.end = int(pos)
			c = nil
			pos += flvHdrSize
			continue
		}
		tagType := head[0] & 0x1f
		size := be24(head[1:4])
		end := pos + int64(tagHdrSize+size+prevTagSz)
		valid := (tagType == audioTag || tagType == videoTag || tagType == scriptTag) &&
			bytes.Equal(head[8:11], emptyStreamID) && end <= fileSize
		if valid {
			if _, err := f.ReadAt(prev, end-prevTagSz); err != nil || be32(prev) != uint(tagHdrSize+size) {
				valid = false
			}
		}
		if !valid {
			// A connection that broke mid-tag leaves a partial tag, then the
			// next connection's header inside the length that tag claimed.
			c.end = int(pos)
			c = nil
			found, err := findFLVHeader(f, pos+1, fileSize)
			if err != nil {
				return nil, skipped, err
			}
			resume := fileSize
			if found != nil {
				resume = *found
			}
			if resume >= end || resume-pos > maxPartialTag {
				skipped += int(resume - pos)
			}
			if found == nil {
				return connections, skipped, nil
			}
			pos = *found + flvHdrSize
			continue
		}
		start := make([]byte, min(size, 2))
		if _, err := f.ReadAt(start, pos+tagHdrSize); err != nil {
			return nil, skipped, err
		}
		if tagType == videoTag && len(start) == 2 &&
			(bytes.Equal(start, videoSetups[0]) || bytes.Equal(start, videoSetups[1])) {
			body := make([]byte, size)
			if _, err := f.ReadAt(body, pos+tagHdrSize); err != nil {
				return nil, skipped, err
			}
			c.videoSetups[string(body)] = struct{}{}
		}
		ts := timestamp(head)
		if !isMedia(tagType, start) {
			if setupStart == nil {
				p := int(pos)
				setupStart = &p
			}
		} else {
			keyframe := isKeyframe(tagType, start)
			if tagType == videoTag && keyframe {
				lastVideo, ok := c.last[videoTag]
				if !ok {
					lastVideo = ts
				}
				if 0 < lastVideo-ts && lastVideo-ts <= resendLimitMS {
					// The server started the stream again without closing the
					// connection: it resends the last seconds from a keyframe,
					// after any setup tags.
					if beforeResend != nil {
						c = beforeResend
						connections[len(connections)-1] = c
					}
					if setupStart != nil {
						pos = int64(*setupStart)
					}
					c.end = int(pos)
					c = nil
					continue
				}
			}
			newestTS, ok := newest[tagType]
			if !ok {
				newestTS = ts
			}
			if !(0 < newestTS-ts && newestTS-ts <= resendLimitMS) {
				setupStart, beforeResend = nil, nil
			} else if setupStart != nil && beforeResend == nil {
				beforeResend = c.clone()
			}
			maxTS := ts
			if prevTS, ok := newest[tagType]; ok && prevTS > maxTS {
				maxTS = prevTS
			}
			newest[tagType] = maxTS
			if !hasMedia && ts == 0 && !keyframe {
				c.zeroTracks[tagType] = true
			} else {
				if !hasMedia {
					hasMedia = true
					c.zeroStart = len(c.zeroTracks) > 0 && ts < zeroStartMS
					if c.zeroStart && c.zeroTracks[audioTag] {
						c.first[audioTag], c.last[audioTag] = 0, 0
						c.earliest[audioTag] = 0
						c.spans[audioTag] = [][2]int{{0, 1}}
					}
				}
				if tagType == audioTag || keyframe {
					if _, ok := c.first[tagType]; !ok {
						c.first[tagType] = ts
					}
				}
				if _, ok := c.earliest[tagType]; !ok {
					c.earliest[tagType] = ts
				}
				lastTS, ok := c.last[tagType]
				if !ok {
					lastTS = ts
				}
				ahead := ts - lastTS
				spans := c.spans[tagType]
				if len(spans) > 0 && ahead >= 0 && ahead <= gapMS {
					spans[len(spans)-1][1] = ts + 1
				} else {
					c.spans[tagType] = append(spans, [2]int{ts, ts + 1})
					if ahead < -gapMS {
						c.rewound = true
					}
				}
				c.last[tagType] = ts
			}
		}
		pos = end
		c.end = int(pos)
	}
	return connections, skipped, nil
}

func findFLVHeader(f *os.File, pos, fileSize int64) (*int64, error) {
	buf := make([]byte, searchBlock+flvHdrSize)
	for pos < fileSize {
		n, err := f.ReadAt(buf, pos)
		if n < flvHdrSize && !errors.Is(err, io.EOF) {
			return nil, err
		}
		block := buf[:n]
		from := 0
		for {
			i := bytes.Index(block[from:], flvSignature)
			if i < 0 {
				break
			}
			i += from
			if i <= len(block)-flvHdrSize && isFLVHeader(block[i:i+flvHdrSize]) {
				at := pos + int64(i)
				return &at, nil
			}
			from = i + 1
		}
		if int64(n) <= searchBlock {
			return nil, nil
		}
		pos += searchBlock
	}
	return nil, nil
}

func plan(connections []*connection) StitchReport {
	report := StitchReport{}
	for _, c := range connections {
		if len(c.first) > 0 {
			report.Connections++
		}
	}
	placeRuns(groupRuns(connections, &report), &report)
	return report
}

func groupRuns(connections []*connection, report *StitchReport) [][]*connection {
	runs := [][]*connection{}
	covered := map[byte]int{}
	for _, c := range connections {
		if len(c.first) == 0 {
			// Frames before any keyframe cannot start the stream, but nothing
			// else may hold them either.
			if len(c.last) > 0 && len(runs) > 0 {
				for track := range c.last {
					c.skip[track] = true
				}
				runs[len(runs)-1] = append(runs[len(runs)-1], c)
			}
			continue
		}
		start := minIntMap(c.first)
		reach := maxIntMap(covered)
		if len(covered) == 0 || reach-start > resendLimitMS {
			if len(covered) > 0 {
				report.Restarts++
				report.Problems = append(report.Problems, fmt.Sprintf(
					"a reconnect went %.1fs back and was joined as a timestamp restart, which may have been a long resend",
					float64(reach-start)/1000))
			}
			runs = append(runs, []*connection{})
			covered = map[byte]int{}
		} else if start < reach {
			end := maxIntMap(c.last)
			if end > reach {
				end = reach
			}
			report.ResentMS += end - start
			if reach-start > longResendMS {
				report.Problems = append(report.Problems, fmt.Sprintf(
					"a reconnect went %.1fs back, which may have been a timestamp restart",
					float64(reach-start)/1000))
			}
		} else {
			report.MissingMS += start - reach
		}
		for track, ts := range c.last {
			prev, ok := covered[track]
			if !ok {
				prev = ts - 1
			}
			if _, hasFirst := c.first[track]; !hasFirst || ts <= prev {
				c.skip[track] = true
			}
		}
		for track, ts := range c.last {
			if !c.skip[track] {
				covered[track] = ts
			}
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], c)
	}
	return runs
}

func placeRuns(runs [][]*connection, report *StitchReport) {
	offset := 0
	var previousEnd, firstWritten *int
	for _, run := range runs {
		// Each track of a connection ends where a later connection of the same run
		// that continues the track starts it.
		later := map[byte]int{}
		for i := len(run) - 1; i >= 0; i-- {
			c := run[i]
			c.cut = make(map[byte]int, len(later))
			for track, ts := range later {
				c.cut[track] = ts
			}
			for track, ts := range c.first {
				if !c.skip[track] {
					if v, ok := later[track]; !ok || ts < v {
						later[track] = ts
					}
				}
			}
		}
		for _, problem := range leftOutMedia(run) {
			if !slicesContains(report.Problems, problem) {
				report.Problems = append(report.Problems, problem)
			}
		}
		kept := []int{}
		for _, c := range run {
			for track, ts := range c.first {
				if !c.skip[track] {
					kept = append(kept, ts)
				}
			}
		}
		if len(kept) == 0 {
			continue
		}
		minKept := kept[0]
		for _, ts := range kept[1:] {
			if ts < minKept {
				minKept = ts
			}
		}
		if previousEnd != nil {
			offset = *previousEnd + 1 - minKept
		}
		for _, c := range run {
			c.offset = offset
		}
		if firstWritten == nil {
			v := offset + minKept
			firstWritten = &v
		}
		maxLast := 0
		for _, c := range run {
			for track := range c.first {
				if !c.skip[track] && c.last[track] > maxLast {
					maxLast = c.last[track]
				}
			}
		}
		v := offset + maxLast
		previousEnd = &v
	}
	if previousEnd != nil && firstWritten != nil {
		d := float64(*previousEnd-*firstWritten) / 1000
		report.Duration = &d
	}
}

func leftOutMedia(run []*connection) []string {
	written := map[byte][][2]int{}
	for _, c := range run {
		for track, first := range c.first {
			if c.skip[track] {
				continue
			}
			end := noCut
			if v, ok := c.cut[track]; ok {
				end = v
			}
			written[track] = append(written[track], spans(c, track, first, end)...)
		}
	}
	for track := range written {
		written[track] = merge(written[track])
	}
	problems := []string{}
	for _, c := range run {
		for track := range c.last {
			var start int
			var problem string
			if c.skip[track] {
				var ok bool
				start, ok = c.first[track]
				if !ok {
					start = c.earliest[track]
				}
				problem = "a reconnect was left out although it holds media the others lack"
			} else if cut, ok := c.cut[track]; ok {
				start = cut
				problem = "a connection was cut back to a reconnect that lacks its media"
			} else {
				continue
			}
			covered := true
			for _, span := range spans(c, track, start, noCut) {
				found := false
				for _, w := range written[track] {
					if w[0] <= span[0] && span[1] <= w[1] {
						found = true
						break
					}
				}
				if !found {
					covered = false
					break
				}
			}
			if !covered && !slicesContains(problems, problem) {
				problems = append(problems, problem)
			}
		}
	}
	return problems
}

// spans returns the stretches of a track that a connection holds in [start, end).
func spans(c *connection, track byte, start, end int) [][2]int {
	out := [][2]int{}
	for _, s := range c.spans[track] {
		lo, hi := max(s[0], start), min(s[1], end)
		if lo < hi {
			out = append(out, [2]int{lo, hi})
		}
	}
	return out
}

func merge(spans [][2]int) [][2]int {
	sorted := append([][2]int(nil), spans...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && (sorted[j][0] < sorted[j-1][0] || (sorted[j][0] == sorted[j-1][0] && sorted[j][1] < sorted[j-1][1])); j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	merged := [][2]int{}
	for _, s := range sorted {
		if len(merged) > 0 && s[0] <= merged[len(merged)-1][1] {
			if s[1] > merged[len(merged)-1][1] {
				merged[len(merged)-1][1] = s[1]
			}
		} else {
			merged = append(merged, s)
		}
	}
	return merged
}

func copyTags(f *os.File, out io.Writer, connections []*connection) error {
	setup := map[byte][]byte{}
	metadataWritten := false
	var newest *int
	for index, c := range connections {
		hasMedia := false
		dropped := map[byte]bool{}
		for track := range c.skip {
			dropped[track] = true
		}
		waitForKeyframe := index > 0
		pos := c.start
		for pos < c.end {
			head, body, err := readTag(f, int64(pos))
			if err != nil {
				return err
			}
			pos += tagHdrSize + len(body) + prevTagSz
			tagType := head[0] & 0x1f
			rawTS := timestamp(head)
			ts := rawTS + c.offset

			if tagType == scriptTag {
				if bytes.HasPrefix(body, onMetaData) {
					if metadataWritten {
						continue
					}
					metadataWritten = true
				} else if newest != nil && ts < *newest {
					ts = *newest
				}
			} else if !isMedia(tagType, body) {
				if isEndOfSequence(tagType, body) || dropped[tagType] {
					continue
				}
				if prev, ok := setup[tagType]; ok && bytes.Equal(prev, body) {
					continue
				}
				setup[tagType] = body
				if newest != nil && ts < *newest {
					ts = *newest
				}
			} else {
				if !hasMedia && rawTS == 0 && !c.zeroStart && !isKeyframe(tagType, body) {
					// Frames stamped 0 among a connection's setup tags are
					// outside the stream's timeline.
					continue
				}
				hasMedia = true
				cut, hasCut := c.cut[tagType]
				if dropped[tagType] || (hasCut && rawTS >= cut) {
					dropped[tagType] = true
					continue
				}
				if tagType == videoTag && waitForKeyframe {
					if !isKeyframe(tagType, body) {
						continue
					}
					waitForKeyframe = false
				}
				if newest == nil || ts > *newest {
					v := ts
					newest = &v
				}
			}
			if _, err := out.Write(encodeTag(head, ts, body)); err != nil {
				return err
			}
		}
	}
	return nil
}

func readTag(f *os.File, pos int64) ([]byte, []byte, error) {
	head := make([]byte, tagHdrSize)
	if _, err := f.ReadAt(head, pos); err != nil {
		return nil, nil, err
	}
	size := be24(head[1:4])
	if size < 0 || pos+tagHdrSize+int64(size)+prevTagSz < 0 {
		return nil, nil, errors.New("short FLV tag")
	}
	body := make([]byte, size)
	if _, err := f.ReadAt(body, pos+tagHdrSize); err != nil {
		return nil, nil, err
	}
	prev := make([]byte, prevTagSz)
	if _, err := f.ReadAt(prev, pos+tagHdrSize+int64(size)); err != nil {
		return nil, nil, err
	}
	return head, body, nil
}

func encodeTag(head []byte, ts int, body []byte) []byte {
	out := make([]byte, 0, tagHdrSize+len(body)+prevTagSz)
	out = append(out, head[:4]...)
	out = append(out, byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24))
	out = append(out, head[8:11]...)
	out = append(out, body...)
	prev := tagHdrSize + len(body)
	out = append(out, byte(prev>>24), byte(prev>>16), byte(prev>>8), byte(prev))
	return out
}

// isMedia distinguishes audio/video frames from codec setup and sequence end tags.
func isMedia(tagType byte, body []byte) bool {
	if tagType == scriptTag {
		return false
	}
	if len(body) < 2 {
		return true
	}
	if tagType == audioTag {
		return !(body[0]>>4 == 10 && body[1] == 0) // AAC sequence header
	}
	if body[0]&0x80 != 0 { // enhanced FLV: 0 SequenceStart, 2 SequenceEnd
		return body[0]&0x0f != 0 && body[0]&0x0f != 2
	}
	codec := body[0] & 0x0f
	return !(codec == 7 || codec == 12) || (body[1] != 0 && body[1] != 2)
}

func isEndOfSequence(tagType byte, body []byte) bool {
	if tagType != videoTag || len(body) < 2 {
		return false
	}
	if body[0]&0x80 != 0 {
		return body[0]&0x0f == 2
	}
	codec := body[0] & 0x0f
	return (codec == 7 || codec == 12) && body[1] == 2
}

func isKeyframe(tagType byte, body []byte) bool {
	return tagType == videoTag && len(body) > 0 && (body[0]>>4)&0x07 == 1
}

func minIntMap(m map[byte]int) int {
	first := true
	out := 0
	for _, v := range m {
		if first || v < out {
			out = v
			first = false
		}
	}
	return out
}

func maxIntMap(m map[byte]int) int {
	first := true
	out := 0
	for _, v := range m {
		if first || v > out {
			out = v
			first = false
		}
	}
	return out
}

func slicesContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
