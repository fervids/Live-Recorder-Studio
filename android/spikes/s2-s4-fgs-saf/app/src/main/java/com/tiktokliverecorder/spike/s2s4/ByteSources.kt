package com.tiktokliverecorder.spike.s2s4

import android.os.SystemClock
import java.io.InputStream
import java.io.OutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.nio.ByteBuffer
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Byte sources for the recorder writer thread.
 *
 * S2 (§6) explicitly allows "a CDN FLV (or synthetic byte stream if TikTok
 * access is blocked during the spike)". Synthetic is the default here: it
 * needs no TikTok session (that is Spike S1, a different question), no
 * network, and makes gaps measurable. The real-URL path is a plain HTTP
 * copy — it deliberately does NOT fake a TikTok browser identity, FLV
 * demux, or MP4 muxing (those are S1/S3). Files written in URL mode are
 * named *.flv (raw bytes); synthetic files are *.bin. Neither pretends to
 * be a playable MP4.
 *
 * Both sources write under synchronized(out): RecorderService's timeout
 * path force-closes the stream from the main thread after a grace period,
 * and that close must not race a mid-write chunk.
 */
data class SourceResult(
    val bytesWritten: Long,
    val completedTarget: Boolean,
    val error: String? = null,
)

interface ByteSource {
    fun copyTo(out: OutputStream, stopRequested: AtomicBoolean, onProgress: (Long) -> Unit): SourceResult
    /** Best-effort unblock (e.g. disconnect a socket); called on stop/timeout. */
    fun requestAbort() {}
}

/**
 * Deterministic synthetic generator.
 *
 * Every 64 KiB chunk starts with a 28-byte header:
 *   bytes 0..3   magic 'S' '2' 'S' '4'
 *   bytes 4..11  big-endian sequence number (long)
 *   bytes 12..19 big-endian elapsedRealtimeNanos at chunk start (long)
 *   bytes 20..27 big-endian wall-clock epoch millis at chunk start (long)
 * The rest of the chunk is filled with the low byte of the sequence number.
 *
 * After a soak the maintainer can parse headers and PROVE continuity:
 * sequence numbers must be contiguous and elapsed deltas ~chunk interval
 * (250 ms paced). A missing sequence range or a delta spike is a gap —
 * that is the S2 pass/fail evidence ("no gaps > a few seconds", §6 S2),
 * not vibes. See README for a parsing snippet.
 *
 * Pacing: paced mode writes one chunk per [CHUNK_INTERVAL_MS] (~262 KiB/s,
 * ~0.9 GiB/h — big enough to measure, small enough not to fill a phone in a
 * 3 h soak). Fast mode ignores pacing and just hits the target size —
 * that is the S4 "stream-write a 500 MB file" path.
 */
class SyntheticByteSource(
    private val targetBytes: Long,
    private val fast: Boolean,
) : ByteSource {

    override fun copyTo(out: OutputStream, stopRequested: AtomicBoolean, onProgress: (Long) -> Unit): SourceResult {
        var seq = 0L
        var written = 0L
        val chunk = ByteArray(CHUNK_BYTES)
        val startNanos = System.nanoTime()
        try {
            while (written < targetBytes && !stopRequested.get()) {
                val nowNanos = System.nanoTime()
                // Fill deterministically, then stamp the header.
                val fill = (seq and 0xFF).toByte()
                for (i in chunk.indices) chunk[i] = fill
                val header = ByteBuffer.wrap(chunk)
                header.put(0, 'S'.code.toByte())
                header.put(1, '2'.code.toByte())
                header.put(2, 'S'.code.toByte())
                header.put(3, '4'.code.toByte())
                header.putLong(4, seq)
                header.putLong(12, nowNanos - startNanos)
                header.putLong(20, System.currentTimeMillis())

                val n = minOf(CHUNK_BYTES.toLong(), targetBytes - written).toInt()
                synchronized(out) {
                    out.write(chunk, 0, n)
                    if (seq % 4L == 0L) out.flush()
                }
                written += n
                seq++
                onProgress(written)

                if (!fast) {
                    // Pace by absolute schedule so flush cost doesn't drift rate.
                    val due = startNanos + seq * CHUNK_INTERVAL_MS * 1_000_000L
                    val sleepNs = due - System.nanoTime()
                    if (sleepNs > 0) {
                        val ms = sleepNs / 1_000_000L
                        val ns = (sleepNs % 1_000_000L).toInt()
                        Thread.sleep(ms, ns)
                    }
                }
            }
        } catch (e: InterruptedException) {
            Thread.currentThread().interrupt()
            return SourceResult(written, completedTarget = false, error = "interrupted at seq=$seq")
        } catch (e: Exception) {
            return SourceResult(written, completedTarget = false, error = "${e.javaClass.simpleName}: ${e.message} at seq=$seq")
        }
        return SourceResult(written, completedTarget = written >= targetBytes)
    }

    companion object {
        const val CHUNK_BYTES = 64 * 1024
        const val CHUNK_INTERVAL_MS = 250L
    }
}

/**
 * Plain HTTP(S) stream copy for a user-pasted URL. No TikTok identity, no
 * cookie handling, no FLV parsing — a raw byte pipe only, so S2 can also be
 * run against a real CDN URL if the maintainer wants network realism.
 * The URL is never logged or persisted (signed URLs are credentials).
 */
class UrlByteSource(private val url: String) : ByteSource {

    @Volatile
    private var connection: HttpURLConnection? = null

    override fun requestAbort() {
        try {
            connection?.disconnect()
        } catch (_: Exception) {
        }
    }

    override fun copyTo(out: OutputStream, stopRequested: AtomicBoolean, onProgress: (Long) -> Unit): SourceResult {
        var written = 0L
        var input: InputStream? = null
        try {
            val conn = (URL(url).openConnection() as HttpURLConnection).apply {
                connectTimeout = 15_000
                readTimeout = 30_000
                instanceFollowRedirects = true
                setRequestProperty("User-Agent", "S2S4-FixtureSpike/0.1 (plain byte-pipe fixture; not a TikTok client)")
            }
            connection = conn
            val code = conn.responseCode
            if (code !in 200..299) {
                return SourceResult(0L, completedTarget = false, error = "HTTP $code (no body copied)")
            }
            input = conn.inputStream
            val buf = ByteArray(SyntheticByteSource.CHUNK_BYTES)
            while (!stopRequested.get()) {
                val n = input.read(buf)
                if (n < 0) break
                if (n == 0) continue
                synchronized(out) { out.write(buf, 0, n) }
                written += n
                onProgress(written)
            }
            return SourceResult(written, completedTarget = !stopRequested.get() && written > 0L)
        } catch (e: Exception) {
            return SourceResult(written, completedTarget = false, error = "${e.javaClass.simpleName}: ${e.message}")
        } finally {
            try {
                input?.close()
            } catch (_: Exception) {
            }
            requestAbort()
            connection = null
        }
    }
}
