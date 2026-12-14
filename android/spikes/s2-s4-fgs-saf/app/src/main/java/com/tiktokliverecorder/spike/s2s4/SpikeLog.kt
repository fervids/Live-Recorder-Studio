package com.tiktokliverecorder.spike.s2s4

import android.content.Context
import android.os.SystemClock
import android.util.Log
import java.io.File
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * Append-only spike log in the app sandbox (filesDir/spike-log.txt).
 *
 * This is the evidence surface for S2/S4: every service start/stop, timeout,
 * WorkManager probe outcome, storage open/publish/delete, and error lands
 * here with wall-clock + elapsedRealtime so a maintainer on a real device
 * can reconstruct gaps after a soak without logcat (which OEMs truncate).
 */
object SpikeLog {
    private const val TAG = "S2S4Spike"
    private const val FILE_NAME = "spike-log.txt"
    private const val MAX_BYTES = 2_000_000L

    private fun file(context: Context): File = File(context.filesDir, FILE_NAME)

    @Synchronized
    fun log(context: Context, tag: String, message: String) {
        val ts = SimpleDateFormat("yyyy-MM-dd HH:mm:ss.SSS", Locale.US).format(Date())
        val line = "$ts elapsedMs=${SystemClock.elapsedRealtime()} [$tag] $message"
        Log.d(TAG, line)
        try {
            val f = file(context)
            if (f.exists() && f.length() > MAX_BYTES) {
                // Rotate crudely: keep the spike log bounded, note the cut.
                f.writeText("--- log truncated at ${f.length()} bytes by spike ---\n")
            }
            f.appendText(line + "\n")
        } catch (e: Exception) {
            Log.e(TAG, "failed to append spike log: ${e.javaClass.simpleName}: ${e.message}")
        }
    }

    fun readTail(context: Context, maxLines: Int = 200): String {
        return try {
            val f = file(context)
            if (!f.exists()) "(no spike log yet)" else {
                val lines = f.readLines()
                if (lines.isEmpty()) "(spike log empty)" else lines.takeLast(maxLines).joinToString("\n")
            }
        } catch (e: Exception) {
            "(failed to read spike log: ${e.message})"
        }
    }

    fun clear(context: Context) {
        try {
            file(context).writeText("")
            log(context, "log", "log cleared by user")
        } catch (e: Exception) {
            Log.e(TAG, "failed to clear spike log: ${e.message}")
        }
    }
}
