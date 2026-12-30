package flvstitch

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const (
	sps640x1280 = "2764001fac131a482802869a83038320000003002000000641e2c4b240"
	sps720x1280 = "2764001fac131a482d02869a83038320000003002000000641e2c4b240"
	sps360x654  = "2764001eac131a485c14f96a6a0c0e0c800000030080000019078b12c9"
	sps544x988  = "2764001fac131a482207dfb9a8303832000003000200000300641e2c4b24"
)

var pps = mustHex("28ee3cb0")

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func mp4Box(kind string, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	size := boxHeader + len(body)
	out := make([]byte, 0, size)
	out = append(out, byte(size>>24), byte(size>>16), byte(size>>8), byte(size))
	out = append(out, []byte(kind)...)
	return append(out, body...)
}

func u16(v uint16) []byte { return []byte{byte(v >> 8), byte(v)} }
func u32(v uint32) []byte { return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)} }

func avcRecord(spsHex string) []byte {
	sps := mustHex(spsHex)
	out := []byte{1, sps[1], sps[2], sps[3], 0xff, 0xe0 | 1}
	out = append(out, u16(uint16(len(sps)))...)
	out = append(out, sps...)
	out = append(out, 1)
	out = append(out, u16(uint16(len(pps)))...)
	return append(out, pps...)
}

func avcEntry(spsHex string, width, height uint16, kind string) []byte {
	visual := make([]byte, 6)
	visual = append(visual, u16(1)...)
	visual = append(visual, make([]byte, 16)...)
	visual = append(visual, u16(width)...)
	visual = append(visual, u16(height)...)
	visual = append(visual, u32(0x480000)...)
	visual = append(visual, u32(0x480000)...)
	visual = append(visual, make([]byte, 4)...)
	visual = append(visual, u16(1)...)
	visual = append(visual, make([]byte, 32)...)
	visual = append(visual, 0x00, 0x18, 0xff, 0xff)
	return mp4Box(kind, visual, mp4Box("avcC", avcRecord(spsHex)))
}

func hvccRecord(units ...[2][]byte) []byte {
	out := []byte{1}
	out = append(out, make([]byte, 20)...)
	out = append(out, 3, byte(len(units)))
	for _, u := range units {
		out = append(out, 0x80|u[0][0])
		out = append(out, u16(1)...)
		out = append(out, u16(uint16(len(u[1])))...)
		out = append(out, u[1]...)
	}
	return out
}

func hvcEntry(record []byte, width, height uint16) []byte {
	visual := make([]byte, 24)
	visual = append(visual, u16(width)...)
	visual = append(visual, u16(height)...)
	visual = append(visual, make([]byte, 50)...)
	return mp4Box("hvc1", visual, mp4Box("hvcC", record))
}

func tkhd(width, height uint32) []byte {
	fields := append([]byte{0}, make([]byte, 75)...)
	fields = append(fields, u32(width<<16)...)
	fields = append(fields, u32(height<<16)...)
	return mp4Box("tkhd", fields)
}

func audioEntry() []byte {
	return mp4Box("mp4a", make([]byte, 28), mp4Box("esds", make([]byte, 20)))
}

func trackBox(entries ...[]byte) []byte {
	stsdBody := [][]byte{make([]byte, 4), u32(uint32(len(entries)))}
	stsdBody = append(stsdBody, entries...)
	stbl := mp4Box("stbl", mp4Box("stsd", stsdBody...))
	return mp4Box("trak", tkhd(640, 1280), mp4Box("mdia", mp4Box("minf", stbl)))
}

func mp4File(video []byte) []byte {
	moov := mp4Box("moov", mp4Box("mvhd", make([]byte, 100)), video, trackBox(audioEntry()))
	mdat := append(u32(1), []byte("mdat")...)
	mdat = append(mdat, u64(48)...)
	mdat = append(mdat, make([]byte, 32)...)
	ftyp := mp4Box("ftyp", []byte("isom"), make([]byte, 4), []byte("isomavc1"))
	return append(append(ftyp, mdat...), moov...)
}

func u64(v uint64) []byte {
	out := make([]byte, 8)
	binary.BigEndian.PutUint64(out, v)
	return out
}

