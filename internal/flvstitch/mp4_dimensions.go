package flvstitch

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// A live stream can change resolution mid-stream, which gives its MP4 one sample
// entry per codec configuration. FFmpeg labels every entry with a single size, and
// Apple's decoder stops at an H.264 entry whose label disagrees with its SPS, and
// crops or pads the picture of an H.265 one. FFmpeg before 8.0 writes a single
// sample entry and drops the configurations that follow the first, so the frames
// after a change decode as garbage in every player. The frames themselves are
// copied whole; the FLV still holds the configurations, so the entries are added
// from it. Browsers and several other players read only a track's first sample
// entry, but follow an SPS and PPS that arrive inside the frames, so when a
// recording changes configuration each keyframe is also given its parameter sets.

// FLVHEVC is TikTok's H.265 FLV codec id; FFmpeg reads it since 8.0.
const FLVHEVC = 12

const (
	flvAVC            = 7
	hevcSPSNAL        = 33
	boxHeader         = 8
	entrySizeOffset   = 24
	entryChildrenOff  = 78
	tkhdV0Size        = 84
	tkhdV1Size        = 96
	maxDimension      = 0xffff
	maxFixedPoint     = 0xffffffff
	flvPrefix         = 5 // bytes of an FLV video tag's body before the H.264/H.265 payload
	flvVideoConfigsTS = 11
)

var (
	configBoxes = map[string]string{
		"avc1": "avcC", "avc3": "avcC", "hvc1": "hvcC", "hev1": "hvcC",
	}
	containers   = [][]byte{[]byte("moov"), []byte("trak"), []byte("mdia"), []byte("minf"), []byte("stbl")}
	highProfiles = map[byte]bool{
		44: true, 83: true, 86: true, 100: true, 110: true, 118: true, 122: true,
		128: true, 134: true, 135: true, 138: true, 139: true, 244: true,
	}
)

type boxInfo struct {
	kind    string
	content int // offset of the box's content in data
	end     int // offset after the box
}

type mp4Write struct {
	offset int
	data   []byte
}

