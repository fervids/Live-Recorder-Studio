# Spike S3a-core — FLV demux + timestamp normalisation (desktop proof)

Scope: `docs/research-android-version.md` §4.3 and §6 spike **S3a** ("demux a
captured real TikTok FLV (H.264/AAC) → `MediaMuxer` MP4, stream-copied").
`MediaMuxer` is Android-only and no device/SDK exists in this session, so
this spike proves/disproves the **risky pure-logic core** on desktop today:
FLV demuxing, the Windows timestamp-normalisation rules, A/V sync maths,
and stream-copy payload integrity. Everything that needs a device is
labelled **BLOCKED-no-device** and is never claimed as passed.

> The Python reference tools (`tools/flv_ref.py`, `tools/verify.py`,
> `tools/make_damaged.py`) were removed in the Go-only cleanup; the
> fixtures and recorded results below are retained as evidence (tools
> recoverable from git history).

## What ran, what didn't (read this first)

| Artifact | Status |
|---|---|
| Python reference prototype (`tools/flv_ref.py`, `tools/verify.py`) | **RAN** on system Python 3.15 + desktop ffmpeg/ffprobe 9.1. **26/26 checks PASS** (`fixtures/verify_output.txt`). |
| Kotlin port (`src/main/kotlin/s3flv/`, `src/test/kotlin/s3flv/VerifyMain.kt`) | **WRITTEN, NOT RUN.** No JDK was present in this session (`java`/`kotlinc`/`gradle` not found; parent was installing OpenJDK 17 in parallel and it had not landed when this spike finished). The Kotlin is a rule-for-rule port of the Python reference that *did* run; compile/run commands are below. |
| Gradle wrapper jar | **NOT GENERATED** (needs a `gradle` binary/JDK). `gradle/wrapper/gradle-wrapper.properties` is pinned (8.10.2); run `gradle wrapper` once a JDK exists, then `gradle verifyKotlin`. |
| `MediaMuxer` feeding, ExoPlayer playback, 30-min real-media sync on device | **BLOCKED-no-device.** See "What remains blocked". |

Reproduce the Python run:

```powershell
python tools/make_damaged.py   # (re)builds fixtures/damaged_60s.flv from clean_60s.flv
python tools/verify.py         # 26 checks, exit 0; full log in fixtures/verify_output.txt
```

Reproduce the Kotlin run (once JDK 17 + Gradle wrapper exist):

```powershell
gradle wrapper
gradle verifyKotlin --args="fixtures/clean_60s.flv fixtures/damaged_60s.flv"
gradle run --args="demux fixtures/clean_60s.flv out.tsv"
gradle run --args="normalize fixtures/damaged_60s.flv out.flv"
```

## Rules ported from the Windows pipeline (file:line)

The ported logic is `FlvTimestampNormalizer` in
`src/gui/recorder_service.py`, used live by the recorder
(`recorder_service.py:1250-1253`, feed at `:1508`, finish at `:1564`),
by the preview proxy (`src/gui/webapp/stream.py:660-704`), and by the CLI
recorder (`src/core/tiktok_recorder.py:504-507,602`). Class docstring
(`recorder_service.py:344-352`): CDN reconnects can resume with a timestamp
tens of minutes ahead; remuxing that raw gives a video that "freezes until
the clock catches up"; on each backward/oversized forward jump the rest of
the segment is shifted by a constant offset.

| # | Rule | Windows source | Ported to |
|---|---|---|---|
| 1 | Defaults `gap_ms=2000`, `step_ms=40` | `recorder_service.py:354` | `TimestampNormalizer(gapMs=2000, stepMs=40)`; `flv_ref.TsNormalizer` |
| 2 | 8 MiB max tag size ceiling | `recorder_service.py:152-156` | `MAX_TAG_DATA_SIZE` |
| 3 | Per-tag-type high-water marks (audio/video legitimately share a timestamp; only same-type regression/equality/oversized jump is a splice) | `recorder_service.py:360-363`, `:595-600`, `:631` | `lastTsByType` in both ports |
| 4 | Reconnect resync: first tag after a resync is forced to `last_ts + step`, offset recomputed | `recorder_service.py:368`, `:434-435`, `:602-610` | `pendingResync` flag |
| 5 | Same-type regression **or** forward jump `> gap_ms`: constant-offset shift of the whole segment anchored at `max(last_ts, prev_type_ts) + step` (preserves intra-segment spacing instead of stretching playback) | `recorder_service.py:611-623` (rationale `:614-617`) | identical branch in both ports |
| 6 | Clamp adjusted timestamp at 0 | `recorder_service.py:624` | `max(0, adjusted)` |
| 7 | Duplicate-DTS bump: if `adjusted <= prev_type_ts`, bump offset so this tag lands at `prev_type_ts + step` — never emit duplicate DTS for one type (script tag, AVC seq header and first frame can share a timestamp after a reconnect) | `recorder_service.py:625-630` | identical branch in both ports |
| 8 | `last_ts = max(last_ts, adjusted)` | `recorder_service.py:632` | identical |
| 9 | Rewrite only the 4 timestamp bytes (low-24 + extended byte) of the tag header | `recorder_service.py:633-636` | `normalizeFlvBytes` / `normalize_flv` |
| 10 | AVC config-change tracking: remember first avcC, flag any later difference, because ffmpeg's muxer keeps only the first avcC and a changed config cannot be stream-copied | `recorder_service.py:372-377`, `:488-506` | `DemuxResult.avcConfigChanged` in both ports |
| 11 | Reconnect FLV header detection at a tag boundary | `recorder_service.py:427-435`, `:445-469` (simplified, see Deviations) | demuxer `resync` pseudo-tag → `pendingResync` |

Not ported (deliberately, and why):

- **Repair-by-re-encode** (`src/gui/webapp/state.py:3808-3849`,
  `setpts=N/FRAME_RATE/TB` / `asetpts=N/SR/TB` at `:3825`): this is the
  fallback for files captured *before* live normalisation existed
  ("multi-hour timestamp jumps that show as a frozen frame", `:3811-3812`;
  user-facing copy at `README.md:151`, `:263-266`). S3a is a stream-copy
  spike, so re-encoding is out of scope; the live normaliser above is the
  rule set that prevents the damage in the first place.
- **Byte-stream machinery**: chunked `feed()`, garbage resync scanning and
  header-inside-partial-tag recovery (`recorder_service.py:379-573`,
  `640-703`). That exists because Windows splices a live network byte
  stream. The Android demuxer parses a file/stream at tag boundaries and
  only needs the boundary-header case (rule 11). A future live-recording
  variant must re-add partial-tag/header scanning or guarantee the demuxer
  is only fed at tag boundaries — see BLOCKED list.

### Deviations (explicit, not silent)

1. **Common-origin rebasing of samples (both ports, demux path only).**
   Windows hands normalised FLV *bytes* to ffmpeg, whose demuxer subtracts
   `start_time`. `MediaMuxer` has no such step, so the demuxer subtracts
   `min(DTS, PTS)` over all samples itself. Using min-PTS alone is wrong
   with B-frames (first decoded frame has DTS < min PTS, which would go
   negative). The byte-rewrite path (`normalizeFlvBytes`) does **not**
   rebase — faithful to Windows, and ffmpeg handles it. Consequence found
   in testing: the ffmpeg-produced MP4 still shows first video DTS
   `-0.046s` (edit-list handled), because that path never saw our rebased
   sample times. Whether `MediaMuxer` accepts the rebased (≥0) times is
   **BLOCKED-no-device**.
2. **Initial-offset preservation is faithful.** If a stream's first tags
   start at a large timestamp, rule 3/5 never fire for the first tag of
   each type (no `prev`), so the normaliser keeps the large offset — same
   as Windows. The demux-path rebasing (deviation 1) is what makes this
   safe for `MediaMuxer`. Do not "fix" the normaliser itself.
3. **Duplicate-DTS bump also fires on sequence headers** (faithful to
   rule 7): an AVC sequence header at ts=0 followed by a first frame at
   ts=0 bumps the frame to ts=40. Harmless after rebasing; observed in
   fixtures and kept for fidelity.
4. **Reconnect headers are only recognised at tag boundaries** in the
   ports (rule 11 simplification above), whereas Windows also finds them
   inside a stale partial tag. The damaged fixture exercises rules 5/7,
   not header splicing; a header-splice fixture is future device-spike
   work.

## Fixtures (regenerable, each < 5 MB)

`fixtures/clean_60s.flv` (3,573,383 bytes) — generated with desktop ffmpeg
lavfi, H.264 (libx264, B-frames `bf=2`, GOP 60) + AAC-LC 48 kHz stereo:

```powershell
ffmpeg -y -f lavfi -i "testsrc2=size=640x360:rate=30:duration=60" `
  -f lavfi -i "sine=frequency=440:sample_rate=48000:duration=60" `
  -c:v libx264 -preset veryfast -b:v 400k -g 60 -keyint_min 60 -sc_threshold 0 -bf 2 `
  -c:a aac -b:a 64k -ac 2 -shortest fixtures/clean_60s.flv
```

`fixtures/damaged_60s.flv` (same size) — `tools/make_damaged.py` byte-level
timestamp patching of the clean file (payloads untouched, only tag-header
timestamp bytes rewritten):

- tags with raw ts in **[30000, 45000) ms: ts += 90 min** (5,400,000 ms) —
  simulates a reconnect resuming "tens of minutes ahead"
  (`recorder_service.py:347-349`) after only seconds of media;
- tags with raw ts **≥ 45000 ms: ts = ts − 45000 + 5000** — simulates a
  second reconnect whose clock restarted near zero;
- frame spacing inside each segment is preserved.

Regenerate: `python tools/make_damaged.py`. A 30-minute *media* file was
not generated (keeps fixtures < 5 MB and generation cheap); instead the
30-min claim is extrapolated with a synthetic timestamp-only test
(54,000 video + ~84,375 audio timestamps, same +90 min / reset jumps) —
labelled as timestamps-only wherever cited.

## Test results vs §6 S3a pass criteria

Stated tolerances (chosen before running, from frame quantisation):
A/V start offset ≤ **120 ms** (one AAC frame at 48 kHz is 21.3 ms; one
video frame at 30 fps is 33 ms; priming adds ~1 AAC frame);
A/V drift change (median nearest-audio-minus-video-PTS-diff, last 60
frames minus first 60) ≤ **100 ms** over the file; end skew
(video PTS span − audio PTS span) ≤ **200 ms**.

Measured numbers (Python reference, `fixtures/verify_output.txt`):

- Counts vs ffprobe ground truth: **video 1800 = 1800, audio 2814 = 2814**
  (demux == `ffprobe -count_packets`, clean file). MP4 output counts also
  1800/2814, and MP4 per-track sample-size multisets exactly equal the
  demuxed sample sizes (payloads byte-identical through stream copy:
  video 3,009,380 bytes, audio 479,737 bytes).
- Codec config extracted: avcC length-size 4, 1 SPS, 1 PPS
  (profile 100, level 30); AAC AudioSpecificConfig `1190…` (2 bytes);
  `avc_config_changed=false` on both fixtures (one sequence header each).
- Strictly monotonic DTS per track: **yes** on clean, damaged-normalised
  and synthetic inputs (video first DTS 0 after rebase; clean last
  59,967 ms; audio last 60,056 ms). Sorted video PTS also strictly
  increasing (span 59,967 ms) — note PTS in *decode* order is legitimately
  non-monotonic with B-frames; that is what MP4 composition offsets are
  for, and `MediaMuxer`'s tolerance of it is BLOCKED-no-device.
- A/V sync, clean 60 s: start offset **−21 ms** (audio first PTS 46 ms,
  video first PTS 67 ms after rebase), drift change **0.0 ms**,
  end skew **−43 ms**. Damaged-normalised: identical drift/skew numbers.
- Damaged input: raw max video DTS **5,444,967 ms** (ffprobe agrees:
  5444.967 s — the multi-hour/frozen class). Normaliser fires **2
  splices**; normalised last video DTS **60,040 ms**; ffmpeg stream-copy
  to MP4 yields format duration **60.104 s**, last video DTS 59.994 s.
  No frozen/multi-hour output. ✔
- Synthetic 30-min timestamps: strictly monotonic per track, 2 splices,
  last video DTS 1,800,002 ms vs ideal 1,800,000 ms (2 ms error).

| §6 S3a criterion (`research-android-version.md:553-558`) | Desktop-core verdict | Evidence |
|---|---|---|
| Demux real-world-shaped H.264/AAC FLV, stream-copy payloads intact | **PASS (desktop)** | counts/sizes above; samples are FLV's length-prefixed AVC bodies + raw AAC frames, no transcoding anywhere in the path |
| Playable MP4 (desktop players) | **PASS (desktop, via ffmpeg intermediate)** | normalised FLV → `ffmpeg -c copy` MP4, ffprobe-verified (counts, sizes, monotonic DTS, 60.1 s). This mirrors the Windows post-stop convert; it is **not** a `MediaMuxer` result |
| A/V sync held over 30 min | **PARTIAL**: 60 s real media PASS (drift 0.0 ms ≤ 100 ms tol.); 30-min synthetic-timestamp PASS; 30-min real media **BLOCKED-no-device** | numbers above |
| Timestamp-jump inputs don't produce frozen/multi-hour files | **PASS (desktop)** | damaged fixture: 5444.967 s raw → 60.04 s normalised → 60.104 s MP4 |
| Playable in ExoPlayer | **BLOCKED-no-device** | needs a device + `MediaMuxer`-produced file |
| → `MediaMuxer` MP4 itself | **BLOCKED-no-device** | the actual S3a headline claim remains unproven until run on device; fallback per §6 is raw-FLV + post-stop transmux |

**Overall S3a-core verdict: PASS on desktop for everything that can be
proven without Android APIs. S3a as written is NOT passed** — its
pass criteria name `MediaMuxer` and ExoPlayer explicitly.

## What remains BLOCKED (needs device/SDK, in dependency order)

1. **`MediaMuxer` track format construction** from our extracted config:
   video `csd-0`/`csd-1` expectations (SPS/PPS in Annex-B form as produced
   by `MediaCodec` output formats) vs our raw SPS/PPS lists; audio
   `csd-0` = AudioSpecificConfig. Unverified — likely a few iterations of
   "wrong csd" errors on device.
2. **Annex-B→AVCC**: largely moot for FLV (samples are already
   length-prefixed; SPS/PPS live in the sequence header, not in frames —
   verified in our fixtures by size equality through ffmpeg). Still must
   confirm on device that `MediaMuxer` accepts these bodies verbatim,
   including any AUD/SEI NALs TikTok muxes in, and frame-only (no SPS/PPS
   insertion) keyframes.
3. **`MediaMuxer` timestamp acceptance**: rebased ≥0 DTS/PTS, B-frame
   PTS non-monotonicity in decode order (composition offsets), AAC
   priming/edit-list behaviour (our fixtures show a 21 ms audio/video
   start diff — within tolerance, but `MediaMuxer`'s own rounding may
   differ), and interleave ordering across tracks.
4. **ExoPlayer playback** of the resulting MP4 (seekability, faststart
   expectations differ from ffmpeg's).
5. **30-min real-media A/V sync on device**, plus the AVC-config-change
   case (rule 10): on change, stream-copy to `MediaMuxer` is expected to
   corrupt (only first avcC is written); Windows falls back to re-encode.
   The Android fallback (raw FLV + post-stop transmux/re-encode vs
   track restart) is a device-spike decision.
6. **Live-stream demux feeding**: this spike demuxes complete files.
   Recording from a growing network stream needs the boundary guarantees
   in Deviations #4, and reconnect-header splicing inside partial tags.
7. **Kotlin compile/run** of the port shipped here (needs the JDK that
   had not landed; commands at top).

## Exact Kotlin API surface for the future Android app

Pure-JVM core already in `src/main/kotlin/s3flv/` (no Android imports —
keep it that way; Android code sits on the far side of `Sample`):

```kotlin
package s3flv

class TimestampNormalizer(val gapMs: Long = 2000L, val stepMs: Long = 40L) {
    var lastTs: Long; var tsOffset: Long; var splices: Int
    var pendingResync: Boolean          // set on reconnect header / reconnect
    fun normalize(tagType: Int, tsMs: Long): Long   // call for EVERY tag, in order
    fun lastTsFor(tagType: Int): Long?
}

enum class Track { VIDEO, AUDIO }

data class Sample(
    val track: Track,
    val dtsMs: Long, val ptsMs: Long, val ctsMs: Long,   // PTS = DTS + CTS, rebased ≥ 0
    val keyframe: Boolean,
    val nalLengths: List<Int>,          // VIDEO: per-NAL lengths (debug/validation)
    val data: ByteArray,                // VIDEO: length-prefixed NALs; AUDIO: raw AAC frame
)

data class AvcConfig(
    val profile: Int, val compat: Int, val level: Int,
    val lengthSize: Int,                // bytes per NAL length prefix (4 in fixtures)
    val spsList: List<ByteArray>, val ppsList: List<ByteArray>,
    val raw: ByteArray,                 // verbatim avcC for change detection
)

data class DemuxResult(
    val samples: List<Sample>,          // decode (file) order, rebased
    val avcConfig: AvcConfig?, val aacConfig: ByteArray?,
    val avcConfigChanged: Boolean,      // true ⇒ stream-copy unsafe (rule 10)
    val splices: Int, val videoSequenceHeaders: Int,
    val audioSequenceHeaders: Int, val scriptTags: Int, val totalTags: Int,
)

object FlvDemuxer {
    fun demux(bytes: ByteArray, normalize: Boolean = true): DemuxResult
    fun normalizeFlvBytes(bytes: ByteArray): Pair<ByteArray, Int>  // (bytes, splices)
}
```

Future Android call site (illustrative until BLOCKED items 1–3 are
resolved on device — csd construction in particular must be validated
against real `MediaCodec` output formats):

```kotlin
val result = FlvDemuxer.demux(flvBytes)            // spike shape; app: streaming variant
require(!result.avcConfigChanged)                   // else: raw-FLV + re-encode path

val muxer = MediaMuxer(outputPath, MediaMuxer.OutputFormat.MUXER_PRESET_VIDEO)
val videoIdx = muxer.addTrack(MediaFormat.createVideoFormat(
    MediaFormat.MIMETYPE_VIDEO_AVC, width, height).apply {
    setByteBuffer("csd-0", ByteBuffer.wrap(/* SPS, form TBD on device */))
    setByteBuffer("csd-1", ByteBuffer.wrap(/* PPS, form TBD on device */))
    setInteger(MediaFormat.KEY_BIT_RATE, bitrate)
    setInteger(MediaFormat.KEY_FRAME_RATE, fps)
})
val audioIdx = muxer.addTrack(MediaFormat.createAudioFormat(
    MediaFormat.MIMETYPE_AUDIO_AAC, sampleRate, channels).apply {
    setByteBuffer("csd-0", ByteBuffer.wrap(result.aacConfig!!))
})
muxer.start()
for (s in result.samples.sortedBy { it.dtsMs }) {   // chronological across tracks
    val info = MediaCodec.BufferInfo().apply {
        presentationTimeUs = s.ptsMs * 1000
        flags = if (s.keyframe) MediaCodec.BUFFER_FLAG_KEY_FRAME else 0
        offset = 0; size = s.data.size
    }
    muxer.writeSampleData(if (s.track == Track.VIDEO) videoIdx else audioIdx,
                          ByteBuffer.wrap(s.data), info)
}
muxer.stop(); muxer.release()
```

## Layout

```
build.gradle.kts / settings.gradle.kts   JVM app, Java 17, zero dependencies
gradle/wrapper/gradle-wrapper.properties   pinned; generate jar via `gradle wrapper`
src/main/kotlin/s3flv/TimestampNormalizer.kt   rules 1-9 (Windows port)
src/main/kotlin/s3flv/FlvDemuxer.kt            demux + avcC/AAC config + byte normalizer
src/main/kotlin/s3flv/Main.kt                  CLI: demux|normalize|info
src/test/kotlin/s3flv/VerifyMain.kt            desktop assertions (gradle verifyKotlin)
tools/flv_ref.py        Python reference prototype (the one that ran)
tools/make_damaged.py   damaged-fixture generator (byte-level timestamp patching)
tools/verify.py         26-check verification vs ffprobe ground truth
fixtures/clean_60s.flv, fixtures/damaged_60s.flv   3.57 MB each (regenerable)
fixtures/verify_output.txt                     captured 26/26 run log
```
