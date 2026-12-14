package s3flv

/** Track kinds the future Android app feeds to MediaMuxer. */
enum class Track { VIDEO, AUDIO }

/**
 * One demuxed media sample, ready to hand to MediaMuxer.writeSampleData.
 *
 * [data] for VIDEO is the FLV AVC payload after the 5-byte tag header
 * (frame/codec byte, packet-type byte, 3-byte composition time): a sequence
 * of length-prefixed NAL units using [AvcConfig.lengthSize]-byte lengths.
 * FLV carries AVC in this length-prefixed form already, so no Annex-B
 * start-code conversion is needed for the sample body itself; the SPS/PPS
 * move into the track format (csd-0) from [AvcConfig] instead. Track
 * sequences such as AUD/SEI are passed through untouched.
 * [data] for AUDIO is the raw AAC frame (FLV AAC packet type 1), i.e. no
 * ADTS header, which is what MediaMuxer expects for audio/mp4a-latm.
 *
 * Timestamps are milliseconds; the Android call site multiplies by 1000
 * to get the microseconds MediaMuxer wants. PTS = DTS + CTS (composition
 * offset from the FLV tag). Samples are emitted in decode (file) order.
 */
data class Sample(
    val track: Track,
    val dtsMs: Long,
    val ptsMs: Long,
    val ctsMs: Long,
    val keyframe: Boolean,
    val nalLengths: List<Int>,
    val data: ByteArray,
) {
    // ByteArray in a data class: keep equals/hashCode identity-based on data.
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is Sample) return false
        return track == other.track && dtsMs == other.dtsMs && ptsMs == other.ptsMs &&
            ctsMs == other.ctsMs && keyframe == other.keyframe &&
            nalLengths == other.nalLengths && data.contentEquals(other.data)
    }

    override fun hashCode(): Int {
        var r = track.hashCode()
        r = 31 * r + dtsMs.hashCode()
        r = 31 * r + ptsMs.hashCode()
        r = 31 * r + ctsMs.hashCode()
        r = 31 * r + keyframe.hashCode()
        r = 31 * r + nalLengths.hashCode()
        r = 31 * r + data.contentHashCode()
        return r
    }
}

/** Parsed AVCDecoderConfigurationRecord (the avcC box). */
data class AvcConfig(
    val profile: Int,
    val compat: Int,
    val level: Int,
    /** Bytes per NAL length prefix (lengthSizeMinusOne + 1). */
    val lengthSize: Int,
    val spsList: List<ByteArray>,
    val ppsList: List<ByteArray>,
    /** The verbatim avcC bytes, for byte-for-byte config-change comparison
     *  (recorder_service.py:488-506 _note_avc_config rule). */
    val raw: ByteArray,
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is AvcConfig) return false
        return profile == other.profile && compat == other.compat && level == other.level &&
            lengthSize == other.lengthSize && raw.contentEquals(other.raw)
    }

    override fun hashCode(): Int {
        var r = profile
        r = 31 * r + compat
        r = 31 * r + level
        r = 31 * r + lengthSize
        r = 31 * r + raw.contentHashCode()
        return r
    }
}

data class DemuxResult(
    val samples: List<Sample>,
    val avcConfig: AvcConfig?,
    /** 2-byte AudioSpecificConfig from the AAC sequence header, if seen. */
    val aacConfig: ByteArray?,
    /** True if a later AVC sequence header differed from the first
     *  (recorder_service.py:503-506): stream-copy is then unsafe and the
     *  Windows pipeline re-encodes instead (recorder_service.py:372-377). */
    val avcConfigChanged: Boolean,
    val splices: Int,
    val videoSequenceHeaders: Int,
    val audioSequenceHeaders: Int,
    val scriptTags: Int,
    val totalTags: Int,
) {
    val videoSamples: Int get() = samples.count { it.track == Track.VIDEO }
    val audioSamples: Int get() = samples.count { it.track == Track.AUDIO }
}

/** 8 MiB ceiling, recorder_service.py:152-156 (_MAX_TAG_DATA_SIZE). */
const val MAX_TAG_DATA_SIZE: Int = 8 * 1024 * 1024

private data class RawTag(
    val type: Int,          // 8 audio, 9 video, 18 script; -1 = resync header
    val tsMs: Long,
    val headerOffset: Int,  // offset of the 11-byte tag header in the file
    val dataSize: Int,
    val payloadOffset: Int, // headerOffset + 11
)

/**
 * File-based FLV demuxer (throwaway-spike shape). The future app should
 * keep this exact parsing/normalizing core but feed it from a growing
 * file/network stream; see spike README "API surface".
 */