func sampledMP4(sizes []int, chunks []int, entries ...[]byte) []byte {
	ftyp := mp4Box("ftyp", []byte("isom"), make([]byte, 4), []byte("isomavc1"))
	total := 0
	for _, s := range sizes {
		total += s
	}
	mdat := mp4Box("mdat", make([]byte, total))
	offsets := []byte{}
	offset, sample := len(ftyp)+8, 0
	for _, count := range chunks {
		offsets = append(offsets, u32(uint32(offset))...)
		for i := 0; i < count; i++ {
			offset += sizes[sample+i]
		}
		sample += count
	}
	stsdBody := [][]byte{make([]byte, 4), u32(uint32(len(entries)))}
	stsdBody = append(stsdBody, entries...)
	stsz := append(make([]byte, 8), u32(uint32(len(sizes)))...)
	for _, s := range sizes {
		stsz = append(stsz, u32(uint32(s))...)
	}
	stsc := append(make([]byte, 4), u32(uint32(len(chunks)))...)
	for i, count := range chunks {
		row := u32(uint32(i + 1))
		row = append(row, u32(uint32(count))...)
		stsc = append(stsc, append(row, u32(1)...)...)
	}
	stco := append(make([]byte, 4), u32(uint32(len(chunks)))...)
	stco = append(stco, offsets...)
	stbl := mp4Box("stbl", mp4Box("stsd", stsdBody...), mp4Box("stts", make([]byte, 8)),
		mp4Box("stsz", stsz), mp4Box("stsc", stsc), mp4Box("stco", stco))
	video := mp4Box("trak", tkhd(640, 1280), mp4Box("mdia", mp4Box("minf", stbl)))
	moov := mp4Box("moov", mp4Box("mvhd", make([]byte, 100)), video, trackBox(audioEntry()))
	return append(append(ftyp, mdat...), moov...)
}

func entrySizes(t *testing.T, path string) [][2]int {
	t.Helper()
	_, moov, err := readMoov(path)
	if err != nil || moov == nil {
		t.Fatalf("readMoov: %v", err)
	}
	out := [][2]int{}
	for _, track := range tracks(moov) {
		for _, entry := range sampleEntries(moov, track[0], track[1]) {
			if entry.kind == "mp4a" {
				continue
			}
			field := entry.content + entrySizeOffset
			out = append(out, [2]int{be16(moov[field : field+2]), be16(moov[field+2 : field+4])})
		}
	}
	return out
}

func chunkTable(t *testing.T, path string) [][3]int {
	t.Helper()
	_, moov, err := readMoov(path)
	if err != nil || moov == nil {
		t.Fatalf("readMoov: %v", err)
	}
	track := tracks(moov)[0]
	stsd, stsc, _, _, chunks, ok := sampleTables(moov, track)
	if !ok {
		t.Fatal("sampleTables failed")
	}
	_ = stsd
	rows := int(binary.BigEndian.Uint32(moov[stsc+4 : stsc+8]))
	table := make([][3]int, rows)
	for r := 0; r < rows; r++ {
		table[r] = [3]int{
			int(binary.BigEndian.Uint32(moov[stsc+8+r*12 : stsc+12+r*12])),
			int(binary.BigEndian.Uint32(moov[stsc+12+r*12 : stsc+16+r*12])),
			int(binary.BigEndian.Uint32(moov[stsc+16+r*12 : stsc+20+r*12])),
		}
	}
	numbers := []int{}
	for i, r := range table {
		last := len(chunks)
		if i+1 < rows {
			last = table[i+1][0] - 1
		}
		for j := r[0] - 1; j < last; j++ {
			numbers = append(numbers, r[2])
		}
	}
	out := [][3]int{}
	for i, c := range chunks {
		out = append(out, [3]int{c[0], c[1], numbers[i]})
	}
	return out
}

