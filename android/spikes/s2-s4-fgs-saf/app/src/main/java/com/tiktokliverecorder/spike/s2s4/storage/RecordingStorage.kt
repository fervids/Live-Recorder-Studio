package com.tiktokliverecorder.spike.s2s4.storage

import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import androidx.documentfile.provider.DocumentFile
import com.tiktokliverecorder.spike.s2s4.SpikeLog
import com.tiktokliverecorder.spike.s2s4.SpikePrefs
import java.io.IOException
import java.io.OutputStream
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * S4 storage paths (§4.2, §6 S4). Two interchangeable writers behind one
 * shape — open a stream, stream bytes to it, publish, delete by Uri:
 *
 *  (a) [MediaStoreStorage]: no-permission own-media path. On Android 10+
 *      an app can write media it STRUCTURES via MediaStore without any
 *      storage permission (§4.2 CONFIRMED). Target: Movies/
 *      TikTokLiveRecorder/<creator>/ (the plan's app-owned default, §6 S4
 *      fail fallback). IS_PENDING=1 hides the partial file from other
 *      apps while recording; cleared on clean finalize. An owner can
 *      delete its own rows with no permission.
 *
 *  (b) [SafStorage]: user-chosen folder via ACTION_OPEN_DOCUMENT_TREE
 *      (§4.2 CONFIRMED mechanism; 11+ restrictions nil root/, Downloads/,
 *      Android/data grants — the system picker enforces, takePersistable
 *      failure is logged). Per-creator subfolder = SAF child document.
 *      Writes go through ContentResolver streams; the tree URI permission
 *      is persisted (takePersistableUriPermission in MainActivity) so it
 *      survives reboot/process death, and SpikePrefs holds Uri+metadata.
 *
 * NEVER declared: WRITE_EXTERNAL_STORAGE (no effect targeting 11+, §4.2),
 * READ_MEDIA_* (we only ever touch files we created / grants we hold).
 *
 * DEVICE-VERIFY CAVEAT (spike honesty): the MediaStore rows here use
 * MediaStore.Video with application/octet-stream (*.bin, synthetic) or
 * video/x-flv (*.flv, URL copy). Whether every API 29/31/33/35 build
 * accepts those MIME types in the Video collection — vs requiring the
 * Downloads collection — is a runtime question this spike exists to
 * answer (§6 S4 pass = both paths work on those images). The collection
 * is one constant below; if a device rejects the insert, that IS a
 * spike finding, not a reason to silently switch strategies unlogged.
 * Everything here is called from the service writer thread: DocumentFile
 * and ContentResolver calls do provider IPC and must never run on main.
 */
data class OpenedRecording(
    val uri: Uri,
    val stream: OutputStream,
    val displayName: String,
)

object NameSanitize {
    /** Creator names become folder/file path segments on BOTH paths: keep them boring. */
    fun creator(raw: String): String {
        val cleaned = raw.trim().replace(Regex("[^A-Za-z0-9._-]"), "_").trim('.', '_', '-')
        val truncated = cleaned.take(40)
        return truncated.ifBlank { "unknown_creator" }
    }

    fun displayName(creatorRaw: String, extension: String): String {
        val ts = SimpleDateFormat("yyyyMMdd_HHmmss", Locale.US).format(Date())
        val ext = extension.trim().trim('.').ifBlank { "bin" }
        return "spike_${ts}_${creator(creatorRaw)}.$ext"
    }
}

object MediaStoreStorage {
    // Movies/TikTokLiveRecorder/<creator>/ under EXTERNAL movies collection.
    private fun relativePath(creatorRaw: String): String =
        "${Environment.DIRECTORY_MOVIES}/TikTokLiveRecorder/${NameSanitize.creator(creatorRaw)}/"

