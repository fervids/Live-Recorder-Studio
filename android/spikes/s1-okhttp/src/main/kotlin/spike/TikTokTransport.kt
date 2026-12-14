package spike

import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.HttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import java.util.concurrent.TimeUnit

/**
 * OkHttp transport for the S1a question (docs/research-android-version.md
 * §4.4/§6): same endpoints, same per-kind headers, same domain-scoped
 * cookie rule as the Windows app - but OkHttp TLS instead of curl_cffi's
 * impersonated TLS/JA3. Android-reusable verbatim (okhttp3 + java.* only).
 *
 * Honesty notes baked into the design:
 * - Python's `headers_for` returns overrides on curl_cffi's impersonation
 *   template (fingerprint.py:379-385). OkHttp has no template, so the wire
 *   also carries OkHttp defaults (Host, Accept-Encoding: gzip, Connection).
 *   Header parity is therefore tested on the header-map output, not the wire.
 * - Desktop JVM TLS (OpenJDK) is NOT Android Conscrypt TLS. A clean desktop
 *   probe here is indicative only and can never pass S1a (see README).
 * - No retries: Python retries 403/429/503 once (_get_browser,
 *   tiktok_api.py:667-685); this spike disables OkHttp's connection retry
 *   and never retries, to stay inside the <=30-request probe budget.
 */

/**
 * Domain-scoped jar mirroring HttpClient._set_scoped_cookies
 * (http_client.py:321-352, applied at :254-255): cookies are stored for
 * .tiktok.com only and are sent only to tiktok.com / *.tiktok.com hosts.
 * If scoping were impossible the cookie would be dropped, never sent
 * domain-less to CDN/third-party hosts.
 */
class ScopedCookieJar(initial: Map<String, String> = emptyMap()) : CookieJar {
    private val store = LinkedHashMap<String, String>().apply { putAll(initial) }

    fun cookies(): Map<String, String> = LinkedHashMap(store)
    fun count(): Int = store.size

    /** Presence-only msToken check for probe reporting (value never printed). */
    fun hasMsToken(): Boolean =
        TikTokSupport.readMsToken(store, emptyMap()).isNotEmpty()

    override fun saveFromResponse(url: HttpUrl, cookies: List<Cookie>) {
        if (!UrlRelations.isTikTokHost(url.toString())) return
        for (cookie in cookies) {
            val domain = cookie.domain.lowercase()
            if (domain == "tiktok.com" || domain.endsWith(".tiktok.com")) {
                store[cookie.name] = cookie.value
            }
        }
    }

    override fun loadForRequest(url: HttpUrl): List<Cookie> {
        if (!UrlRelations.isTikTokHost(url.toString())) return emptyList()
        return store.map { (name, value) ->
            Cookie.Builder()
                .name(name)
                .value(value)
                // Python domain=".tiktok.com" (http_client.py:340); OkHttp
                // rejects a leading dot, "tiktok.com" matches subdomains too.
                .domain("tiktok.com")
                .path("/")
                .build()
        }
    }
}

enum class Verdict { LIVE, OFFLINE, BLOCKED, CHALLENGE, UNKNOWN }

data class RoomInfoResult(
    val httpStatus: Int,
    val verdict: Verdict,
    val apiStatusCode: Long? = null,
    val hasStreams: Boolean = false,
    val note: String = "",
)

data class CheckAliveResult(
    val httpStatus: Int,
    val verdict: Verdict,
    /** Room ids confirmed alive. Ids are never printed by the CLI probe. */
    val aliveRoomIds: Set<String> = emptySet(),
    val note: String = "",
)

