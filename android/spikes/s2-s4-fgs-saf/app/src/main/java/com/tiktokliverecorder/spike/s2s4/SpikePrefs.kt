package com.tiktokliverecorder.spike.s2s4

import android.content.Context
import android.content.SharedPreferences
import android.net.Uri
import org.json.JSONArray
import org.json.JSONObject

/**
 * Persisted spike state: SAF tree URI + recording metadata (URI, mode,
 * creator, display name, bytes, status, timestamps).
 *
 * §4.2 / §5 design consequence: SAF files are addressed by content:// Uri,
 * not paths, so Uri<->metadata must live in durable storage. SharedPreferences
 * (MODE_PRIVATE, file in the app sandbox) survives PROCESS DEATH and REBOOT
 * and an update-reinstall with the same signing key — exactly the S4
 * criteria ("URI->metadata survives process death", "survive reboot +
 * reinstall-update", §6 S4). It does NOT survive uninstall (nothing does,
 * short of the SAF grant itself, which also dies on uninstall).
 *
 * Deliberately NOT DataStore here: one less dependency/version to fight in a
 * compile-constrained spike; the production plan (§5) puts this in Room +
 * DataStore behind the same shape. commit() (not apply()) is used for the
 * tree URI and records because the S4 test is "kill the process, come back,
 * metadata still there" — apply()'s async disk write is the wrong guarantee
 * to rely on when we are about to simulate process death. Callers must be
 * off the main thread (commit() does disk I/O); the service writer thread
 * and the activity's io executor own all calls except the tiny reads.
 *
 * Signed/stream URLs are NEVER persisted here: a poll-probe start must not
 * resurrect a stale signed CDN URL after reboot. PollWorker therefore
 * always runs synthetic mode from lastMode/lastCreator only.
 */
object SpikePrefs {
    private const val PREFS_NAME = "s2s4_spike"
    private const val KEY_TREE_URI = "tree_uri"
    private const val KEY_RECORDS_JSON = "records_json"
    private const val KEY_LAST_MODE = "last_mode"
    private const val KEY_LAST_CREATOR = "last_creator"
    private const val KEY_LAST_TARGET_MIB = "last_target_mib"
    private const val MAX_RECORDS = 50

    data class SpikeRecord(
        val uri: String,
        val mode: String, // "MEDIASTORE" or "SAF"
        val creator: String,
        val displayName: String,
        val bytes: Long,
        val status: String, // RECORDING, COMPLETED_TARGET, USER_STOPPED, TIMEOUT_STOPPED, ERROR, ...
        val startedAtMs: Long,
        val endedAtMs: Long = 0L,
    ) {
        fun toJson(): JSONObject = JSONObject()
            .put("uri", uri)
            .put("mode", mode)
            .put("creator", creator)
            .put("displayName", displayName)
            .put("bytes", bytes)
            .put("status", status)
            .put("startedAtMs", startedAtMs)
            .put("endedAtMs", endedAtMs)

        companion object {
            fun fromJson(o: JSONObject): SpikeRecord = SpikeRecord(
                uri = o.optString("uri"),
                mode = o.optString("mode", "MEDIASTORE"),
                creator = o.optString("creator"),
                displayName = o.optString("displayName"),
                bytes = o.optLong("bytes", 0L),
                status = o.optString("status"),
                startedAtMs = o.optLong("startedAtMs", 0L),
                endedAtMs = o.optLong("endedAtMs", 0L),
            )
        }
    }

    private fun prefs(context: Context): SharedPreferences =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun saveTreeUri(context: Context, uri: Uri) {
        val ok = prefs(context).edit().putString(KEY_TREE_URI, uri.toString()).commit()
        SpikeLog.log(context, "prefs", "saved SAF tree uri commit=$ok uri=$uri")
    }

    fun treeUri(context: Context): Uri? =
        prefs(context).getString(KEY_TREE_URI, null)?.let { Uri.parse(it) }

    fun saveLastRequest(context: Context, mode: String, creator: String, targetMiB: Long) {
        prefs(context).edit()
            .putString(KEY_LAST_MODE, mode)
            .putString(KEY_LAST_CREATOR, creator)
            .putLong(KEY_LAST_TARGET_MIB, targetMiB)
            .commit()
    }

    fun lastMode(context: Context): String = prefs(context).getString(KEY_LAST_MODE, "MEDIASTORE") ?: "MEDIASTORE"
    fun lastCreator(context: Context): String = prefs(context).getString(KEY_LAST_CREATOR, "spike_creator") ?: "spike_creator"
    fun lastTargetMiB(context: Context): Long = prefs(context).getLong(KEY_LAST_TARGET_MIB, 5L)

    fun records(context: Context): List<SpikeRecord> {
        val raw = prefs(context).getString(KEY_RECORDS_JSON, null) ?: return emptyList()
        return try {
            val arr = JSONArray(raw)
            (0 until arr.length()).map { SpikeRecord.fromJson(arr.getJSONObject(it)) }
                .filter { it.uri.isNotBlank() }
        } catch (e: Exception) {
            SpikeLog.log(context, "prefs", "records JSON parse failed: ${e.message}")
            emptyList()
        }
    }

    /** Insert-or-replace by uri, newest first. Synchronous commit (see class doc). */
    fun upsertRecord(context: Context, record: SpikeRecord) {
        val existing = records(context).filter { it.uri != record.uri }
        val merged = (listOf(record) + existing).take(MAX_RECORDS)
        val arr = JSONArray()
        merged.forEach { arr.put(it.toJson()) }
        val ok = prefs(context).edit().putString(KEY_RECORDS_JSON, arr.toString()).commit()
        if (!ok) SpikeLog.log(context, "prefs", "WARNING records commit returned false for ${record.uri}")
    }

    fun removeRecord(context: Context, uri: String) {
        val merged = records(context).filter { it.uri != uri }
        val arr = JSONArray()
        merged.forEach { arr.put(it.toJson()) }
        prefs(context).edit().putString(KEY_RECORDS_JSON, arr.toString()).commit()
    }
}
