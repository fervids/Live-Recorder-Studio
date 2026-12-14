package spike

import java.security.MessageDigest

/**
 * The Kotlin-replicable subset of `src/core/tiktok_api.py` identity/token
 * handling, plus the cookie-profile file shapes from
 * `src/gui/webapp/state.py:991-1019`. Pure stdlib; Android-reusable.
 * Nothing in this file may ever log cookie names/values or tokens.
 */
object TikTokSupport {

    /** tiktok_api.py:718-724. Shipped anonymous-flow placeholder (repo source, not a user secret). */
    const val DEFAULT_VERIFY_FP = "verify_mh4yf0uq_rdjp1Xwt_OoTk_4Jrf_AS8H_sp31opbnJFre"

    /**
     * tiktok_api.py:809-834 (`_read_ms_token`): exact jar keys "msToken" then
     * "mstoken" win; otherwise the first header whose name equals "mstoken"
     * case-insensitively. Empty values never count (Python truthiness).
     */
    fun readMsToken(cookies: Map<String, String>, headers: Map<String, String>): String {
        val fromJar = cookies["msToken"]?.takeIf { it.isNotEmpty() }
            ?: cookies["mstoken"]?.takeIf { it.isNotEmpty() }
        if (!fromJar.isNullOrEmpty()) return fromJar
        for ((key, value) in headers) {
            if (key.equals("mstoken", ignoreCase = true) && value.isNotEmpty()) return value
        }
        return ""
    }

    /** tiktok_api.py:737-752 (`_verify_fp_value`): per-user cookie wins, placeholder otherwise. */
    fun verifyFpValue(cookies: Map<String, String>): String {
        for ((name, value) in cookies) {
            if (name.trim().lowercase() in setOf("verifyfp", "__ac_verifyfp") && value.isNotEmpty()) {
                return value
            }
        }
        return DEFAULT_VERIFY_FP
    }

    /**
     * tiktok_api.py:527-576 (`browser_identity`): identity fields derived
     * from the profile's UA/locale for use in query params (region etc.).
     */
    data class BrowserIdentityInfo(
        val ua: String,
        val version: String,
        val locale: String,
        val language: String,
        val region: String,
        val platform: String,
        val os: String,
        val deviceId: String,
    )

    fun browserIdentity(profile: BrowserIdentity): BrowserIdentityInfo {
        val ua = profile.userAgent()
        val match = Regex("""(?:Chrome|CriOS)/(\d+(?:\.\d+)*)""").find(ua)
        val version = if (profile.version.isNotEmpty()) profile.version else match?.groupValues?.get(1) ?: "136.0.0.0"
        val locale = profile.locale.ifEmpty { "en-US" }
        val parts = locale.replace("_", "-").split("-")
        val language = parts.firstOrNull()?.lowercase()?.ifEmpty { "en" } ?: "en"
        val region = if (parts.size > 1 && parts.last().isNotEmpty()) parts.last().uppercase() else "US"
        val platform = when {
            "Windows" in ua -> "Win32"
            "Macintosh" in ua -> "MacIntel"
            "Linux" in ua -> "Linux x86_64"
            else -> "Win32"
        }
        val os = mapOf("Win32" to "windows", "MacIntel" to "mac", "Linux x86_64" to "linux")[platform] ?: "windows"
        return BrowserIdentityInfo(ua, version, locale, language, region, platform, os, profile.deviceId)
    }
}

/**
 * Per-instance odinId, generated once and cached (tiktok_api.py:726-735),
 * in the same 19-digit range as device ids.
 */
class OdinId {
    val value: String by lazy { randomTikTokId() }
}

/**
 * msToken rotation holder mirroring the followers crawl
 * (tiktok_api.py:1600-1636): seed empty, then refresh from every response;
 * a refreshed token replaces the current one only when non-empty and different.
 */
class MsTokenRotation(initial: String = "") {
    var current: String = initial
        private set

