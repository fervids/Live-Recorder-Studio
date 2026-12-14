package com.tiktokliverecorder.spike.s2s4

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.view.ViewGroup
import android.widget.Button
import android.widget.CheckBox
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.RadioButton
import android.widget.TextView
import androidx.core.content.ContextCompat
import androidx.work.WorkInfo
import androidx.work.WorkManager
import com.tiktokliverecorder.spike.s2s4.storage.MediaStoreStorage
import com.tiktokliverecorder.spike.s2s4.storage.SafStorage
import java.util.concurrent.Executors

/**
 * Spike UI (plain Views, platform Activity — deliberately no Compose and no
 * AppCompat to keep the compile surface tiny). Ugly is fine; the service and
 * storage paths are the deliverable.
 *
 * Flows implemented here:
 *  - POST_NOTIFICATIONS runtime request on Android 13+ (§4.1), with denial
 *    logged (service may still start; its notification just won't post).
 *  - SAF ACTION_OPEN_DOCUMENT_TREE + takePersistableUriPermission(read|write)
 *    persisted to SpikePrefs (§4.2, §6 S4). Android 11+ picker restrictions
 *    (no root/Downloads/Android-data grants, §4.2) are enforced by the
 *    system picker; a SecurityException from takePersistable is logged.
 *  - START via ContextCompat.startForegroundService from the foreground UI
 *    (the one path Android 12+ allows, §4.1); failure class+message logged.
 *  - STOP via explicit service intent (graceful finalize in RecorderService).
 *  - WorkManager one-time / periodic (15 min) poll probes (PollWorker).
 *  - Recordings list from persisted metadata; Delete routes by the mode the
 *    file was written with (MediaStore owner-delete / SAF document delete),
 *    then removes the metadata row.
 * All disk/provider work runs on a single-thread io executor; the UI thread
 * only paints results.
 */
class MainActivity : Activity() {

    private val io = Executors.newSingleThreadExecutor()