object FlvDemuxer {

    fun demux(bytes: ByteArray, normalize: Boolean = true): DemuxResult {
        require(bytes.size >= 9 && bytes[0] == 'F'.code.toByte() &&
            bytes[1] == 'L'.code.toByte() && bytes[2] == 'V'.code.toByte()) { "not FLV" }
        val normalizer = TimestampNormalizer()
        val samples = ArrayList<Sample>()
        var avcConfig: AvcConfig? = null
        var firstAvccRaw: ByteArray? = null
        var avcChanged = false
        var aacConfig: ByteArray? = null
        var videoSeq = 0
        var audioSeq = 0
        var script = 0
        var total = 0

        for (tag in parseTags(bytes)) {
            if (tag.type == -1) { // reconnect header at a tag boundary
                normalizer.pendingResync = true
                continue
            }
            total++
            val adjDts = if (normalize) normalizer.normalize(tag.type, tag.tsMs) else tag.tsMs
            val p = tag.payloadOffset
            val end = p + tag.dataSize
            when (tag.type) {
                18 -> script++
                9 -> {
                    val frameType = (bytes[p].toInt() ushr 4) and 0xF
                    val codecId = bytes[p].toInt() and 0xF
                    val packetType = bytes[p + 1].toInt()
                    if (codecId != 7) continue // only AVC is in spike scope
                    if (packetType == 0) {
                        videoSeq++
                        val raw = bytes.copyOfRange(p + 5, end)
                        if (firstAvccRaw == null) firstAvccRaw = raw
                        else if (!raw.contentEquals(firstAvccRaw)) avcChanged = true
                        avcConfig = parseAvcc(raw)
                    } else if (packetType == 1) {
                        val cts = signed24(bytes, p + 2)
                        val body = bytes.copyOfRange(p + 5, end)
                        samples.add(
                            Sample(
                                track = Track.VIDEO,
                                dtsMs = adjDts,
                                ptsMs = adjDts + cts,
                                ctsMs = cts.toLong(),
                                keyframe = frameType == 1,
                                nalLengths = nalLengths(body, avcConfig?.lengthSize ?: 4),
                                data = body,
                            )
                        )
                    }
                    // packetType 2 (end of sequence): not a sample.
                }
                8 -> {
                    val soundFormat = (bytes[p].toInt() ushr 4) and 0xF
                    if (soundFormat != 10) continue // AAC only in spike scope
                    when (bytes[p + 1].toInt()) {
                        0 -> {
                            audioSeq++
                            aacConfig = bytes.copyOfRange(p + 2, end)
                        }
                        1 -> samples.add(
                            Sample(
                                track = Track.AUDIO,
                                dtsMs = adjDts,
                                ptsMs = adjDts,
                                ctsMs = 0L,
                                keyframe = true,
                                nalLengths = emptyList(),
                                data = bytes.copyOfRange(p + 2, end),
                            )
                        )
                    }
                }
            }
        }

        // Rebase (labelled deviation, see README): Windows hands normalized
        // FLV bytes to ffmpeg, whose demuxer subtracts start_time. For
        // MediaMuxer we need a common origin ourselves. Use the minimum
        // over DTS *and* PTS so no sample is negative (B-frame reorder
        // makes the first decoded frame's DTS < min PTS).
        if (samples.isNotEmpty() && normalize) {
            val origin = samples.minOf { minOf(it.dtsMs, it.ptsMs) }
            if (origin != 0L) {
                for (i in samples.indices) {
                    val s = samples[i]
                    samples[i] = s.copy(dtsMs = s.dtsMs - origin, ptsMs = s.ptsMs - origin)
                }
            }
        }

        return DemuxResult(
            samples = samples,
            avcConfig = avcConfig,
            aacConfig = aacConfig,
            avcConfigChanged = avcChanged,
            splices = normalizer.splices,
            videoSequenceHeaders = videoSeq,
            audioSequenceHeaders = audioSeq,
            scriptTags = script,
            totalTags = total,
        )
    }

    /** Rewrites only the 4 timestamp bytes of each tag per
     *  [TimestampNormalizer] (recorder_service.py:633-636). This is the
     *  desktop-check intermediate: the result can be stream-copied to MP4
     *  by ffmpeg exactly as the Windows pipeline does after recording. */
    fun normalizeFlvBytes(bytes: ByteArray): Pair<ByteArray, Int> {
        val out = bytes.copyOf()
        val normalizer = TimestampNormalizer()
        for (tag in parseTags(bytes)) {
            if (tag.type == -1) {
                normalizer.pendingResync = true
                continue
            }
            val adj = normalizer.normalize(tag.type, tag.tsMs)
            val h = tag.headerOffset
            out[h + 4] = ((adj shr 16) and 0xFF).toByte()
            out[h + 5] = ((adj shr 8) and 0xFF).toByte()
            out[h + 6] = (adj and 0xFF).toByte()
            out[h + 7] = ((adj shr 24) and 0xFF).toByte()
        }
        return Pair(out, normalizer.splices)
    }