    fun refresh(cookies: Map<String, String>, headers: Map<String, String>): String {
        val refreshed = TikTokSupport.readMsToken(cookies, headers)
        if (refreshed.isNotEmpty() && refreshed != current) current = refreshed
        return current
    }
}

/** One parsed cookie profile. [deviceId] derivation: state.py:1007-1015. */
data class CookieProfile(val cookies: Map<String, String>, val deviceId: String)

object CookieProfiles {
    /**
     * Mirrors `read_cookie_profiles` expansion (state.py:994-1019) for a
     * single file's JSON text: a dict with a "cookies" dict is one profile,
     * a list is many profiles, anything else is one bare cookie dict.
     * Entries whose cookies are missing/not a dict/empty are skipped.
     * device_id: the entry's own if present, else int(sha256(fingerprint)[:16], 16)
     * where fingerprint is the sessionid cookie or sorted-keys JSON dumps.
     */
    fun parse(text: String): List<CookieProfile> {
        val parsed = JsonMini.parse(text)
        val entries: List<Any?> = when {
            parsed is Map<*, *> && parsed["cookies"] is Map<*, *> -> listOf(parsed)
            parsed is List<*> -> parsed
            else -> listOf(mapOf("cookies" to parsed))
        }
        val out = mutableListOf<CookieProfile>()
        for (entry in entries) {
            if (entry !is Map<*, *>) continue
            val rawCookies = if (entry.containsKey("cookies")) entry["cookies"] else entry
            if (rawCookies !is Map<*, *>) continue
            val cookies = linkedMapOf<String, String>()
            for ((k, v) in rawCookies) {
                val value = when (v) {
                    is String -> v
                    is Double -> if (v == v.toLong().toDouble()) v.toLong().toString() else v.toString()
                    is Boolean -> v.toString()
                    else -> continue
                }
                cookies[k.toString()] = value
            }
            if (cookies.isEmpty()) continue
            val fingerprint = cookies["sessionid"]?.takeIf { it.isNotEmpty() } ?: jsonDumpsSorted(cookies)
            val derived = sha256First16AsDecimal(fingerprint)
            val deviceId = (entry["device_id"] as? String)?.takeIf { it.isNotEmpty() } ?: derived
            out.add(CookieProfile(cookies, deviceId))
        }
        return out
    }

    /** state.py:1009: int(sha256(material).hexdigest()[:16], 16) as decimal string. */
    internal fun sha256First16AsDecimal(material: String): String {
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(material.toByteArray(Charsets.UTF_8))
        val hex = digest.joinToString("") { "%02x".format(it) }
        return java.math.BigInteger(hex.substring(0, 16), 16).toString()
    }

    /**
     * Python `json.dumps(cookies, sort_keys=True)` shape (default separators
     * ", " / ": ", ensure_ascii=True) for string-valued dicts. Only used as
     * the device-id fingerprint fallback when no sessionid cookie exists.
     */
    internal fun jsonDumpsSorted(cookies: Map<String, String>): String {
        val sb = StringBuilder("{")
        var first = true
        for ((key, value) in cookies.entries.sortedBy { it.key }) {
            if (!first) sb.append(", ")
            first = false
            sb.append('"').append(escapeJson(key)).append("\": \"").append(escapeJson(value)).append('"')
        }
        sb.append('}')
        return sb.toString()
    }

    private fun escapeJson(s: String): String {
        val sb = StringBuilder()
        for (c in s) {
            when (c) {
                '"' -> sb.append("\\\"")
                '\\' -> sb.append("\\\\")
                '\n' -> sb.append("\\n")
                '\r' -> sb.append("\\r")
                '\t' -> sb.append("\\t")
                '\b' -> sb.append("\\b")
                '\u000C' -> sb.append("\\f")
                else -> if (c.code < 0x20 || c.code > 0x7E) {
                    sb.append("\\u%04x".format(c.code))
                } else {
                    sb.append(c)
                }
            }
        }
        return sb.toString()
    }
}