// FixMP4Dimensions rewrites the size of every video sample entry that disagrees
// with its SPS, and scales the track's display size with its last entry. It
// returns the number of entries changed.
func FixMP4Dimensions(path string) (int, error) {
	moovOffset, moov, err := readMoov(path)
	if err != nil || moov == nil {
		return 0, err
	}
	writes := []mp4Write{}
	entriesFixed := 0
	for _, track := range tracks(moov) {
		var lastChange *[2][2]int
		for _, entry := range sampleEntries(moov, track[0], track[1]) {
			lastChange = nil
			if entry.end-entry.content < entryChildrenOff {
				continue
			}
			configType, ok := configBoxes[entry.kind]
			if !ok {
				continue
			}
			field := entry.content + entrySizeOffset
			old := [2]int{be16(moov[field : field+2]), be16(moov[field+2 : field+4])}
			newSize, ok := entrySize(moov, entry.content, entry.end, configType)
			if !ok || newSize == old {
				continue
			}
			b := make([]byte, 4)
			binary.BigEndian.PutUint16(b[0:2], uint16(newSize[0]))
			binary.BigEndian.PutUint16(b[2:4], uint16(newSize[1]))
			writes = append(writes, mp4Write{field, b})
			entriesFixed++
			lastChange = &[2][2]int{old, newSize}
		}
		if lastChange != nil {
			if w := scaledDisplaySize(moov, track[0], track[1], lastChange[0], lastChange[1]); w != nil {
				writes = append(writes, *w)
			}
		}
	}
	if len(writes) == 0 {
		return 0, nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	for _, w := range writes {
		if _, err := f.WriteAt(w.data, int64(moovOffset)+int64(w.offset)); err != nil {
			return entriesFixed, err
		}
	}
	return entriesFixed, nil
}

// FlvVideoConfigs tracks which H.264 or H.265 configuration each video frame of
// an FLV stream uses.
type FlvVideoConfigs struct {
	Records [][]byte // distinct avcC or hvcC records, by first appearance
	Codecs  []byte   // FLV codec id of each record
	Sizes   []int    // payload size of each frame
	Changes [][2]int // (frame number, record number) where a record starts
}

// Add takes a tag's header and its body; only a setup tag needs the whole body.
func (c *FlvVideoConfigs) Add(head, body []byte) {
	if len(head) < tagHdrSize || head[0]&0x1f != videoTag || len(body) < flvPrefix {
		return
	}
	codec := body[0] & 0x0f
	if body[0]&0x80 != 0 || (codec != flvAVC && codec != FLVHEVC) {
		return
	}
	if body[1] == 0 {
		record := append([]byte(nil), body[flvPrefix:]...)
		number := -1
		for i, r := range c.Records {
			if bytes.Equal(r, record) {
				number = i
				break
			}
		}
		if number < 0 {
			c.Records = append(c.Records, record)
			c.Codecs = append(c.Codecs, codec)
			number = len(c.Records) - 1
		}
		if len(c.Changes) > 0 && c.Changes[len(c.Changes)-1][0] == len(c.Sizes) {
			c.Changes = c.Changes[:len(c.Changes)-1]
		}
		if len(c.Changes) == 0 || c.Changes[len(c.Changes)-1][1] != number {
			c.Changes = append(c.Changes, [2]int{len(c.Sizes), number})
		}
	} else if body[1] == 1 {
		size := be24(head[1:4]) - flvPrefix
		if size > 0 {
			c.Sizes = append(c.Sizes, size)
		}
	}
}

// WithParameterSets returns a keyframe's tag with its parameter sets before its
// NAL units. Any other tag is returned unchanged.
func (c *FlvVideoConfigs) WithParameterSets(tag []byte) []byte {
	if len(c.Changes) == 0 || len(tag) < tagHdrSize+2 || tag[0]&0x1f != videoTag {
		return tag
	}
	number := c.Changes[len(c.Changes)-1][1]
	codec := c.Codecs[number]
	if tag[tagHdrSize] != 0x10|codec || tag[tagHdrSize+1] != 1 {
		return tag
	}
	payloadStart := tagHdrSize + flvPrefix
	if len(tag) < payloadStart+4 {
		return tag
	}
	sets := parameterSets(c.Records[number], codec)
	if len(sets) == 0 {
		return tag
	}
	body := make([]byte, 0, len(tag)-payloadStart-4+len(sets)+flvPrefix)
	body = append(body, tag[tagHdrSize:payloadStart]...)
	body = append(body, sets...)
	body = append(body, tag[payloadStart:len(tag)-4]...)
	return withBody(tag, body)
}

// OfSamples returns the record number of each sample, given the samples' sizes,
// or nil when the MP4's samples cannot be matched to the FLV's frames.
func (c *FlvVideoConfigs) OfSamples(sizes []int) []int {
	count := len(sizes)
	skipped := -1
	for start := 0; start <= len(c.Sizes)-count; start++ {
		match := true
		for i := 0; i < count; i++ {
			if c.Sizes[start+i] != sizes[i] {
				match = false
				break
			}
		}
		if match {
			skipped = start
			break
		}
	}
	if skipped < 0 {
		return nil
	}
	records := []int{}
	changes := append(append([][2]int(nil), c.Changes...), [2]int{len(c.Sizes), -1})
	for i := 0; i+1 < len(changes); i++ {
		start := max(changes[i][0], skipped)
		end := min(changes[i+1][0], skipped+count)
		for j := start; j < end; j++ {
			records = append(records, changes[i][1])
		}
	}
	if len(records) != count {
		return nil
	}
	return records
}

// WithBody returns an FLV tag with another body.
func withBody(tag, body []byte) []byte {
	out := make([]byte, 0, tagHdrSize+len(body)+prevTagSz)
	out = append(out, tag[:1]...)
	out = append(out, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
	out = append(out, tag[4:tagHdrSize]...)
	out = append(out, body...)
	prev := tagHdrSize + len(body)
	out = append(out, byte(prev>>24), byte(prev>>16), byte(prev>>8), byte(prev))
	return out
}

// EnhancedHEVCTag rewrites an H.265 tag of codec id 12 as the enhanced FLV that
// FFmpeg reads since 6.1 (8.0 also understands the plain codec id). Any other
// tag is returned unchanged.
func EnhancedHEVCTag(tag []byte) []byte {
	if len(tag) < tagHdrSize+flvPrefix+4 || tag[0]&0x1f != videoTag {
		return tag
	}
	if tag[tagHdrSize]&0x8f != FLVHEVC {
		return tag
	}
	body := tag[tagHdrSize : len(tag)-prevTagSz]
	packetType := body[1]
	payloadStart := flvPrefix
	if packetType == 1 {
		payloadStart = 2
	}
	newBody := make([]byte, 0, 5+len(body)-payloadStart)
	newBody = append(newBody, 0x80|body[0]&0x70|packetType, 'h', 'v', 'c', '1')
	newBody = append(newBody, body[payloadStart:]...)
	return withBody(tag, newBody)
}

// AddSampleEntries adds the sample entries an MP4 lacks for the configurations
// of its FLV. It returns false when frames of the MP4 are left without their
// configuration.
func AddSampleEntries(path string, configs *FlvVideoConfigs) (bool, error) {
	if len(configs.Changes) < 2 {
		return true, nil
	}
	moovOffset, moov, err := readMoov(path)
	if err != nil {
		return false, err
	}
	if moov == nil {
		return false, nil
	}
	edits, ok := entryEdits(moov, configs)
	if !ok {
		return false, nil
	}
	if len(edits) == 0 {
		return true, nil
	}
	closed, err := endsWithAClosedBox(path)
	if err != nil || !closed {
		return false, err
	}
	content := boxes(moov, 0, len(moov))[0].content
	newMoov := makeBox([]byte("moov"), rebuilt(moov, content, len(moov), edits))
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	// The new moov goes after the last box and the old one is then retyped as
	// free space, so the file is whole at every step.
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(newMoov); err != nil {
		_ = f.Truncate(end)
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(end)
		return false, err
	}
	if _, err := f.WriteAt([]byte("free"), int64(moovOffset)+4); err != nil {
		return false, err
	}
	return true, nil
}

func sameConfig(record, other []byte, codec byte) bool {
	if bytes.Equal(record, other) {
		return true
	}
	sets := parameterSets(record, codec)
	return len(sets) > 0 && bytes.Equal(sets, parameterSets(other, codec))
}

// parameterSets returns the parameter sets of an avcC or hvcC record as NAL
// units behind their length. Empty when the record cannot be read.
func parameterSets(record []byte, codec byte) []byte {
	defer func() { _ = recover() }()
	lengthSize := 0
	pos := 0
	type group struct {
		skip int
		wide bool
		mask int
	}
	var groups []group
	if codec == FLVHEVC {
		if len(record) <= 22 {
			return nil
		}
		lengthSize = int(record[21]&3) + 1
		pos = 23
		// A NAL type, then a 16-bit count.
		groups = make([]group, int(record[22]))
		for i := range groups {
			groups[i] = group{skip: 1, wide: true, mask: 0xffff}
		}
	} else {
		if len(record) <= 5 {
			return nil
		}
		lengthSize = int(record[4]&3) + 1
		pos = 5
		// The SPS count, then the PPS count.
		groups = []group{{skip: 0, wide: false, mask: 0x1f}, {skip: 0, wide: false, mask: 0xff}}
	}
	var units []byte
	for _, g := range groups {
		if pos+g.skip >= len(record) {
			return nil
		}
		var count int
		if g.wide {
			if pos+g.skip+2 > len(record) {
				return nil
			}
			count = be16(record[pos+g.skip:pos+g.skip+2]) & g.mask
			pos += g.skip + 2
		} else {
			count = int(record[pos+g.skip]) & g.mask
			pos += g.skip + 1
		}
		for i := 0; i < count; i++ {
			if pos+2 > len(record) {
				return nil
			}
			size := be16(record[pos : pos+2])
			if pos+2+size > len(record) {
				return nil
			}
			unit := record[pos+2 : pos+2+size]
			units = append(units, make([]byte, lengthSize)...)
			for shift := lengthSize - 1; shift >= 0; shift-- {
				units[len(units)-lengthSize+shift] = byte(size >> (8 * (lengthSize - 1 - shift)))
			}
			units = append(units, unit...)
			pos += 2 + size
		}
	}
	return units
}

func entryEdits(moov []byte, configs *FlvVideoConfigs) (map[int][]byte, bool) {
	tracksWithEntries := [][2]int{}
	var entries []boxInfo
	for _, track := range tracks(moov) {
		e := sampleEntries(moov, track[0], track[1])
		if len(e) > 0 {
			if _, ok := configBoxes[e[0].kind]; ok {
				tracksWithEntries = append(tracksWithEntries, track)
				entries = e
			}
		}
	}
	if len(tracksWithEntries) != 1 {
		return nil, false
	}
	if len(entries) > 1 {
		return map[int][]byte{}, true
	}
	stsd, stsc, offsetsBox, sizes, chunks, ok := sampleTables(moov, tracksWithEntries[0])
	if !ok {
		return nil, false
	}
	records := configs.OfSamples(sizes)
	if records == nil {
		return nil, false
	}
	used := []int{}
	for _, number := range records {
		if !containsInt(used, number) {
			used = append(used, number)
		}
	}
	if len(used) < 2 {
		return map[int][]byte{}, true
	}
	kind, entry, entryEnd := entries[0].kind, entries[0].content, entries[0].end
	children := entry + entryChildrenOff
	configType := configBoxes[kind]
	var config *boxInfo
	for _, b := range boxes(moov, children, entryEnd) {
		if b.kind == configType {
			bb := b
			config = &bb
			break
		}
	}
	if config == nil || !hasPlainHeader(moov, config.content, config.end) ||
		len(uniqueBytes(configs.Codecs, used)) > 1 ||
		!sameConfig(moov[config.content:config.end], configs.Records[used[0]], configs.Codecs[used[0]]) {
		return nil, false
	}
	newEntries := make([][]byte, 0, len(used))
	for _, number := range used {
		prefix := append([]byte(nil), moov[entry:children]...)
		entryBytes := makeBox([]byte(kind), prefix, rebuilt(moov, children, entryEnd,
			map[int][]byte{config.content - boxHeader: makeBox([]byte(configType), configs.Records[number])}))
		newEntries = append(newEntries, entryBytes)
	}
	// A chunk has one sample entry, so it is split where the record changes.
	newChunks := [][3]int{} // (file offset, samples, entry number)
	sample := 0
	for _, chunk := range chunks {
		offset, remaining := chunk[0], chunk[1]
		for remaining > 0 {
			run := 1
			for run < remaining && records[sample+run] == records[sample] {
				run++
			}
			entryNumber := indexOfInt(used, records[sample]) + 1
			newChunks = append(newChunks, [3]int{offset, run, entryNumber})
			for i := sample; i < sample+run; i++ {
				offset += sizes[i]
			}
			sample += run
			remaining -= run
		}
	}
	wide := bytes.Equal(moov[offsetsBox-4:offsetsBox], []byte("co64"))
	if !wide {
		for _, c := range newChunks {
			if c[0] > 0xffffffff {
				return nil, false
			}
		}
	}
	type stscRow struct {
		first, samples, entry int
	}
	runs := []stscRow{}
	for i, c := range newChunks {
		if len(runs) == 0 || runs[len(runs)-1].samples != c[1] || runs[len(runs)-1].entry != c[2] {
			runs = append(runs, stscRow{i + 1, c[1], c[2]})
		}
	}
	stsdBytes := make([]byte, 8)
	binary.BigEndian.PutUint32(stsdBytes[0:4], 0)
	binary.BigEndian.PutUint32(stsdBytes[4:8], uint32(len(newEntries)))
	stsdBody := [][]byte{stsdBytes}
	stsdBody = append(stsdBody, newEntries...)
	stscHead := make([]byte, 8)
	binary.BigEndian.PutUint32(stscHead[4:8], uint32(len(runs)))
	stscBody := [][]byte{stscHead}
	for _, r := range runs {
		b := make([]byte, 12)
		binary.BigEndian.PutUint32(b[0:4], uint32(r.first))
		binary.BigEndian.PutUint32(b[4:8], uint32(r.samples))
		binary.BigEndian.PutUint32(b[8:12], uint32(r.entry))
		stscBody = append(stscBody, b)
	}
	offsetType := []byte("stco")
	offsetWidth := 4
	if wide {
		offsetType, offsetWidth = []byte("co64"), 8
	}
	offsetBody := make([]byte, 8+len(newChunks)*offsetWidth)
	binary.BigEndian.PutUint32(offsetBody[4:8], uint32(len(newChunks)))
	for i, c := range newChunks {
		if wide {
			binary.BigEndian.PutUint64(offsetBody[8+i*8:], uint64(c[0]))
		} else {
			binary.BigEndian.PutUint32(offsetBody[8+i*4:], uint32(c[0]))
		}
	}
	return map[int][]byte{
		stsd - boxHeader:       makeBox([]byte("stsd"), stsdBody...),
		stsc - boxHeader:       makeBox([]byte("stsc"), stscBody...),
		offsetsBox - boxHeader: makeBox(offsetType, offsetBody),
	}, true
}

func sampleTables(moov []byte, track [2]int) (int, int, int, []int, [][2]int, bool) {
	var stbl *[2]int
	for _, b := range boxes(moov, track[0], track[1]) {
		if b.kind == "mdia" {
			for _, b := range boxes(moov, b.content, b.end) {
				if b.kind == "minf" {
					for _, b := range boxes(moov, b.content, b.end) {
						if b.kind == "stbl" {
							s := [2]int{b.content, b.end}
							stbl = &s
						}
					}
				}
			}
		}
	}
	if stbl == nil {
		return 0, 0, 0, nil, nil, false
	}
	found := map[string]int{}
	for _, b := range boxes(moov, stbl[0], stbl[1]) {
		if b.end-b.content >= boxHeader && hasPlainHeader(moov, b.content, b.end) {
			found[b.kind] = b.content
		}
	}
	offsetsBox := found["stco"]
	if offsetsBox == 0 {
		offsetsBox = found["co64"]
	}
	if _, ok := found["stsd"]; !ok {
		return 0, 0, 0, nil, nil, false
	}
	if _, ok := found["stsc"]; !ok {
		return 0, 0, 0, nil, nil, false
	}
	if _, ok := found["stsz"]; !ok || offsetsBox == 0 {
		return 0, 0, 0, nil, nil, false
	}
	defer func() { _ = recover() }()
	stsz := found["stsz"]
	uniform := binary.BigEndian.Uint32(moov[stsz+4 : stsz+8])
	count := int(binary.BigEndian.Uint32(moov[stsz+8 : stsz+12]))
	if uniform != 0 || count < 0 || stsz+12+4*count > len(moov) {
		return 0, 0, 0, nil, nil, false
	}
	sizes := make([]int, count)
	for i := 0; i < count; i++ {
		sizes[i] = int(binary.BigEndian.Uint32(moov[stsz+12+i*4 : stsz+16+i*4]))
	}
	wide := bytes.Equal(moov[offsetsBox-4:offsetsBox], []byte("co64"))
	chunkCount := int(binary.BigEndian.Uint32(moov[offsetsBox+4 : offsetsBox+8]))
	width := 4
	if wide {
		width = 8
	}
	if chunkCount < 0 || offsetsBox+8+width*chunkCount > len(moov) {
		return 0, 0, 0, nil, nil, false
	}
	offsets := make([]int, chunkCount)
	for i := 0; i < chunkCount; i++ {
		if wide {
			offsets[i] = int(binary.BigEndian.Uint64(moov[offsetsBox+8+i*8 : offsetsBox+16+i*8]))
		} else {
			offsets[i] = int(binary.BigEndian.Uint32(moov[offsetsBox+8+i*4 : offsetsBox+12+i*4]))
		}
	}
	stsc := found["stsc"]
	rows := int(binary.BigEndian.Uint32(moov[stsc+4 : stsc+8]))
	if rows < 0 || stsc+8+12*rows > len(moov) {
		return 0, 0, 0, nil, nil, false
	}
	table := make([][3]int, rows)
	for i := 0; i < rows; i++ {
		table[i] = [3]int{
			int(binary.BigEndian.Uint32(moov[stsc+8+i*12 : stsc+12+i*12])),
			int(binary.BigEndian.Uint32(moov[stsc+12+i*12 : stsc+16+i*12])),
			int(binary.BigEndian.Uint32(moov[stsc+16+i*12 : stsc+20+i*12])),
		}
	}
	chunks := [][2]int{}
	for row, r := range table {
		first, samples := r[0], r[1]
		last := chunkCount
		if row+1 < rows {
			last = table[row+1][0] - 1
		}
		if first <= 0 || first > last || last > chunkCount || samples <= 0 {
			return 0, 0, 0, nil, nil, false
		}
		for chunk := first - 1; chunk < last; chunk++ {
			chunks = append(chunks, [2]int{offsets[chunk], samples})
		}
	}
	total := 0
	for _, c := range chunks {
		total += c[1]
	}
	if len(chunks) != chunkCount || total != count {
		return 0, 0, 0, nil, nil, false
	}
	return found["stsd"], stsc, offsetsBox, sizes, chunks, true
}

func makeBox(kind []byte, parts ...[]byte) []byte {
	size := boxHeader
	for _, p := range parts {
		size += len(p)
	}
	out := make([]byte, 0, size)
	out = append(out, byte(size>>24), byte(size>>16), byte(size>>8), byte(size))
	out = append(out, kind...)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// rebuilt returns the bytes between start and end, the boxes at an offset in
// edits replaced.
func rebuilt(data []byte, start, end int, edits map[int][]byte) []byte {
	out := []byte{}
	pos := start
	for _, b := range boxes(data, start, end) {
		if repl, ok := edits[pos]; ok {
			out = append(out, repl...)
		} else if isContainer(b.kind) && editInside(edits, b.content, b.end) {
			out = append(out, makeBox([]byte(b.kind), rebuilt(data, b.content, b.end, edits))...)
		} else {
			out = append(out, data[pos:b.end]...)
		}
		pos = b.end
	}
	out = append(out, data[pos:end]...)
	return out
}

func isContainer(kind string) bool {
	for _, c := range containers {
		if string(c) == kind {
			return true
		}
	}
	return false
}

func editInside(edits map[int][]byte, start, end int) bool {
	for at := range edits {
		if start <= at && at < end {
			return true
		}
	}
	return false
}

func hasPlainHeader(data []byte, content, end int) bool {
	if content < boxHeader || content-4 < 0 {
		return false
	}
	return binary.BigEndian.Uint32(data[content-boxHeader:content-4]) == uint32(end-content+boxHeader)
}

func endsWithAClosedBox(path string) (bool, error) {
	st, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	size := st.Size()
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	header := make([]byte, 16)
	offset := int64(0)
	for offset < size {
		n, err := f.ReadAt(header, offset)
		if n < boxHeader || (err != nil && !errors.Is(err, io.EOF)) {
			return false, nil
		}
		boxSize := int64(binary.BigEndian.Uint32(header[:4]))
		if boxSize == 1 && n == 16 {
			boxSize = int64(binary.BigEndian.Uint64(header[8:]))
		}
		if boxSize < boxHeader || boxSize > size-offset {
			return false, nil
		}
		offset += boxSize
	}
	return offset == size, nil
}

func scaledDisplaySize(moov []byte, start, end int, old, newSize [2]int) *mp4Write {
	tkhd := children(moov, start, end, [][]byte{[]byte("tkhd")})
	if len(tkhd) == 0 || old[0] == 0 || old[1] == 0 {
		return nil
	}
	content, tkhdEnd := tkhd[0][0], tkhd[0][1]
	length := tkhdEnd - content
	if length != tkhdV0Size && length != tkhdV1Size {
		return nil
	}
	wantVersion := byte(0)
	if length == tkhdV1Size {
		wantVersion = 1
	}
	if moov[content] != wantVersion || tkhdEnd < content+8 {
		return nil
	}
	width := binary.BigEndian.Uint32(moov[tkhdEnd-8 : tkhdEnd-4])
	height := binary.BigEndian.Uint32(moov[tkhdEnd-4 : tkhdEnd])
	scaledW := uint64(width) * uint64(newSize[0]) / uint64(old[0])
	scaledH := uint64(height) * uint64(newSize[1]) / uint64(old[1])
	if scaledW > maxFixedPoint || scaledH > maxFixedPoint {
		return nil
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[0:4], uint32(scaledW))
	binary.BigEndian.PutUint32(b[4:8], uint32(scaledH))
	return &mp4Write{tkhdEnd - 8, b}
}

func readMoov(path string) (int, []byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return -1, nil, err
	}
	size := st.Size()
	f, err := os.Open(path)
	if err != nil {
		return -1, nil, err
	}
	defer f.Close()
	header := make([]byte, 16)
	offset := int64(0)
	for offset+boxHeader <= size {
		n, err := f.ReadAt(header, offset)
		if n < boxHeader || (err != nil && !errors.Is(err, io.EOF)) {
			return -1, nil, nil
		}
		boxSize := int64(binary.BigEndian.Uint32(header[:4]))
		kind := string(header[4:8])
		if boxSize == 1 {
			if n < 16 {
				return -1, nil, nil
			}
			boxSize = int64(binary.BigEndian.Uint64(header[8:]))
		} else if boxSize == 0 {
			boxSize = size - offset
		}
		if boxSize < boxHeader || boxSize > size-offset {
			return -1, nil, nil
		}
		if kind == "moov" {
			moov := make([]byte, boxSize)
			if _, err := f.ReadAt(moov, offset); err != nil {
				return -1, nil, err
			}
			return int(offset), moov, nil
		}
		offset += boxSize
	}
	return -1, nil, nil
}

// boxes yields (type, content start, end) for each box between start and end.
func boxes(data []byte, start, end int) []boxInfo {
	out := []boxInfo{}
	for start+boxHeader <= end {
		size := be32(data[start : start+4])
		kind := string(data[start+4 : start+8])
		header := uint(boxHeader)
		if size == 1 {
			if start+16 > end {
				return out
			}
			size = uint(binary.BigEndian.Uint64(data[start+8 : start+16]))
			header = 16
		} else if size == 0 {
			size = uint(end - start)
		}
		if size < header || uint64(start)+uint64(size) > uint64(end) {
			return out
		}
		out = append(out, boxInfo{kind, start + int(header), start + int(size)})
		start += int(size)
	}
	return out
}

func children(data []byte, start, end int, path [][]byte) [][2]int {
	out := [][2]int{}
	for _, b := range boxes(data, start, end) {
		if b.kind == string(path[0]) {
			if len(path) == 1 {
				out = append(out, [2]int{b.content, b.end})
			} else {
				out = append(out, children(data, b.content, b.end, path[1:])...)
			}
		}
	}
	return out
}

func tracks(moov []byte) [][2]int {
	out := [][2]int{}
	for _, b := range boxes(moov, 0, len(moov)) {
		out = append(out, children(moov, b.content, b.end, [][]byte{[]byte("trak")})...)
	}
	return out
}

func sampleEntries(moov []byte, start, end int) []boxInfo {
	path := [][]byte{[]byte("mdia"), []byte("minf"), []byte("stbl"), []byte("stsd")}
	out := []boxInfo{}
	for _, stsd := range children(moov, start, end, path) {
		// stsd: version and flags, entry count, then the entries.
		out = append(out, boxes(moov, stsd[0]+8, stsd[1])...)
	}
	return out
}

func entrySize(moov []byte, start, end int, configType string) ([2]int, bool) {
	for _, b := range children(moov, start+entryChildrenOff, end, [][]byte{[]byte(configType)}) {
		record := moov[b[0]:b[1]]
		var width, height int
		var err error
		if configType == "hvcC" {
			var sps []byte
			sps, err = hevcSPS(record)
			if err == nil {
				width, height, err = hevcSPSPictureSize(sps)
			}
		} else {
			var sps []byte
			sps, err = avcSPS(record)
			if err == nil {
				width, height, err = spsPictureSize(sps)
			}
		}
		if err != nil {
			return [2]int{}, false
		}
		if width > 0 && width <= maxDimension && height > 0 && height <= maxDimension {
			return [2]int{width, height}, true
		}
		return [2]int{}, false
	}
	return [2]int{}, false
}

func avcSPS(record []byte) ([]byte, error) {
	// avcC: version, profile, compatibility, level, NAL length size, SPS count.
	if len(record) <= 5 || record[5]&0x1f == 0 {
		return nil, errors.New("no AVC SPS")
	}
	return sizedUnit(record, 6)
}

func hevcSPS(record []byte) ([]byte, error) {
	// hvcC: 22 bytes, the array count, then arrays of one NAL type each.
	if len(record) <= 22 {
		return nil, errors.New("short hvcC")
	}
	pos := 23
	for i := 0; i < int(record[22]); i++ {
		if pos+3 > len(record) {
			return nil, errors.New("short hvcC array")
		}
		kind := record[pos] & 0x3f
		count := be16(record[pos+1 : pos+3])
		pos += 3
		for j := 0; j < count; j++ {
			unit, err := sizedUnit(record, pos)
			if err != nil {
				return nil, err
			}
			if kind == hevcSPSNAL {
				return unit, nil
			}
			pos += 2 + len(unit)
		}
	}
	return nil, errors.New("no HEVC SPS")
}

func sizedUnit(record []byte, pos int) ([]byte, error) {
	if pos+2 > len(record) {
		return nil, errors.New("short NAL length")
	}
	size := be16(record[pos : pos+2])
	if pos+2+size > len(record) {
		return nil, errors.New("short NAL unit")
	}
	return record[pos+2 : pos+2+size], nil
}

type bitReader struct {
	data []byte
	bit  int
	err  error
}

func (r *bitReader) bits(count int) int {
	value := 0
	for i := 0; i < count; i++ {
		if r.err != nil {
			return 0
		}
		if r.bit>>3 >= len(r.data) {
			r.err = errors.New("short bitstream")
			return 0
		}
		byteVal := r.data[r.bit>>3]
		value = value<<1 | int((byteVal>>(7-(r.bit&7)))&1)
		r.bit++
	}
	return value
}

func (r *bitReader) ue() int {
	zeros := 0
	for r.bits(1) == 0 {
		if r.err != nil || zeros > 64 {
			r.err = errors.New("invalid exp-golomb")
			return 0
		}
		zeros++
	}
	return (1 << zeros) - 1 + r.bits(zeros)
}

func (r *bitReader) se() int {
	value := r.ue()
	if value&1 != 0 {
		return (value + 1) / 2
	}
	return -(value / 2)
}

func unescape(nal []byte) []byte {
	out := make([]byte, 0, len(nal))
	zeros := 0
	for _, b := range nal {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// SPSPictureSize returns the cropped (width, height) of an H.264 SPS NAL unit,
// header byte included.
func spsPictureSize(sps []byte) (int, int, error) {
	if len(sps) < 1 {
		return 0, 0, errors.New("short SPS")
	}
	reader := &bitReader{data: unescape(sps[1:])}
	profile := reader.bits(8)
	reader.bits(16) // constraint flags and level
	reader.ue()     // seq_parameter_set_id
	chromaFormat := 1
	separatePlanes := 0
	if highProfiles[byte(profile)] {
		chromaFormat = reader.ue()
		if chromaFormat == 3 {
			separatePlanes = reader.bits(1)
		}
		reader.ue()              // bit_depth_luma_minus8
		reader.ue()              // bit_depth_chroma_minus8
		reader.bits(1)           // qpprime_y_zero_transform_bypass_flag
		if reader.bits(1) != 0 { // seq_scaling_matrix_present_flag
			count := 8
			if chromaFormat == 3 {
				count = 12
			}
			for i := 0; i < count; i++ {
				if reader.bits(1) != 0 {
					size := 16
					if i >= 6 {
						size = 64
					}
					skipScalingList(reader, size)
				}
			}
		}
	}
	reader.ue() // log2_max_frame_num_minus4
	pocType := reader.ue()
	if pocType == 0 {
		reader.ue() // log2_max_pic_order_cnt_lsb_minus4
	} else if pocType == 1 {
		reader.bits(1) // delta_pic_order_always_zero_flag
		reader.se()    // offset_for_non_ref_pic
		reader.se()    // offset_for_top_to_bottom_field
		for i := 0; i < reader.ue(); i++ {
			reader.se() // offset_for_ref_frame
		}
	}
	reader.ue()    // max_num_ref_frames
	reader.bits(1) // gaps_in_frame_num_value_allowed_flag
	widthInMBs := reader.ue() + 1
	heightInMapUnits := reader.ue() + 1
	frameMBsOnly := reader.bits(1)
	if frameMBsOnly == 0 {
		reader.bits(1) // mb_adaptive_frame_field_flag
	}
	reader.bits(1) // direct_8x8_inference_flag
	width := widthInMBs * 16
	height := (2 - frameMBsOnly) * heightInMapUnits * 16
	if reader.bits(1) != 0 { // frame_cropping_flag
		left, right, top, bottom := reader.ue(), reader.ue(), reader.ue(), reader.ue()
		cropX, cropY := 0, 0
		if separatePlanes != 0 || chromaFormat == 0 {
			cropX, cropY = 1, 2-frameMBsOnly
		} else {
			if chromaFormat == 1 || chromaFormat == 2 {
				cropX = 2
			} else {
				cropX = 1
			}
			if chromaFormat == 1 {
				cropY = 2
			} else {
				cropY = 1
			}
			cropY *= 2 - frameMBsOnly
		}
		width -= cropX * (left + right)
		height -= cropY * (top + bottom)
	}
	return width, height, reader.err
}

// hevcSPSPictureSize returns the cropped (width, height) of an H.265 SPS NAL
// unit, header bytes included.
func hevcSPSPictureSize(sps []byte) (int, int, error) {
	if len(sps) < 2 {
		return 0, 0, errors.New("short HEVC SPS")
	}
	reader := &bitReader{data: unescape(sps[2:])}
	reader.bits(4) // sps_video_parameter_set_id
	subLayers := reader.bits(3)
	reader.bits(1)  // sps_temporal_id_nesting_flag
	reader.bits(96) // general profile, tier and level
	if subLayers > 0 {
		type layer struct {
			profile, level int
		}
		present := make([]layer, subLayers)
		for i := range present {
			present[i] = layer{reader.bits(1), reader.bits(1)}
		}
		reader.bits(2 * (8 - subLayers)) // reserved_zero_2bits
		for _, l := range present {
			reader.bits(88*l.profile + 8*l.level)
		}
	}
	reader.ue() // sps_seq_parameter_set_id
	chromaFormat := reader.ue()
	if chromaFormat == 3 {
		reader.bits(1) // separate_colour_plane_flag
	}
	width, height := reader.ue(), reader.ue()
	if reader.bits(1) != 0 { // conformance_window_flag
		left, right, top, bottom := reader.ue(), reader.ue(), reader.ue(), reader.ue()
		cropX, cropY := 1, 1
		if chromaFormat == 1 || chromaFormat == 2 {
			cropX = 2
		}
		if chromaFormat == 1 {
			cropY = 2
		}
		width -= cropX * (left + right)
		height -= cropY * (top + bottom)
	}
	return width, height, reader.err
}

func skipScalingList(reader *bitReader, size int) {
	last, nextScale := 8, 8
	for i := 0; i < size; i++ {
		if nextScale != 0 {
			nextScale = (last + reader.se() + 256) % 256
		}
		if nextScale != 0 {
			last = nextScale
		}
	}
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func indexOfInt(list []int, v int) int {
	for i, x := range list {
		if x == v {
			return i
		}
	}
	return -1
}

func uniqueBytes(values []byte, used []int) []byte {
	out := []byte{}
	for _, i := range used {
		if i < 0 || i >= len(values) {
			continue
		}
		seen := false
		for _, v := range out {
			if v == values[i] {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, values[i])
		}
	}
	return out
}