func TestSPSPictureSize(t *testing.T) {
	cases := []struct {
		sps  string
		want [2]int
	}{
		{sps640x1280, [2]int{640, 1280}},
		{sps720x1280, [2]int{720, 1280}},
		{sps360x654, [2]int{360, 654}},
		{sps544x988, [2]int{544, 988}},
		{"67640028acd94078044fde0220000003002000000643e2c5b2c0", [2]int{1920, 1080}},
		{"6742c00ad907279e23011000000300100000030320f1226480", [2]int{100, 50}},
		{"67f4000a919b28e4f1f17808800000030080000019078912cb", [2]int{98, 54}},
		{"6764000aacd9424be2223011000003000100000300320f122596", [2]int{130, 66}},
		{"6764000af36515f8f8fc05b2000003000200000300641e244b2c", [2]int{66, 34}},
		{"677a000abcd9457e589c0440000003004000000c83c4896580", [2]int{72, 40}},
		{"676e000aa6cd9457e493011000000300100000030320f1225960", [2]int{74, 42}},
	}
	for _, tc := range cases {
		w, h, err := spsPictureSize(mustHex(tc.sps))
		if err != nil || [2]int{w, h} != tc.want {
			t.Errorf("spsPictureSize(%s) = (%d,%d,%v), want %v", tc.sps, w, h, err, tc.want)
		}
	}
	if got := unescape([]byte{0, 0, 3, 1, 0, 0, 3, 0, 3}); !bytes.Equal(got, []byte{0, 0, 1, 0, 0, 0, 3}) {
		t.Errorf("unescape = %v", got)
	}
}

func TestHEVCSPSPictureSize(t *testing.T) {
	cases := []struct {
		sps  string
		want [2]int
	}{
		{"42010101600000030090000003000003005da005a20050165959a4932bc05a020000030002000003003210", [2]int{720, 1280}},
		{"42010101600000030090000003000003005aa0044200f87de5959a4932bc05a02000000300200000030321", [2]int{544, 988}},
		{"4201010408000003009d0800000300003fb005020169365959a4932bc05a020000030002000003003210", [2]int{640, 360}},
		{"4201010408000003009e0800000300001e90069024e79f2cacd24995e02d010000030001000003001908", [2]int{98, 66}},
		{"42010401600000030090000003000003003f0000a005020169659594aca565924caf016808000003000800000300c840", [2]int{640, 360}},
	}
	for _, tc := range cases {
		w, h, err := hevcSPSPictureSize(mustHex(tc.sps))
		if err != nil || [2]int{w, h} != tc.want {
			t.Errorf("hevcSPSPictureSize(%s) = (%d,%d,%v), want %v", tc.sps, w, h, err, tc.want)
		}
	}
}

func flvConfigTag(record []byte) []byte {
	return mp4FLVTag(9, append([]byte{0x17, 0x00, 0, 0, 0}, record...))
}

func flvFrameTag(size int, key bool) []byte {
	first := byte(0x27)
	if key {
		first = 0x17
	}
	return mp4FLVTag(9, append([]byte{first, 1, 0, 0, 0}, make([]byte, size)...))
}

func mp4FLVTag(kind byte, body []byte) []byte {
	return tag(kind, 0, body)
}

func twoConfigs(sizes []int, changeAt int) *FlvVideoConfigs {
	configs := &FlvVideoConfigs{}
	records := [][]byte{avcRecord(sps640x1280), avcRecord(sps720x1280)}
	first := flvConfigTag(records[0])
	configs.Add(first[:tagHdrSize], bodyOf(first))
	for i, size := range sizes {
		if i == changeAt {
			second := flvConfigTag(records[1])
			configs.Add(second[:tagHdrSize], bodyOf(second))
		}
		frame := flvFrameTag(size, false)
		configs.Add(frame[:tagHdrSize], bodyOf(frame))
	}
	return configs
}

func bodyOf(t []byte) []byte {
	return t[tagHdrSize : len(t)-prevTagSz]
}

