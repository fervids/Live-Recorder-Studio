package com.tiktokliverecorder.spike.s2s4

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import androidx.core.app.NotificationCompat
import com.tiktokliverecorder.spike.s2s4.storage.MediaStoreStorage
import com.tiktokliverecorder.spike.s2s4.storage.NameSanitize
import com.tiktokliverecorder.spike.s2s4.storage.OpenedRecording
import com.tiktokliverecorder.spike.s2s4.storage.SafStorage
import java.io.BufferedOutputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Spike S2 foreground-service recorder (docs/research-android-version.md
 * §4.1, §6 S2). Writes a byte stream (synthetic by default, optional real
 * URL) from a dedicated writer thread to MediaStore or SAF (S4 paths),
 * under a persistent notification with a Stop action.
 *
 * Lifecycle rules this encodes:
 *  - startForeground() is called FIRST in onStartCommand handling (before any
 *    storage IPC on the writer thread) — startForegroundService() gives ~5s
 *    to get foreground or the system ANRs/kills the app. Exactly one FGS
 *    type mask (BuildConfig) is passed; see FgsTypes.
 *  - onTimeout(startId, type) (API 35): Android 15 gives seconds to
 *    stopSelf() for the 6h-capped dataSync/mediaProcessing types or the
 *    system throws (§4.1). We request stop + interrupt + disconnect, then
 *    force-close as a backstop after a grace period and stopSelf(startId).
 *    The method is implemented for ALL types: specialUse having no
 *    documented timeout is an INFERENCE in §4.1, not a guarantee — if the
 *    platform times it out anyway, we want the log line, not a crash.
 *  - START_NOT_STICKY: if the process is killed we do NOT auto-restart a
 *    zombie recording. (And there is deliberately no boot receiver —
 *    see AndroidManifest.xml header. Reboot-survival in S4 is about the
 *    persisted URI/metadata, not resuming a recording.)
 *  - NO WAKE_LOCK anywhere (§4.1: Doze ignores wake locks). The mechanism
 *    under test is the FGS itself + screen-off behaviour on real devices.
 *  - Finalize is idempotent and single-writer-guarded: flush/close under
 *    synchronized(out) (sources write under the same monitor), publish
 *    MediaStore IS_PENDING=0 ONLY on a clean stream close (a killed
 *    process leaves IS_PENDING=1 = visibly unfinished, mirroring the
 *    Windows "partial must not masquerade as finished" rule, §8), persist
 *    final metadata, then stopForeground+stopSelf.
 */
class RecorderService : Service() {

    private val stopRequested = AtomicBoolean(false)
    private val finalized = AtomicBoolean(false)
    private val mainHandler = Handler(Looper.getMainLooper())