    private lateinit var statusText: TextView
    private lateinit var logText: TextView
    private lateinit var recordsContainer: LinearLayout
    private lateinit var creatorInput: EditText
    private lateinit var urlInput: EditText
    private lateinit var targetMiBInput: EditText
    private lateinit var fastCheckBox: CheckBox
    private lateinit var radioMediaStore: RadioButton
    private lateinit var radioSaf: RadioButton

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
        bindViews()
        wireButtons()
        requestNotificationsIfNeeded()
        SpikeLog.log(
            this, "ui",
            "MainActivity onCreate sdk=${Build.VERSION.SDK_INT} fgsType=${BuildConfig.FGS_TYPE} " +
                "saf=${SafStorage.persistedTreeStatus(this)}"
        )
        refreshAll()
    }

    override fun onResume() {
        super.onResume()
        refreshAll()
    }

    override fun onDestroy() {
        io.shutdownNow()
        super.onDestroy()
    }

    // --------------------------------------------------------------- bindings

    private fun bindViews() {
        statusText = findViewById(R.id.statusText)
        logText = findViewById(R.id.logText)
        recordsContainer = findViewById(R.id.recordsContainer)
        creatorInput = findViewById(R.id.creatorInput)
        urlInput = findViewById(R.id.urlInput)
        targetMiBInput = findViewById(R.id.targetMiBInput)
        fastCheckBox = findViewById(R.id.fastCheckBox)
        radioMediaStore = findViewById(R.id.radioMediaStore)
        radioSaf = findViewById(R.id.radioSaf)
    }

    private fun wireButtons() {
        findViewById<Button>(R.id.pickSafButton).setOnClickListener { pickSafTree() }
        findViewById<Button>(R.id.notifButton).setOnClickListener { requestNotificationsIfNeeded(force = true) }
        findViewById<Button>(R.id.startButton).setOnClickListener { startRecording() }
        findViewById<Button>(R.id.stopButton).setOnClickListener { stopRecording() }
        findViewById<Button>(R.id.pollOnceButton).setOnClickListener {
            PollWorker.enqueueOneTime(this)
            refreshAll()
        }
        findViewById<Button>(R.id.pollPeriodicButton).setOnClickListener {
            PollWorker.enqueuePeriodic(this)
            refreshAll()
        }
        findViewById<Button>(R.id.refreshButton).setOnClickListener { refreshAll() }
    }

    // ------------------------------------------------------------ permissions

    private fun requestNotificationsIfNeeded(force: Boolean = false) {
        if (Build.VERSION.SDK_INT < 33) {
            SpikeLog.log(this, "ui", "POST_NOTIFICATIONS: not a runtime permission below API 33 (sdk=${Build.VERSION.SDK_INT})")
            return
        }
        val granted = checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
        if (granted && !force) return
        // §4.1 CONFIRMED: dangerous runtime permission on 13+. Non-exempt for
        // posting, but the FGS may still start without it — so denial is a
        // logged warning here, not a hard block on START (spike honesty:
        // we want to observe both worlds, labelled).
        requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQ_NOTIFICATIONS)
        SpikeLog.log(this, "ui", "requested POST_NOTIFICATIONS (force=$force wasGranted=$granted)")
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_NOTIFICATIONS) {
            val granted = grantResults.isNotEmpty() && grantResults[0] == PackageManager.PERMISSION_GRANTED
            SpikeLog.log(
                this, "ui",
                "POST_NOTIFICATIONS result granted=$granted rationale=" +
                    "${shouldShowRequestPermissionRationale(Manifest.permission.POST_NOTIFICATIONS)} " +
                    "(denied does not block FGS start; notification posting is what is lost, §4.1)"
            )
            refreshAll()
        }
    }

    // -------------------------------------------------------------------- SAF

    private fun pickSafTree() {
        // §4.2: ACTION_OPEN_DOCUMENT_TREE is the user-chosen-folder mechanism.
        // Request read+write+persistable+prefix up front; the system picker
        // grants the subset the user/provider allows (11+ restrictions are
        // enforced by the picker itself, §4.2). Manual intent (not the
        // ActivityResult contract) so we can log the returned flags and take
        // exactly the persistable subset on a plain platform Activity.
        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT_TREE).apply {
            addFlags(
                Intent.FLAG_GRANT_READ_URI_PERMISSION or
                    Intent.FLAG_GRANT_WRITE_URI_PERMISSION or
                    Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION or
                    Intent.FLAG_GRANT_PREFIX_URI_PERMISSION
            )
        }
        try {
            startActivityForResult(intent, REQ_TREE)
        } catch (e: Exception) {
            SpikeLog.log(this, "ui", "OPEN_DOCUMENT_TREE launch failed class=${e.javaClass.simpleName} msg=${e.message}")
            statusText.text = "SAF picker failed to launch: ${e.message}"
        }
    }

    @Deprecated("spike: plain Activity result handling")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode != REQ_TREE) return
        val uri: Uri? = data?.data
        if (resultCode != RESULT_OK || uri == null) {
            SpikeLog.log(this, "ui", "SAF pick cancelled/no-uri resultCode=$resultCode")
            return
        }
        val flags = data.flags
        val persistMask = flags and (
            Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
            )
        io.execute {
            try {
                contentResolver.takePersistableUriPermission(uri, persistMask)
                SpikePrefs.saveTreeUri(this, uri) // this = activity; io thread, commit() inside
                SpikeLog.log(
                    this, "ui",
                    "SAF tree persisted uri=$uri flags=0x${flags.toString(16)} persistMask=0x${persistMask.toString(16)} " +
                        "status=${SafStorage.persistedTreeStatus(this)}"
                )
            } catch (e: Exception) {
                SpikeLog.log(
                    this, "ui",
                    "takePersistableUriPermission FAILED class=${e.javaClass.simpleName} msg=${e.message} uri=$uri " +
                        "flags=0x${flags.toString(16)} (provider may have granted read-only; SAF writes will fail loudly in service)"
                )
            }
            refreshAll()
        }
    }

    // -------------------------------------------------------------- start/stop

    private fun selectedMode(): String =
        if (radioSaf.isChecked) RecorderService.MODE_SAF else RecorderService.MODE_MEDIASTORE

    private fun startRecording() {
        val mode = selectedMode()
        if (mode == RecorderService.MODE_SAF && SpikePrefs.treeUri(this) == null) {
            statusText.text = "SAF selected but no folder picked yet — tap 'Pick SAF folder' first."
            SpikeLog.log(this, "ui", "START blocked in UI: SAF mode with no persisted tree")
            return
        }
        val creator = creatorInput.text.toString().ifBlank { "spike_creator" }
        val url = urlInput.text.toString().trim()
        val targetMiB = targetMiBInput.text.toString().toLongOrNull()?.coerceIn(1L, 8_192L) ?: 20L
        val intent = RecorderService.startIntent(this, mode, creator, url, targetMiB, fastCheckBox.isChecked)
        try {
            ContextCompat.startForegroundService(this, intent)
            SpikeLog.log(this, "ui", "startForegroundService accepted mode=$mode creator=$creator targetMiB=$targetMiB urlPresent=${url.isNotEmpty()} fgsType=${BuildConfig.FGS_TYPE}")
            statusText.text = "Start accepted — watch notification + log. Screen off now for the S2 soak part."
        } catch (e: Exception) {
            SpikeLog.log(this, "ui", "startForegroundService FAILED class=${e.javaClass.name} msg=${e.message}")
            statusText.text = "Start FAILED ${e.javaClass.simpleName}: ${e.message} (see log)"
        }
        io.execute { refreshAll() }
    }

    private fun stopRecording() {
        try {
            startService(RecorderService.stopIntent(this, "ui_stop_button"))
            SpikeLog.log(this, "ui", "ACTION_STOP sent via startService (app is foreground; service finalizes async)")
        } catch (e: Exception) {
            SpikeLog.log(this, "ui", "ACTION_STOP send FAILED class=${e.javaClass.simpleName} msg=${e.message}")
        }
        io.execute { refreshAll() }
    }

    // --------------------------------------------------------------- refresh

    private fun refreshAll() {
        io.execute {
            val records = SpikePrefs.records(this)
            val safStatus = SafStorage.persistedTreeStatus(this)
            val notifGranted = if (Build.VERSION.SDK_INT >= 33) {
                checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
            } else {
                true
            }
            val workerLine = latestWorkerLine()
            val logTail = SpikeLog.readTail(this, 120)
            runOnUiThread {
                statusText.text = buildString {
                    append("sdk=${Build.VERSION.SDK_INT} device=${Build.MANUFACTURER} ${Build.MODEL}\n")
                    append("FGS type (BuildConfig): ${BuildConfig.FGS_TYPE}  notificationsGranted=$notifGranted\n")
                    append("SAF: $safStatus\n")
                    append("Records: ${records.size}  •  $workerLine")
                }
                populateRecords(records)
                logText.text = logTail
            }
        }
    }

    private fun latestWorkerLine(): String {
        return try {
            val infos = WorkManager.getInstance(this)
                .getWorkInfosByTag(PollWorker::class.java.name)
                .get()
            if (infos.isEmpty()) {
                val unique = WorkManager.getInstance(this)
                    .getWorkInfosForUniqueWork(PollWorker.UNIQUE_NAME)
                    .get()
                if (unique.isEmpty()) "worker: none enqueued yet"
                else workerSummary(unique)
            } else {
                workerSummary(infos)
            }
        } catch (e: Exception) {
            "worker: query failed ${e.javaClass.simpleName}: ${e.message}"
        }
    }

    private fun workerSummary(infos: List<WorkInfo>): String =
        infos.take(3).joinToString(" | ") { wi ->
            val outcome = wi.outputData.getString(PollWorker.KEY_OUTCOME) ?: "(no outcome yet)"
            "worker ${wi.state} $outcome"
        }

    private fun populateRecords(records: List<SpikePrefs.SpikeRecord>) {
        recordsContainer.removeAllViews()
        if (records.isEmpty()) {
            val empty = TextView(this).apply { text = "(none yet — start a recording)" }
            recordsContainer.addView(empty)
            return
        }
        records.forEach { rec ->
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                )
            }
            val label = TextView(this).apply {
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                text = "${rec.mode} ${rec.displayName}\n${rec.status} • ${rec.bytes} bytes • ${rec.creator}\n${rec.uri}"
                textSize = 12f
            }
            val deleteBtn = Button(this).apply {
                text = "Delete"
                setOnClickListener { deleteRecord(rec) }
            }
            row.addView(label)
            row.addView(deleteBtn)
            recordsContainer.addView(row)
        }
    }

    private fun deleteRecord(rec: SpikePrefs.SpikeRecord) {
        io.execute {
            val uri = Uri.parse(rec.uri)
            var deleted = false
            var detail = ""
            try {
                if (rec.mode == RecorderService.MODE_SAF) {
                    deleted = SafStorage.delete(this, uri)
                    detail = "safDelete=$deleted"
                } else {
                    val rows = MediaStoreStorage.delete(this, uri)
                    deleted = rows > 0
                    detail = "mediaStoreRows=$rows"
                }
            } catch (e: Exception) {
                detail = "exception ${e.javaClass.simpleName}: ${e.message}"
            }
            SpikeLog.log(this, "ui", "delete requested mode=${rec.mode} uri=${rec.uri} detail=$detail")
            if (deleted) {
                SpikePrefs.removeRecord(this, rec.uri)
            } else {
                // Keep the row but mark it in the log: S4 evidence includes
                // "delete failed loudly", silent row removal would hide it.
                SpikeLog.log(this, "ui", "WARNING delete did not confirm removal; metadata row KEPT for inspection uri=${rec.uri}")
            }
            refreshAll()
        }
    }

    companion object {
        private const val REQ_NOTIFICATIONS = 1001
        private const val REQ_TREE = 1002
    }
}