    private fun parseTags(bytes: ByteArray): List<RawTag> {
        val tags = ArrayList<RawTag>()
        var pos = u32be(bytes, 5).toInt() + 4 // header + initial PreviousTagSize0
        val n = bytes.size
        while (pos + 11 <= n) {
            if (bytes[pos] == 'F'.code.toByte() && bytes[pos + 1] == 'L'.code.toByte() &&
                bytes[pos + 2] == 'V'.code.toByte()
            ) {
                // Reconnect header at a tag boundary (clean splices only;
                // the Windows byte-stream scanner also finds headers inside
                // partial tags — not ported, see TimestampNormalizer docs).
                val off = u32be(bytes, pos + 5).toInt()
                tags.add(RawTag(-1, 0L, pos, off, pos + off))
                pos += off + 4
                continue
            }
            val type = bytes[pos].toInt() and 0xFF
            val dataSize = ((bytes[pos + 1].toInt() and 0xFF) shl 16) or
                ((bytes[pos + 2].toInt() and 0xFF) shl 8) or
                (bytes[pos + 3].toInt() and 0xFF)
            require(type == 8 || type == 9 || type == 18) { "implausible tag type $type at $pos" }
            require(dataSize <= MAX_TAG_DATA_SIZE) { "tag too large ($dataSize) at $pos" }
            val ts = (((bytes[pos + 4].toInt() and 0xFF) shl 16) or
                ((bytes[pos + 5].toInt() and 0xFF) shl 8) or
                (bytes[pos + 6].toInt() and 0xFF)).toLong() or
                ((bytes[pos + 7].toLong() and 0xFF) shl 24)
            val total = 11 + dataSize + 4
            if (pos + total > n) break // truncated tail
            tags.add(RawTag(type, ts, pos, dataSize, pos + 11))
            pos += total
        }
        return tags
    }

    private fun parseAvcc(cfg: ByteArray): AvcConfig? {
        if (cfg.size < 7 || cfg[0].toInt() != 1) return null
        val lengthSize = (cfg[4].toInt() and 0x03) + 1
        var i = 6
        val sps = ArrayList<ByteArray>()
        repeat(cfg[5].toInt() and 0x1F) {
            val len = ((cfg[i].toInt() and 0xFF) shl 8) or (cfg[i + 1].toInt() and 0xFF)
            i += 2
            sps.add(cfg.copyOfRange(i, i + len)); i += len
        }
        val numPps = cfg[i].toInt() and 0xFF; i++
        val pps = ArrayList<ByteArray>()
        repeat(numPps) {
            val len = ((cfg[i].toInt() and 0xFF) shl 8) or (cfg[i + 1].toInt() and 0xFF)
            i += 2
            pps.add(cfg.copyOfRange(i, i + len)); i += len
        }
        return AvcConfig(
            profile = cfg[1].toInt() and 0xFF,
            compat = cfg[2].toInt() and 0xFF,
            level = cfg[3].toInt() and 0xFF,
            lengthSize = lengthSize,
            spsList = sps,
            ppsList = pps,
            raw = cfg,
        )
    }

    private fun nalLengths(body: ByteArray, lengthSize: Int): List<Int> {
        val out = ArrayList<Int>()
        var i = 0
        while (i + lengthSize <= body.size) {
            var len = 0
            for (k in 0 until lengthSize) len = (len shl 8) or (body[i + k].toInt() and 0xFF)
            if (len == 0) break
            require(i + lengthSize + len <= body.size) { "NAL length overruns sample" }
            out.add(len)
            i += lengthSize + len
        }
        return out
    }

    private fun signed24(b: ByteArray, off: Int): Int {
        val v = ((b[off].toInt() and 0xFF) shl 16) or
            ((b[off + 1].toInt() and 0xFF) shl 8) or
            (b[off + 2].toInt() and 0xFF)
        return if (v and (1 shl 23) != 0) v - (1 shl 24) else v
    }

    private fun u32be(b: ByteArray, off: Int): Long =
        ((b[off].toLong() and 0xFF) shl 24) or ((b[off + 1].toLong() and 0xFF) shl 16) or
            ((b[off + 2].toLong() and 0xFF) shl 8) or (b[off + 3].toLong() and 0xFF)
}