    @Volatile private var writerThread: Thread? = null
    @Volatile private var activeSource: ByteSource? = null
    @Volatile private var opened: OpenedRecording? = null
    @Volatile private var bufferedOut: OutputStream? = null
    @Volatile private var mode: String = MODE_MEDIASTORE
    @Volatile private var creator: String = "spike_creator"
    @Volatile private var startedAtMs: Long = 0L
    @Volatile private var latestStartId: Int = 0
    @Volatile private var stopReason: String = "USER_STOP"
    @Volatile private var lastProgressBytes: Long = 0L
    @Volatile private var lastProgressAtMs: Long = 0L

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        createChannel()
        SpikeLog.log(this, "service", "onCreate sdk=${Build.VERSION.SDK_INT} device=${Build.MANUFACTURER} ${Build.MODEL}")
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        latestStartId = startId
        when (intent?.action) {
            ACTION_STOP -> {
                SpikeLog.log(this, "service", "ACTION_STOP via ${intent.getStringExtra(EXTRA_SOURCE) ?: "notification/ui"} startId=$startId")
                requestStop(reason = "USER_STOP")
            }
            ACTION_START, ACTION_POLL_START, null -> {
                val sourceTag = if (intent?.action == ACTION_POLL_START) "workmanager_poll" else "ui"
                startRecording(intent, startId, sourceTag)
            }
            else -> SpikeLog.log(this, "service", "unknown action=${intent.action} startId=$startId (ignored)")
        }
        // NOT_STICKY: never resurrect a recording after process death.
        return START_NOT_STICKY
    }

    /**
     * Android 15 timeout for capped FGS types (§4.1): ~6h per 24h for
     * dataSync/mediaProcessing. The system expects stopSelf() within
     * seconds. We stop the writer (interrupt + abort + force-close
     * backstop) and stopSelf(startId) from the finalize path.
     * Compiled against SDK 35; on older runtimes the system simply never
     * calls this callback.
     */
    @androidx.annotation.RequiresApi(Build.VERSION_CODES.VANILLA_ICE_CREAM)
    override fun onTimeout(startId: Int, foregroundServiceType: Int) {
        SpikeLog.log(
            this, "service",
            "onTimeout startId=$startId type=$foregroundServiceType buildConfigType=${BuildConfig.FGS_TYPE} " +
                "sdk=${Build.VERSION.SDK_INT} bytesSoFar=$lastProgressBytes — initiating TIMEOUT_STOP"
        )
        requestStop(reason = "TIMEOUT_STOP")
        // Backstop: if the writer is wedged (e.g. blocked socket read that
        // ignored disconnect), force-close the stream under the same
        // monitor the sources write under, then finalize+stopSelf(startId).
        mainHandler.postDelayed({
            if (!finalized.get()) {
                SpikeLog.log(this, "service", "onTimeout backstop: force-closing stream, stopping self startId=$startId")
                closeStreamQuietly()
                finalizeRecording(status = "TIMEOUT_STOPPED", bytes = lastProgressBytes, error = "onTimeout force-close")
                stopSelf(startId)
            }
        }, TIMEOUT_GRACE_MS)
    }

    override fun onDestroy() {
        SpikeLog.log(this, "service", "onDestroy stopReason=$stopReason bytes=$lastProgressBytes")
        requestStop(reason = if (stopReason == "TIMEOUT_STOP") "TIMEOUT_STOP" else "SERVICE_DESTROYED")
        // If we are being destroyed with no writer finishing promptly, make
        // one synchronous best-effort finalize so metadata isn't left lying.
        val t = writerThread
        if (t != null && t.isAlive) {
            try {
                t.join(WRITE_JOIN_MS)
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
            }
        }
        if (!finalized.get()) {
            finalizeRecording(status = "DESTROYED", bytes = lastProgressBytes, error = "onDestroy")
        }
        super.onDestroy()
    }

    // ------------------------------------------------------------------ start

    private fun startRecording(intent: Intent?, startId: Int, sourceTag: String) {
        if (writerThread?.isAlive == true) {
            SpikeLog.log(this, "service", "START ignored: a recording is already running (source=$sourceTag startId=$startId)")
            return
        }
        mode = intent?.getStringExtra(EXTRA_MODE) ?: SpikePrefs.lastMode(this)
        if (mode != MODE_SAF) mode = MODE_MEDIASTORE
        creator = intent?.getStringExtra(EXTRA_CREATOR)?.ifBlank { null }
            ?: SpikePrefs.lastCreator(this)
        val url = intent?.getStringExtra(EXTRA_URL).orEmpty()
        val targetMiB = (intent?.getLongExtra(EXTRA_TARGET_MIB, 20L) ?: 20L).coerceIn(1L, 8_192L)
        val fast = intent?.getBooleanExtra(EXTRA_FAST, false) ?: false

        val type = SpikeFgsType.fromBuildConfig()
        SpikeLog.log(
            this, "service",
            "START source=$sourceTag startId=$startId mode=$mode creator=${NameSanitize.creator(creator)} " +
                "url#${if (url.isBlank()) "none(synthetic)" else "present(len=${url.length}, not logged)"} " +
                "targetMiB=$targetMiB fast=$fast fgsType=${type.name} ${type.fallbackNote()} " +
                "timeoutCappedDocumented=${type.isDocumentedTimeoutCapped}"
        )

        // Foreground FIRST (5s rule), storage IPC afterwards on writer thread.
        stopRequested.set(false)
        finalized.set(false)
        stopReason = "USER_STOP"
        lastProgressBytes = 0L
        startedAtMs = System.currentTimeMillis()
        val initial = buildNotification("Starting ($mode, ${type.name})…", 0L)
        try {
            promoteToForeground(NOTIF_ID, initial, type)
        } catch (e: Exception) {
            SpikeLog.log(this, "service", "startForeground FAILED class=${e.javaClass.simpleName} msg=${e.message}")
            // Nothing sensible to write to; surface and stop.
            stopSelf(startId)
            return
        }

        val source: ByteSource = if (url.isBlank()) {
            SyntheticByteSource(targetBytes = targetMiB * 1024L * 1024L, fast = fast)
        } else {
            UrlByteSource(url)
        }
        activeSource = source

        val t = Thread({
            runRecording(source, mode, creator, url.isBlank(), targetMiB)
        }, "recorder-writer")
        writerThread = t
        t.start()
    }

    // ------------------------------------------------------------- writer run

    private fun runRecording(source: ByteSource, modeArg: String, creatorArg: String, synthetic: Boolean, targetMiB: Long) {
        var resultBytes = 0L
        var status = "ERROR"
        var error: String? = null
        try {
            val extension = if (synthetic) "bin" else "flv"
            val mime = if (synthetic) "application/octet-stream" else "video/x-flv"
            val displayName = NameSanitize.displayName(creatorArg, extension)
            val openedRec = if (modeArg == MODE_SAF) {
                SafStorage.open(this, creatorArg, displayName, mime)
            } else {
                MediaStoreStorage.open(this, creatorArg, displayName, mime)
            }
            opened = openedRec
            val out = BufferedOutputStream(openedRec.stream, 64 * 1024)
            bufferedOut = out

            // Persist URI+metadata BEFORE writing bytes: if the process is
            // killed mid-recording, S4 metadata still points at the (pending)
            // file instead of orphaning it silently.
            SpikePrefs.upsertRecord(
                this,
                SpikePrefs.SpikeRecord(
                    uri = openedRec.uri.toString(),
                    mode = modeArg,
                    creator = NameSanitize.creator(creatorArg),
                    displayName = displayName,
                    bytes = 0L,
                    status = "RECORDING",
                    startedAtMs = startedAtMs,
                )
            )
            SpikePrefs.saveLastRequest(this, modeArg, creatorArg, targetMiB)

            val result = source.copyTo(out, stopRequested) { bytes ->
                lastProgressBytes = bytes
                maybePublishProgress(bytes)
            }
            resultBytes = result.bytesWritten
            error = result.error
            status = when {
                result.error != null -> "ERROR"
                result.completedTarget -> "COMPLETED_TARGET"
                stopReason == "TIMEOUT_STOP" -> "TIMEOUT_STOPPED"
                stopRequested.get() -> "USER_STOPPED"
                else -> "STOPPED"
            }
            SpikeLog.log(
                this, "service",
                "writer done status=$status bytes=$resultBytes targetMiB=$targetMiB synthetic=$synthetic error=${result.error}"
            )
        } catch (e: Exception) {
            status = "ERROR"
            error = "${e.javaClass.simpleName}: ${e.message}"
            SpikeLog.log(this, "service", "writer FAILED class=${e.javaClass.simpleName} msg=${e.message}")
        } finally {
            if (resultBytes == 0L) resultBytes = lastProgressBytes
            finalizeRecording(status = status, bytes = resultBytes, error = error)
            stopSelf(latestStartId)
        }
    }

    /** Throttled progress: notification + metadata at most every ~5s. */
    private fun maybePublishProgress(bytes: Long) {
        val now = SystemClockCompat.nowMs()
        if (now - lastProgressAtMs < 5_000) return
        lastProgressAtMs = now
        try {
            val type = SpikeFgsType.fromBuildConfig()
            promoteToForeground(NOTIF_ID, buildNotification("Recording $creator to $mode…", bytes), type)
        } catch (e: Exception) {
            SpikeLog.log(this, "service", "progress startForeground update failed class=${e.javaClass.simpleName} msg=${e.message}")
        }
        val uri = opened?.uri?.toString() ?: return
        SpikePrefs.upsertRecord(
            this,
            SpikePrefs.SpikeRecord(
                uri = uri,
                mode = mode,
                creator = NameSanitize.creator(creator),
                displayName = opened?.displayName.orEmpty(),
                bytes = bytes,
                status = "RECORDING",
                startedAtMs = startedAtMs,
            )
        )
    }

    // --------------------------------------------------------------- finalize

    private fun requestStop(reason: String) {
        stopReason = reason
        stopRequested.set(true)
        try {
            activeSource?.requestAbort()
        } catch (_: Exception) {
        }
        writerThread?.interrupt()
        SpikeLog.log(this, "service", "stop requested reason=$reason writerAlive=${writerThread?.isAlive}")
        if (writerThread?.isAlive != true && !finalized.get()) {
            finalizeRecording(status = if (reason == "TIMEOUT_STOP") "TIMEOUT_STOPPED" else "USER_STOPPED", bytes = lastProgressBytes)
        }
    }

    private fun closeStreamQuietly() {
        val out = bufferedOut ?: return
        try {
            synchronized(out) { out.close() }
        } catch (e: Exception) {
            SpikeLog.log(this, "service", "stream close raised class=${e.javaClass.simpleName} msg=${e.message}")
        }
    }

    /**
     * Idempotent clean finalize. Publishes the MediaStore row only when the
     * stream was closed cleanly here (see class doc); SAF child documents
     * need no publish step (they are visible immediately — another reason
     * the metadata status field, not file visibility, carries the truth).
     */
    private fun finalizeRecording(status: String, bytes: Long, error: String? = null) {
        if (!finalized.compareAndSet(false, true)) return
        closeStreamQuietly()
        val rec = opened
        val durationMs = if (startedAtMs > 0) System.currentTimeMillis() - startedAtMs else 0L
        if (rec != null) {
            if (mode == MODE_MEDIASTORE && status != "ERROR") {
                MediaStoreStorage.publishComplete(this, rec.uri)
            }
            SpikePrefs.upsertRecord(
                this,
                SpikePrefs.SpikeRecord(
                    uri = rec.uri.toString(),
                    mode = mode,
                    creator = NameSanitize.creator(creator),
                    displayName = rec.displayName,
                    bytes = bytes,
                    status = status,
                    startedAtMs = startedAtMs,
                    endedAtMs = System.currentTimeMillis(),
                )
            )
        }
        SpikeLog.log(
            this, "service",
            "finalized status=$status bytes=$bytes durationMs=$durationMs mode=$mode " +
                "creator=${NameSanitize.creator(creator)} uri=${rec?.uri} error=$error stopReason=$stopReason"
        )
        try {
            stopForeground(STOP_FOREGROUND_REMOVE)
        } catch (_: Exception) {
        }
    }

    // ------------------------------------------------------------ notification

    private fun createChannel() {
        if (Build.VERSION.SDK_INT >= 26) {
            val nm = getSystemService(NotificationManager::class.java)
            val channel = NotificationChannel(
                CHANNEL_ID,
                "Recorder (spike)",
                NotificationManager.IMPORTANCE_LOW
            ).apply {
                description = "S2/S4 spike foreground recorder. Low importance: visible, silent."
                setShowBadge(false)
            }
            nm?.createNotificationChannel(channel)
        }
    }

    private fun buildNotification(text: String, bytes: Long): Notification {
        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val contentPI = PendingIntent.getActivity(
            this, 0, openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val stopIntent = Intent(this, RecorderService::class.java).apply {
            action = ACTION_STOP
            putExtra(EXTRA_SOURCE, "notification_stop_action")
        }
        val stopPI = PendingIntent.getService(
            this, 1, stopIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val sizeText = if (bytes > 0) " • $bytes bytes" else ""
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_media_play)
            .setContentTitle("S2/S4 spike recording")
            .setContentText("$text$sizeText")
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setContentIntent(contentPI)
            .addAction(android.R.drawable.ic_menu_close_clear_cancel, "Stop", stopPI)
            .build()
    }

    private object SystemClockCompat {
        // Indirection kept tiny: wall clock for throttling is fine here.
        fun nowMs(): Long = System.currentTimeMillis()
    }

    companion object {
        const val CHANNEL_ID = "recorder_spike"
        const val NOTIF_ID = 1001

        const val ACTION_START = "com.tiktokliverecorder.spike.s2s4.START"
        const val ACTION_POLL_START = "com.tiktokliverecorder.spike.s2s4.POLL_START"
        const val ACTION_STOP = "com.tiktokliverecorder.spike.s2s4.STOP"

        const val EXTRA_MODE = "mode" // MEDIASTORE | SAF
        const val EXTRA_CREATOR = "creator"
        const val EXTRA_URL = "url"
        const val EXTRA_TARGET_MIB = "target_mib"
        const val EXTRA_FAST = "fast"
        const val EXTRA_SOURCE = "source"

        const val MODE_MEDIASTORE = "MEDIASTORE"
        const val MODE_SAF = "SAF"

        private const val TIMEOUT_GRACE_MS = 3_000L
        private const val WRITE_JOIN_MS = 2_000L

        fun startIntent(context: android.content.Context, mode: String, creator: String, url: String, targetMiB: Long, fast: Boolean): Intent =
            Intent(context, RecorderService::class.java).apply {
                action = ACTION_START
                putExtra(EXTRA_MODE, mode)
                putExtra(EXTRA_CREATOR, creator)
                putExtra(EXTRA_URL, url)
                putExtra(EXTRA_TARGET_MIB, targetMiB)
                putExtra(EXTRA_FAST, fast)
                putExtra(EXTRA_SOURCE, "ui")
            }

        fun stopIntent(context: android.content.Context, source: String): Intent =
            Intent(context, RecorderService::class.java).apply {
                action = ACTION_STOP
                putExtra(EXTRA_SOURCE, source)
            }

        /** Used by PollWorker: synthetic only, small target, persisted mode/creator. */
        fun pollStartIntent(context: android.content.Context): Intent =
            Intent(context, RecorderService::class.java).apply {
                action = ACTION_POLL_START
                putExtra(EXTRA_MODE, SpikePrefs.lastMode(context))
                putExtra(EXTRA_CREATOR, SpikePrefs.lastCreator(context))
                putExtra(EXTRA_URL, "")
                putExtra(EXTRA_TARGET_MIB, SpikePrefs.lastTargetMiB(context).coerceIn(1L, 50L))
                putExtra(EXTRA_FAST, false)
                putExtra(EXTRA_SOURCE, "workmanager_poll")
            }

        fun uriOf(record: SpikePrefs.SpikeRecord): Uri = Uri.parse(record.uri)
    }
}
