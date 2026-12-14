package com.tiktokliverecorder.spike.s2s4

import android.app.Service
import android.content.pm.ServiceInfo
import android.os.Build

/**
 * Candidate foreground-service types for Spike S2, in the plan's trial order
 * (§6 S2): specialUse first, then dataSync / mediaProcessing. Selected at
 * BUILD time via BuildConfig.FGS_TYPE (-PfgsType=..., default specialUse);
 * the manifest declares all three types on the one service, and exactly one
 * mask is passed to startForeground() per run (§4.1: apps targeting API 34+
 * must declare a type per service plus the matching FOREGROUND_SERVICE_*
 * permission or startForeground() throws).
 *
 * Facts this encodes (§4.1, developer.android.com):
 *  - Android 15 caps dataSync and the new mediaProcessing at 6 hours per
 *    24 h (shared across services of that type; timer resets when the user
 *    foregrounds the app; onTimeout() then gives seconds to stopSelf()).
 *    mediaProcessing is "performing time-consuming operations on media
 *    assets, like converting media to different formats" — a transcoding
 *    type, not an indefinite recorder.
 *  - specialUse covers valid use cases no other type covers and requires
 *    the PROPERTY_SPECIAL_USE_FGS_SUBTYPE manifest justification (present
 *    in AndroidManifest.xml). INFERENCE (§4.1): a user-initiated continuous
 *    recorder is that kind of case — but whether it survives >6h on
 *    Android 15/16 is UNVERIFIED. That is S2's whole question.
 */
enum class SpikeFgsType {
    SPECIAL_USE,
    DATA_SYNC,
    MEDIA_PROCESSING;

    /**
     * True for the types Android 15 documents a 6h/24h timeout for. The
     * service handles onTimeout() for every type anyway (see RecorderService),
     * because "not documented as timed" is not a promise — it is the
     * research doc's UNVERIFIED inference, not a platform guarantee.
     */
    val isDocumentedTimeoutCapped: Boolean
        get() = this == DATA_SYNC || this == MEDIA_PROCESSING

    /**
     * startForeground() type mask for a given SDK level.
     *
     * Type enforcement starts at API 34 (targeting), specialUse exists from
     * API 34 and mediaProcessing from API 35. On older OS versions there is
     * no per-type enforcement, so we fall back to dataSync (API 29+) / 0 and
     * say so in the log — silently pretending specialUse was in effect on an
     * API 31 device would corrupt the soak evidence. The FOREGROUND_SERVICE_
     * TYPE_* int constants are compile-time inlined, so referencing them
     * behind SDK guards is safe on older runtimes.
     */
    fun foregroundTypeMask(sdk: Int = Build.VERSION.SDK_INT): Int = when (this) {
        SPECIAL_USE -> when {
            sdk >= 34 -> ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE
            sdk >= 29 -> ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC // fallback, pre-enforcement
            else -> 0
        }
        DATA_SYNC -> if (sdk >= 29) ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC else 0
        MEDIA_PROCESSING -> when {
            sdk >= 35 -> ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PROCESSING
            sdk >= 29 -> ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC // fallback, pre-API35
            else -> 0
        }
    }

    /** Human-readable note about any fallback actually taken (for the log). */
    fun fallbackNote(sdk: Int = Build.VERSION.SDK_INT): String = when (this) {
        SPECIAL_USE -> if (sdk >= 34) "specialUse as-is" else "specialUse requested, fell back to dataSync/0 (pre-API34, no type enforcement)"
        DATA_SYNC -> if (sdk >= 29) "dataSync as-is (6h/24h cap on Android 15+)" else "dataSync requested, fell back to 0 (pre-API29)"
        MEDIA_PROCESSING -> when {
            sdk >= 35 -> "mediaProcessing as-is (6h/24h cap on Android 15+)"
            sdk >= 29 -> "mediaProcessing requested, fell back to dataSync (pre-API35)"
            else -> "mediaProcessing requested, fell back to 0 (pre-API29)"
        }
    }

    companion object {
        fun fromBuildConfig(): SpikeFgsType = when (BuildConfig.FGS_TYPE) {
            "dataSync" -> DATA_SYNC
            "mediaProcessing" -> MEDIA_PROCESSING
            else -> SPECIAL_USE // "specialUse" and anything unexpected
        }
    }
}

/** Promote to foreground with exactly one declared type mask (API 29+ overload). */
fun Service.promoteToForeground(notificationId: Int, notification: android.app.Notification, type: SpikeFgsType) {
    if (Build.VERSION.SDK_INT >= 29) {
        startForeground(notificationId, notification, type.foregroundTypeMask())
    } else {
        @Suppress("DEPRECATION")
        startForeground(notificationId, notification)
    }
}