func TestFlvVideoConfigsAndInBandParameterSets(t *testing.T) {
	first, second := avcRecord(sps640x1280), avcRecord(sps720x1280)
	configs := &FlvVideoConfigs{}
	tags := [][]byte{
		mp4FLVTag(18, []byte{0x02, 0, 10}),
		flvConfigTag(first),
		mp4FLVTag(8, append([]byte{0xaf, 1}, make([]byte, 7)...)),
		flvFrameTag(10, true),
		flvFrameTag(20, false),
		flvConfigTag(first),
		flvFrameTag(0, false),
		flvFrameTag(30, false),
		flvConfigTag(second),
		flvConfigTag(first),
		flvConfigTag(second),
		flvFrameTag(40, true),
		mp4FLVTag(9, []byte{0x17, 2, 0, 0, 0}),
	}
	for _, tg := range tags {
		configs.Add(tg[:tagHdrSize], bodyOf(tg))
	}
	if len(configs.Records) != 2 || !bytes.Equal(configs.Records[0], first) || !bytes.Equal(configs.Records[1], second) {
		t.Fatalf("records = %d", len(configs.Records))
	}
	if !reflect.DeepEqual(configs.Sizes, []int{10, 20, 30, 40}) {
		t.Fatalf("sizes = %v", configs.Sizes)
	}
	if !reflect.DeepEqual(configs.Changes, [][2]int{{0, 0}, {3, 1}}) {
		t.Fatalf("changes = %v", configs.Changes)
	}
	if got := configs.OfSamples([]int{20, 30, 40}); !reflect.DeepEqual(got, []int{0, 0, 1}) {
		t.Fatalf("OfSamples = %v", got)
	}
	if got := configs.OfSamples([]int{10, 20, 31}); got != nil {
		t.Fatalf("OfSamples unexpected match: %v", got)
	}

	sets := append([]byte{0, 0, 0, byte(len(mustHex(sps720x1280)))}, mustHex(sps720x1280)...)
	sets = append(sets, 0, 0, 0, byte(len(pps)))
	sets = append(sets, pps...)
	keyframe := mp4FLVTag(9, append([]byte{0x17, 1, 0, 0, 0}, append(sets, make([]byte, 10)...)...))
	got := configs.WithParameterSets(flvFrameTag(10, true))
	if !bytes.Equal(got, keyframe) {
		t.Fatalf("WithParameterSets = %x, want %x", got, keyframe)
	}
	nonKey := flvFrameTag(10, false)
	if !bytes.Equal(configs.WithParameterSets(nonKey), nonKey) {
		t.Fatal("non-keyframe was modified")
	}
}

func TestEnhancedHEVCTag(t *testing.T) {
	cases := []struct{ in, want []byte }{
		{mp4FLVTag(9, []byte{0x1c, 0, 0, 0, 0, 'h', 'v', 'c', 'C'}), mp4FLVTag(9, []byte{0x90, 'h', 'v', 'c', '1', 'h', 'v', 'c', 'C'})},
		{mp4FLVTag(9, []byte{0x1c, 1, 0, 0, 7, 'f', 'r', 'a', 'm', 'e'}), mp4FLVTag(9, []byte{0x91, 'h', 'v', 'c', '1', 0, 0, 7, 'f', 'r', 'a', 'm', 'e'})},
		{mp4FLVTag(9, []byte{0x2c, 1, 0, 0, 0, 'f', 'r', 'a', 'm', 'e'}), mp4FLVTag(9, []byte{0xa1, 'h', 'v', 'c', '1', 0, 0, 0, 'f', 'r', 'a', 'm', 'e'})},
		{mp4FLVTag(9, []byte{0x1c, 2, 0, 0, 0}), mp4FLVTag(9, []byte{0x92, 'h', 'v', 'c', '1'})},
	}
	for _, tc := range cases {
		if got := EnhancedHEVCTag(tc.in); !bytes.Equal(got, tc.want) {
			t.Errorf("EnhancedHEVCTag = %x, want %x", got, tc.want)
		}
	}
	for _, unchanged := range [][]byte{[]byte(tHeader), mp4FLVTag(8, []byte{0x1c, 1, 0, 0, 0, 'a'}), mp4FLVTag(9, []byte{0x17, 1, 0, 0, 0, 'f'}), mp4FLVTag(9, []byte{0x91, 'h', 'v', 'c', '1', 0, 0, 0, 'f'})} {
		if got := EnhancedHEVCTag(unchanged); !bytes.Equal(got, unchanged) {
			t.Errorf("EnhancedHEVCTag modified %x to %x", unchanged, got)
		}
	}
}

