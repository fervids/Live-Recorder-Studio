package s3flv

import java.io.File

/**
 * CLI mirroring tools/flv_ref.py:
 *   demux     <in.flv> <samples.tsv>   one row per sample (no JSON dep)
 *   normalize <in.flv> <out.flv>       normalized FLV bytes (ffmpeg intermediate)
 *   info      <in.flv>                 counts summary
 */
fun main(args: Array<String>) {
    require(args.size >= 2) { "usage: demux|normalize|info ..." }
    when (args[0]) {
        "demux" -> {
            val result = FlvDemuxer.demux(File(args[1]).readBytes())
            val sb = StringBuilder("track\tdts_ms\tpts_ms\tcts_ms\tkeyframe\tsize\tnal_lengths\n")
            for (s in result.samples) {
                sb.append(s.track.name).append('\t')
                    .append(s.dtsMs).append('\t')
                    .append(s.ptsMs).append('\t')
                    .append(s.ctsMs).append('\t')
                    .append(if (s.keyframe) "1" else "0").append('\t')
                    .append(s.data.size).append('\t')
                    .append(s.nalLengths.joinToString(","))
                    .append('\n')
            }
            File(args[2]).writeText(sb.toString())
            println(
                "video=${result.videoSamples} audio=${result.audioSamples} " +
                    "splices=${result.splices} avc_changed=${result.avcConfigChanged} " +
                    "avc=${result.avcConfig?.let { "len=${it.lengthSize} sps=${it.spsList.size} pps=${it.ppsList.size}" }}"
            )
        }
        "normalize" -> {
            val (out, splices) = FlvDemuxer.normalizeFlvBytes(File(args[1]).readBytes())
            File(args[2]).writeBytes(out)
            println("splices=$splices bytes=${out.size}")
        }
        "info" -> {
            val result = FlvDemuxer.demux(File(args[1]).readBytes(), normalize = false)
            println(
                "tags=${result.totalTags} video=${result.videoSamples} audio=${result.audioSamples} " +
                    "video_seq=${result.videoSequenceHeaders} audio_seq=${result.audioSequenceHeaders} " +
                    "script=${result.scriptTags}"
            )
        }
        else -> error("unknown command ${args[0]}")
    }
}
