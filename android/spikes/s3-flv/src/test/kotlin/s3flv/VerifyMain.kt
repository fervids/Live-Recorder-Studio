package s3flv

import java.io.File
import kotlin.math.abs

/**
 * Desktop verification harness for the Kotlin port (no JUnit dependency, so
 * it runs offline once the Gradle wrapper exists):
 *   gradle verifyKotlin --args="fixtures/clean_60s.flv fixtures/damaged_60s.flv"
 * Asserts the same properties tools/verify.py checks on the Python
 * reference: counts, strict per-track DTS monotonicity, A/V drift within
 * the tolerances stated in the spike README, damaged-input sanity, and
 * the synthetic 30-minute timestamp extrapolation.
 */
fun main(args: Array<String>) {
    require(args.size >= 2) { "usage: VerifyMain <clean.flv> <damaged.flv>" }
    var failures = 0
    fun check(name: String, ok: Boolean, detail: String) {
        if (!ok) failures++
        println("[${if (ok) "PASS" else "FAIL"}] $name: $detail")
    }

    val clean = FlvDemuxer.demux(File(args[0]).readBytes())
    check("counts-clean-video", clean.videoSamples == 1800, "video=${clean.videoSamples}")
    check("counts-clean-audio", clean.audioSamples == 2814, "audio=${clean.audioSamples}")
    check("avc-config", clean.avcConfig != null && clean.aacConfig != null && !clean.avcConfigChanged,
        "avc=${clean.avcConfig} changed=${clean.avcConfigChanged}")

    for ((label, r) in listOf("clean" to clean)) {
        for (track in Track.values()) {
            val dts = r.samples.filter { it.track == track }.map { it.dtsMs }
            check("mono-dts-$label-$track", strictMono(dts), "n=${dts.size} first=${dts.first()} last=${dts.last()}")
        }
        val m = drift(r.samples)
        check("av-start-offset<=120ms", abs(m.startOffset) <= 120, "${m.startOffset}ms")
        check("av-drift-change<=100ms/60s", abs(m.driftChange) <= 100, "${m.driftChange}ms")
        check("av-end-skew<=200ms", abs(m.endSkew) <= 200, "${m.endSkew}ms")
    }

    val damagedBytes = File(args[1]).readBytes()
    val raw = FlvDemuxer.demux(damagedBytes, normalize = false)
    val rawMax = raw.samples.filter { it.track == Track.VIDEO }.maxOf { it.dtsMs }
    val damaged = FlvDemuxer.demux(damagedBytes)
    val normLast = damaged.samples.filter { it.track == Track.VIDEO }.maxOf { it.dtsMs }
    check("damaged-raw-multihour-class", rawMax > 5_000_000L, "rawMax=${rawMax}ms")
    check("damaged-splices>=2", damaged.splices >= 2, "splices=${damaged.splices}")
    check("damaged-not-multihour", normLast < 120_000L, "normalizedLast=${normLast}ms")
    for (track in Track.values()) {
        val dts = damaged.samples.filter { it.track == track }.map { it.dtsMs }
        check("mono-dts-damaged-$track", strictMono(dts), "n=${dts.size} last=${dts.last()}")
    }
    val dm = drift(damaged.samples)
    check("damaged-av-drift<=100ms", abs(dm.driftChange) <= 100, "${dm.driftChange}ms")
    check("damaged-av-end-skew<=200ms", abs(dm.endSkew) <= 200, "${dm.endSkew}ms")

    // Synthetic 30-minute timestamp extrapolation (timestamps only).
    val norm = TimestampNormalizer()
    val seq = ArrayList<Pair<Int, Long>>()
    var aIndex = 0L
    for (i in 0 until 1800L * 30) {
        val ts = i * 100 / 3
        seq.add(9 to ts)
        while (aIndex * 1024 * 1000 / 48000 <= ts) {
            seq.add(8 to aIndex * 1024 * 1000 / 48000); aIndex++
        }
    }
    seq.sortBy { it.second }
    val adjV = ArrayList<Long>(); val adjA = ArrayList<Long>()
    for ((type, ts) in seq) {
        val rawTs = when {
            ts in 600_000L until 1_200_000L -> ts + 90L * 60 * 1000
            ts >= 1_200_000L -> ts - 1_200_000L + 7000L
            else -> ts
        }
        (if (type == 9) adjV else adjA).add(norm.normalize(type, rawTs))
    }
    check("synthetic30min-mono", strictMono(adjV) && strictMono(adjA),
        "vLast=${adjV.last()}ms aLast=${adjA.last()}ms splices=${norm.splices}")
    check("synthetic30min-end~30min", abs(adjV.last() - 1_800_000L) < 5000L, "last=${adjV.last()}ms")

    println(if (failures == 0) "=== ALL KOTLIN CHECKS PASSED ===" else "=== $failures FAILURES ===")
    if (failures != 0) kotlin.system.exitProcess(1)
}

private fun strictMono(v: List<Long>): Boolean = v.zipWithNext().all { (a, b) -> b > a }

private data class Drift(val startOffset: Long, val driftChange: Long, val endSkew: Long)

private fun drift(samples: List<Sample>): Drift {
    val vPts = samples.filter { it.track == Track.VIDEO }.map { it.ptsMs }.sorted()
    val aPts = samples.filter { it.track == Track.AUDIO }.map { it.ptsMs }.sorted()
    fun nearestDiff(v: Long): Long {
        var lo = 0; var hi = aPts.size
        while (lo < hi) {
            val mid = (lo + hi) / 2
            if (aPts[mid] < v) lo = mid + 1 else hi = mid
        }
        val cands = ArrayList<Long>()
        if (lo < aPts.size) cands.add(aPts[lo] - v)
        if (lo > 0) cands.add(aPts[lo - 1] - v)
        return cands.minByOrNull { abs(it) } ?: 0L
    }
    fun median(v: List<Long>): Long {
        val s = v.sorted()
        return s[s.size / 2]
    }
    val head = median(vPts.take(60).map { nearestDiff(it) })
    val tail = median(vPts.takeLast(60).map { nearestDiff(it) })
    return Drift(
        startOffset = aPts.first() - vPts.first(),
        driftChange = tail - head,
        endSkew = (vPts.last() - vPts.first()) - (aPts.last() - aPts.first()),
    )
}