    fun open(context: Context, creatorRaw: String, displayName: String, mimeType: String): OpenedRecording {
        // minSdk is 29 so RELATIVE_PATH/IS_PENDING always exist; the guard is
        // documentary (plan S4 matrix starts at API 29, §6).
        if (Build.VERSION.SDK_INT < 29) {
            throw IOException("MediaStore path requires API 29+ (RELATIVE_PATH); got ${Build.VERSION.SDK_INT}")
        }
        val values = ContentValues().apply {
            put(MediaStore.Video.Media.DISPLAY_NAME, displayName)
            put(MediaStore.Video.Media.MIME_TYPE, mimeType)
            put(MediaStore.Video.Media.RELATIVE_PATH, relativePath(creatorRaw))
            put(MediaStore.Video.Media.IS_PENDING, 1)
        }
        val collection = MediaStore.Video.Media.EXTERNAL_CONTENT_URI
        val uri = context.contentResolver.insert(collection, values)
            ?: throw IOException("MediaStore insert returned null (collection=$collection mime=$mimeType)")
        val stream = try {
            context.contentResolver.openOutputStream(uri, "w")
                ?: throw IOException("openOutputStream returned null for $uri")
        } catch (e: Exception) {
            // Don't leave a zombie pending row behind a failed open.
            try {
                context.contentResolver.delete(uri, null, null)
            } catch (_: Exception) {
            }
            throw e
        }
        SpikeLog.log(context, "storage", "MediaStore opened uri=$uri path=${relativePath(creatorRaw)}$displayName mime=$mimeType")
        return OpenedRecording(uri, stream, displayName)
    }

    /** Clean finalize: publish the file (clears IS_PENDING). Best-effort + logged. */
    fun publishComplete(context: Context, uri: Uri) {
        try {
            val values = ContentValues().apply { put(MediaStore.Video.Media.IS_PENDING, 0) }
            val n = context.contentResolver.update(uri, values, null, null)
            SpikeLog.log(context, "storage", "MediaStore publish IS_PENDING=0 rowsUpdated=$n uri=$uri")
        } catch (e: Exception) {
            SpikeLog.log(context, "storage", "MediaStore publish FAILED class=${e.javaClass.simpleName} msg=${e.message} uri=$uri")
        }
    }

    /** Owner delete: no permission needed for own rows (§4.2). Returns rows deleted. */
    fun delete(context: Context, uri: Uri): Int =
        context.contentResolver.delete(uri, null, null)
}

object SafStorage {
    /**
     * Open (creating if needed) <tree>/<creator>/<displayName> and return a
     * write stream. Throws IOException with a loggable reason on: missing
     * persisted tree, revoked grant, non-writable root, subfolder/file
     * creation refused by the provider. All grow the spike-log evidence.
     */
    fun open(context: Context, creatorRaw: String, displayName: String, mimeType: String): OpenedRecording {
        val treeUri = SpikePrefs.treeUri(context)
            ?: throw IOException("No SAF tree picked/persisted yet — use 'Pick SAF folder' first")
        val root = DocumentFile.fromTreeUri(context, treeUri)
            ?: throw IOException("DocumentFile.fromTreeUri returned null for persisted tree")
        if (!root.isDirectory) throw IOException("Persisted SAF tree is not a directory: $treeUri")
        if (!root.canWrite()) {
            SpikeLog.log(context, "storage", "WARNING persisted SAF tree reports canWrite=false (grant read-only or revoked?) uri=$treeUri")
        }
        val creator = NameSanitize.creator(creatorRaw)
        val creatorDir = root.findFile(creator)?.takeIf { it.isDirectory }
            ?: root.createDirectory(creator)
            ?: throw IOException("createDirectory('$creator') failed under $treeUri (write grant missing?)")
        val child = creatorDir.createFile(mimeType, displayName)
            ?: throw IOException("createFile('$displayName') failed in subfolder '$creator'")
        val stream = context.contentResolver.openOutputStream(child.uri, "w")
            ?: throw IOException("openOutputStream returned null for SAF child ${child.uri}")
        SpikeLog.log(
            context, "storage",
            "SAF opened uri=${child.uri} path=$creator/$displayName mime=$mimeType"
        )
        return OpenedRecording(child.uri, stream, displayName)
    }

    fun delete(context: Context, uri: Uri): Boolean {
        val doc = DocumentFile.fromSingleUri(context, uri)
        if (doc != null && doc.delete()) return true
        val rows = context.contentResolver.delete(uri, null, null)
        SpikeLog.log(context, "storage", "SAF delete fallback resolver rows=$rows uri=$uri")
        return rows > 0
    }

    /** Is the persisted tree grant still held? (Reboot/process-death check, S4.) */
    fun persistedTreeStatus(context: Context): String {
        val treeUri = SpikePrefs.treeUri(context) ?: return "no SAF tree persisted yet"
        val persisted = context.contentResolver.persistedUriPermissions
            .any { it.uri == treeUri }
        val doc = DocumentFile.fromTreeUri(context, treeUri)
        return "tree=$treeUri grantPersisted=$persisted readable=${doc?.canRead()} writable=${doc?.canWrite()}"
    }
}