func TestFixMP4Dimensions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mp4")
	original := mp4File(trackBox(
		avcEntry(sps640x1280, 640, 1280, "avc1"),
		avcEntry(sps720x1280, 640, 1280, "avc1"),
	))
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := FixMP4Dimensions(path)
	if err != nil || n != 1 {
		t.Fatalf("FixMP4Dimensions = %d, %v", n, err)
	}
	if got := entrySizes(t, path); !reflect.DeepEqual(got, [][2]int{{640, 1280}, {720, 1280}}) {
		t.Fatalf("entry sizes = %v", got)
	}
	_, moov, _ := readMoov(path)
	tkhdBox := children(moov, tracks(moov)[0][0], tracks(moov)[0][1], [][]byte{[]byte("tkhd")})[0]
	if got := [2]uint32{binary.BigEndian.Uint32(moov[tkhdBox[1]-8 : tkhdBox[1]-4]), binary.BigEndian.Uint32(moov[tkhdBox[1]-4 : tkhdBox[1]])}; got != [2]uint32{720 << 16, 1280 << 16} {
		t.Fatalf("display size = %v", got)
	}

	// HEVC entry with a wrong label is corrected from its hvcC SPS.
	hevcSPS := mustHex("42010101600000030090000003000003005aa0044200f87de5959a4932bc05a02000000300200000030321")
	hvc := hvccRecord([2][]byte{{33}, hevcSPS})
	hevcPath := filepath.Join(dir, "hevc.mp4")
	hevcData := mp4File(trackBox(hvcEntry(hvc, 640, 360)))
	if err := os.WriteFile(hevcPath, hevcData, 0o644); err != nil {
		t.Fatal(err)
	}
	n, err = FixMP4Dimensions(hevcPath)
	if err != nil || n != 1 {
		t.Fatalf("HEVC FixMP4Dimensions = %d, %v", n, err)
	}
	if got := entrySizes(t, hevcPath); !reflect.DeepEqual(got, [][2]int{{544, 988}}) {
		t.Fatalf("HEVC entry sizes = %v", got)
	}
}

func TestAddSampleEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "video.mp4")
	sizes := []int{10, 20, 30, 40, 50}
	original := sampledMP4(sizes, []int{3, 2}, avcEntry(sps640x1280, 640, 1280, "avc1"))
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	start := chunkTable(t, path)[0][0]

	// Two frames skipped by FFmpeg; the configuration changes at frame 4.
	configs := twoConfigs([]int{7, 9, 10, 20, 30, 40, 50}, 4)
	ok, err := AddSampleEntries(path, configs)
	if err != nil || !ok {
		t.Fatalf("addSampleEntries = %v, %v", ok, err)
	}
	wantChunks := [][3]int{{start, 2, 1}, {start + 30, 1, 2}, {start + 60, 2, 2}}
	if got := chunkTable(t, path); !reflect.DeepEqual(got, wantChunks) {
		t.Fatalf("chunks = %v, want %v", got, wantChunks)
	}
	_, moov, _ := readMoov(path)
	video := tracks(moov)[0]
	entries := sampleEntries(moov, video[0], video[1])
	if len(entries) != 2 || !bytes.Equal(moov[entries[0].content+entryChildrenOff+8:entries[0].end], avcRecord(sps640x1280)) ||
		!bytes.Equal(moov[entries[1].content+entryChildrenOff+8:entries[1].end], avcRecord(sps720x1280)) {
		t.Fatalf("sample entry records mismatch")
	}
	data, _ := os.ReadFile(path)
	oldMoov := bytes.Index(original, []byte("moov")) - 4
	if !bytes.Equal(data[:oldMoov], original[:oldMoov]) || string(data[oldMoov+4:oldMoov+8]) != "free" {
		t.Fatal("original media or old moov header was damaged")
	}
	n, err := FixMP4Dimensions(path)
	if err != nil || n != 1 || !reflect.DeepEqual(entrySizes(t, path), [][2]int{{640, 1280}, {720, 1280}}) {
		t.Fatalf("dimension fix = %d, %v, sizes=%v", n, err, entrySizes(t, path))
	}

	// Unmatchable sample sizes leave the MP4 untouched.
	bad := filepath.Join(dir, "bad.mp4")
	badData := sampledMP4([]int{10, 20, 31}, []int{3}, avcEntry(sps640x1280, 640, 1280, "avc1"))
	if err := os.WriteFile(bad, badData, 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err = AddSampleEntries(bad, twoConfigs([]int{10, 20, 30}, 1))
	if err != nil || ok {
		t.Fatalf("unmatchable addSampleEntries = %v, %v", ok, err)
	}
	after, _ := os.ReadFile(bad)
	if !bytes.Equal(after, badData) {
		t.Fatal("unmatchable MP4 was modified")
	}
}
