package com.tiktokliverecorder.spike.s2s4

import android.content.Context
import android.os.Build
import androidx.core.content.ContextCompat
import androidx.work.Data
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import java.util.concurrent.TimeUnit

/**
 * S2 WorkManager probe (§4.1, §6 S2): "Include a WorkManager-poll ->
 * auto-start attempt to learn exactly where Android 12+ background-start
 * restrictions bite."
 *
 * What the platform does (all §4.1 CONFIRMED):
 *  - Android 12+ (targeting API 31+): apps generally cannot start a
 *    foreground service from the background except listed exemptions.
 *    Periodic WorkManager work is NOT one of fit-for-purpose exemptions
 *    for this probe; the docs point at expedited work / exact alarms for
 *    user-requested time-sensitive starts. We deliberately do NOT use
 *    expedited work here: expedited has standby-bucket quotas (minutes
 *    scale, §4.1) and — enqueued from a foreground UI — its FGS start can
 *    succeed by foreground-adjacent exemptions, which would hide the nil
 *    restriction this spike must observe. Normal periodic/one-time work
 *    is the honest probe: expected outcome from background is
 *    ForegroundServiceStartNotAllowedException (API 31+) or a platform
 *    deferral. On API < 31 or while the app is still foreground-ish, the
 *    start may be ACCEPTED — that difference across API levels is data.
 *  - Doze: JobScheduler does not run in Doze and WorkManager uses
 *    JobScheduler internally, so these probes simply don't run while the
 *    device is in deep Doze (§4.1). Absence of a log line during forced
 *    Doze is itself the finding (timestamp it in the soak notes).
 *  - App Standby Buckets ration jobs/alarms by recency (§4.1): periodic
 *    work has a practical 15-minute floor (used below), and a Restricted
 *    bucket app (Android 13+, forceable after 8 days idle) gets ~one
 *    10-minute job batch/day. The Windows "~60-90s poll forever" model
 *    does not transfer (§4.1 design consequence).
 *  - Exact-alarm polling is not a workaround: SCHEDULE_EXACT_ALARM is
 *    denied by default for new installs targeting 13+ on Android 14+
 *    devices (§4.1). This probe does not request it.
 *
 * The worker NEVER returns failure for a denied start: denial is the
 * measurement. Outcome (class + message + SDK + process state hints) is
 * written to SpikeLog and returned in OutputData for the UI to display.
 * If a start IS accepted, the service runs a small synthetic recording
 * (saved mode/creator, clamped target, no URL — see SpikePrefs) so a
 * "successful" probe can't surprise-fill the disk.
 */
class PollWorker(context: Context, params: WorkerParameters) : Worker(context, params) {

    override fun doWork(): Result {
        val ctx = applicationContext
        val sdk = Build.VERSION.SDK_INT
        val startedMs = System.currentTimeMillis()
        var outcome: String
        try {
            val intent = RecorderService.pollStartIntent(ctx)
            ContextCompat.startForegroundService(ctx, intent)
            outcome = "START_ACCEPTED sdk=$sdk (Android 12+ background-FGS restriction did not bite in this " +
                "instance — check whether the app was still foreground/visible at execution; see service log)"
        } catch (e: Exception) {
            // ForegroundServiceStartNotAllowedException (API 31+) is an
            // IllegalStateException subclass; referenced only via its
            // runtime class name so this catch path is safe < API 31.
            outcome = "START_DENIED_OR_FAILED sdk=$sdk class=${e.javaClass.name} msg=${e.message}"
        }
        val elapsed = System.currentTimeMillis() - startedMs
        SpikeLog.log(ctx, "pollworker", "outcome=$outcome elapsedMs=$elapsed attempt=${runAttemptCount}")
        val data = Data.Builder()
            .putString(KEY_OUTCOME, outcome)
            .putLong(KEY_ELAPSED_MS, elapsed)
            .putInt(KEY_SDK, sdk)
            .build()
        return Result.success(data)
    }

    companion object {
        const val KEY_OUTCOME = "outcome"
        const val KEY_ELAPSED_MS = "elapsed_ms"
        const val KEY_SDK = "sdk"
        const val UNIQUE_NAME = "s2-poll-probe"

        fun enqueueOneTime(context: Context) {
            val req = OneTimeWorkRequestBuilder<PollWorker>().build()
            WorkManager.getInstance(context).enqueue(req)
            SpikeLog.log(context, "pollworker", "enqueued ONE-TIME probe id=${req.id} — now background/lock the phone to make it a background attempt")
        }

        fun enqueuePeriodic(context: Context) {
            // 15 minutes is WorkManager's periodic floor — also our honesty floor (§4.1).
            val req = PeriodicWorkRequestBuilder<PollWorker>(15, TimeUnit.MINUTES).build()
            WorkManager.getInstance(context)
                .enqueueUniquePeriodicWork(UNIQUE_NAME, ExistingPeriodicWorkPolicy.KEEP, req)
            SpikeLog.log(context, "pollworker", "enqueued PERIODIC 15min probe (KEEP if already scheduled) id=${req.id}")
        }
    }
}