class TikTokTransport(
    private val profile: BrowserIdentity,
    private val cookieJar: ScopedCookieJar,
    client: OkHttpClient = defaultClient(cookieJar),
) {
    private val client: OkHttpClient = client

    /**
     * GET /webcast/room/info/ - tiktok_api.py:1032-1036 (referer = creator
     * live page when known, :1107-1110), KIND_XHR.
     */
    fun roomInfo(roomId: String, user: String? = null): RoomInfoResult {
        val url = "$WEBCAST_URL/webcast/room/info/?aid=1988&room_id=${encodeQueryValue(roomId)}"
        val referer = user?.let { "$BASE_URL/@$it/live" }
        val body = get(url, BrowserIdentity.KIND_XHR, referer) ?: return RoomInfoResult(0, Verdict.UNKNOWN, note = "transport-error")
        return classifyRoomInfo(body.first, body.second)
    }

    /**
     * GET /webcast/room/check_alive/ - tiktok_api.py:1056-1061, KIND_XHR,
     * no referer (so the XHR default referer applies). One chunk per call;
     * the caller enforces the request budget.
     */
    fun checkAlive(roomIds: List<String>, region: String, userIsLogin: Boolean): CheckAliveResult {
        val userIsLoginText = if (userIsLogin) "true" else "false"
        val ids = roomIds.joinToString(",") { encodeQueryValue(it) }
        val url = "$WEBCAST_URL/webcast/room/check_alive/?aid=1988&region=${encodeQueryValue(region)}" +
            "&room_ids=$ids&user_is_login=$userIsLoginText"
        val body = get(url, BrowserIdentity.KIND_XHR, null)
            ?: return CheckAliveResult(0, Verdict.UNKNOWN, note = "transport-error")
        return classifyCheckAlive(body.first, body.second, roomIds)
    }

    private fun get(url: String, kind: String, referer: String?): Pair<Int, String>? {
        val headers = profile.headersForClient(kind, url, referer)
        val builder = Request.Builder().url(url).get()
        for ((name, value) in headers) builder.header(name, value)
        return try {
            client.newCall(builder.build()).execute().use { response ->
                response.code to (response.body?.string() ?: "")
            }
        } catch (e: Exception) {
            // Deliberately no message printing by callers: exception text can
            // embed the request URL (room ids). Class name only escapes.
            null
        }
    }

    companion object {
        const val WEBCAST_URL = "https://webcast.tiktok.com" // tiktok_api.py:284
        const val BASE_URL = "https://www.tiktok.com"        // tiktok_api.py:283

        // HttpClient default_timeout=(10, 30) (http_client.py:189): connect 10s, read 30s.
        fun defaultClient(cookieJar: CookieJar): OkHttpClient = OkHttpClient.Builder()
            .cookieJar(cookieJar)
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .writeTimeout(30, TimeUnit.SECONDS)
            .callTimeout(40, TimeUnit.SECONDS)
            .retryOnConnectionFailure(false)
            .build()

        fun encodeQueryValue(value: String): String =
            java.net.URLEncoder.encode(value, Charsets.UTF_8.name()).replace("+", "%20")

        /**
         * Verdict mapping mirroring resolve_stream (tiktok_api.py:1111-1167)
         * and the retry statuses (:64, :667-685), simplified for a probe:
         * 403/429/503 -> BLOCKED (Python raises RateLimited/unknown after its
         * one retry; the spike never retries, so BLOCKED is the honest class,
         * distinguishable from OFFLINE as in v7.9.9/v7.9.10 behaviour).
         * Challenge markers mirror _room_check_is_unknown (:146-149).
         * status_code 4003110 (restricted room, :1133) -> OFFLINE + note here;
         * the Windows page/CDN fallback is NOT replicated (documented divergence).
         * Stream detection is a subset of parse_room_streams (:914-1022): no
         * quality parsing and no audio-only filter (:926-928).
         */
        fun classifyRoomInfo(httpStatus: Int, body: String): RoomInfoResult {
            if (httpStatus in RETRY_STATUSES) return RoomInfoResult(httpStatus, Verdict.BLOCKED)
            if (httpStatus != 200) {
                return RoomInfoResult(httpStatus, if (looksLikeChallenge(body)) Verdict.CHALLENGE else Verdict.UNKNOWN)
            }
            val payload = try {
                JsonMini.parse(body) as? Map<*, *>
            } catch (e: Exception) {
                null
            } ?: return RoomInfoResult(httpStatus, if (looksLikeChallenge(body)) Verdict.CHALLENGE else Verdict.UNKNOWN, note = "malformed-json")
            val statusCode = (payload["status_code"] as? Double)?.toLong() ?: payload["status_code"]?.let {
                (it as? String)?.toLongOrNull()
            }
            if (statusCode == null) return RoomInfoResult(httpStatus, Verdict.UNKNOWN, note = "no-status_code")
            if (statusCode != 0L) {
                val note = if (statusCode == 4003110L) "restricted-4003110" else "api-status-$statusCode"
                return RoomInfoResult(httpStatus, Verdict.OFFLINE, statusCode, note = note)
            }
            val data = payload["data"] as? Map<*, *>
                ?: return RoomInfoResult(httpStatus, Verdict.OFFLINE, statusCode, note = "no-data")
            val roomStatus = when (val s = data["status"]) {
                is Double -> s.toLong()
                is String -> s.toLongOrNull()
                else -> null
            }
            // Python: status present and != "2" -> offline; missing passes to streams (:1162-1166).
            if (roomStatus != null && roomStatus != 2L) {
                return RoomInfoResult(httpStatus, Verdict.OFFLINE, statusCode, note = "room-status-$roomStatus")
            }
            val streams = hasPlayableStream(data)
            return RoomInfoResult(
                httpStatus,
                if (streams) Verdict.LIVE else Verdict.OFFLINE,
                statusCode,
                hasStreams = streams,
            )
        }

        /** check_alive_batch parsing (tiktok_api.py:1072-1089), minus exception paths. */
        fun classifyCheckAlive(httpStatus: Int, body: String, requestedRoomIds: List<String>): CheckAliveResult {
            if (httpStatus in RETRY_STATUSES) return CheckAliveResult(httpStatus, Verdict.BLOCKED)
            if (httpStatus != 200) {
                return CheckAliveResult(httpStatus, if (looksLikeChallenge(body)) Verdict.CHALLENGE else Verdict.UNKNOWN)
            }
            val payload = try {
                JsonMini.parse(body) as? Map<*, *>
            } catch (e: Exception) {
                null
            } ?: return CheckAliveResult(httpStatus, Verdict.UNKNOWN, note = "malformed-json")
            val entries = payload["data"] as? List<*>
                ?: return CheckAliveResult(httpStatus, Verdict.UNKNOWN, note = "no-data-list")
            val alive = mutableSetOf<String>()
            entries.forEachIndexed { index, entry ->
                if (entry !is Map<*, *>) return@forEachIndexed
                if (entry["alive"] != true) return@forEachIndexed
                var roomId = (entry["room_id"] ?: entry["roomId"] ?: entry["id"])?.toString() ?: ""
                if (roomId.isEmpty() && entries.size == requestedRoomIds.size) {
                    roomId = requestedRoomIds[index]
                }
                if (roomId.isNotEmpty()) alive.add(roomId)
            }
            // check_alive alone never proves a recording-ready LIVE verdict in
            // resolve_stream; report it as LIVE only in the batch-gate sense.
            return CheckAliveResult(httpStatus, Verdict.LIVE, aliveRoomIds = alive)
        }

        /** Simplified parse_room_streams non-emptiness (see classifyRoomInfo doc). */
        fun hasPlayableStream(roomData: Map<*, *>): Boolean {
            val streamUrl = roomData["stream_url"] as? Map<*, *> ?: return false
            val liveCore = streamUrl["live_core_sdk_data"] as? Map<*, *>
            val pullData = liveCore?.get("pull_data") as? Map<*, *>
            val streamData = pullData?.get("stream_data") as? String
            if (!streamData.isNullOrBlank()) return true
            for (field in listOf("flv_pull_url", "hls_pull_url", "hls_pull_url_map", "rtmp_pull_url")) {
                when (val v = streamUrl[field]) {
                    is String -> if (v.isNotBlank()) return true
                    is Map<*, *> -> if (v.values.any { it is String && it.isNotBlank() }) return true
                }
            }
            return false
        }

        /** Markers from _room_check_is_unknown (tiktok_api.py:146-149). */
        fun looksLikeChallenge(body: String): Boolean {
            val text = body.lowercase()
            return listOf("captcha", "challenge", "rate limit", "rate-limit", "waf").any { it in text }
        }

        private val RETRY_STATUSES = setOf(403, 429, 503) // tiktok_api.py:64
    }
}
