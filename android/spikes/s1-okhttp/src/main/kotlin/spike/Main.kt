package spike

/**
 * Desktop CLI entry point for the spike (this file is the only desktop-only
 * glue; everything else is Android-reusable). It reads env vars, never args,
 * for anything sensitive, and never prints cookie names/values, device ids,
 * tokens, usernames or room ids - counts and verdict classes only.
 *
 * Modes:
 *   headers                      print the default profile's XHR header map
 *   probe                        OkHttp network probe (indicative only)
 *
 * Probe env vars:
 *   S1_COOKIE_FILE     path to ONE cookies*.json profile file (required)
 *   S1_ROOM_IDS        comma-separated room ids (required; never printed)
 *   S1_PROFILE_INDEX   which parsed profile to use, 0-based (default 0)
 *   S1_MAX_ROOMS       rooms to check_alive at once, cap 10 (default 5)
 *   S1_ROOM_INFO_MAX   room/info calls afterwards, cap 5 (default 3)
 *
 * Hard budget: at most 10 check_alive chunk requests (only one is sent for
 * <=50 ids) + S1_ROOM_INFO_MAX room/info calls <= 15 total, no retries.
 * The code refuses to plan more than 30 requests.
 */
fun main(args: Array<String>) {
    when (args.firstOrNull()) {
        "headers" -> printDefaultHeaders()
        "probe" -> probe()
        else -> {
            System.err.println("usage: <headers|probe>  (see README.md)")
            kotlin.system.exitProcess(2)
        }
    }
}

private fun printDefaultHeaders() {
    val profile = BrowserIdentity(version = "136", deviceId = "1111111111111111111")
    val headers = profile.headersForClient(
        BrowserIdentity.KIND_XHR,
        url = "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=0",
    )
    println("profile: version=${profile.version} build=${profile.build} os=${profile.osName} impersonate=${profile.impersonateTarget()}")
    for ((name, value) in headers) println("$name: $value")
    println("(demo only; the real parity gate is HeaderParityTest against golden-headers.json)")
}

private fun probe() {
    val cookieFile = System.getenv("S1_COOKIE_FILE")?.takeIf { it.isNotBlank() }
    if (cookieFile.isNullOrEmpty()) {
        println("BLOCKED-no-cookie-file-env: set S1_COOKIE_FILE to one cookies*.json path")
        return
    }
    val roomIds = System.getenv("S1_ROOM_IDS")
        ?.split(",")?.map { it.trim() }?.filter { it.isNotEmpty() }
        ?: emptyList()
    if (roomIds.isEmpty()) {
        println("BLOCKED-no-room-ids: set S1_ROOM_IDS (comma-separated, never printed)")
        return
    }
    val maxRooms = (System.getenv("S1_MAX_ROOMS")?.toIntOrNull() ?: 5).coerceIn(1, 10)
    val roomInfoMax = (System.getenv("S1_ROOM_INFO_MAX")?.toIntOrNull() ?: 3).coerceIn(0, 5)
    val profileIndex = System.getenv("S1_PROFILE_INDEX")?.toIntOrNull() ?: 0
    val plannedRequests = 1 + roomInfoMax
    if (plannedRequests > 30) {
        println("REFUSED-request-budget: planned=$plannedRequests exceeds cap 30")
        return
    }

    val text = try {
        java.io.File(cookieFile).readText(Charsets.UTF_8)
    } catch (e: Exception) {
        println("BLOCKED-cookie-file-unreadable: ${e.javaClass.simpleName}")
        return
    }
    val profiles = try {
        CookieProfiles.parse(text)
    } catch (e: Exception) {
        println("BLOCKED-cookie-file-unparseable: ${e.javaClass.simpleName}")
        return
    }
    if (profiles.isEmpty() || profileIndex !in profiles.indices) {
        println("BLOCKED-no-usable-profile: parsed_profiles=${profiles.size} requested_index=$profileIndex")
        return
    }
    val selected = profiles[profileIndex]
    val jar = ScopedCookieJar(selected.cookies)
    val profile = BrowserIdentity(version = "136", deviceId = selected.deviceId)
    val identity = TikTokSupport.browserIdentity(profile)
    val transport = TikTokTransport(profile, jar)
    val rooms = roomIds.take(maxRooms)

    println(
        "probe-start: profiles_parsed=${profiles.size} selected_index=$profileIndex " +
            "cookie_count=${jar.count()} has_sessionid=${selected.cookies.containsKey("sessionid")} " +
            "has_msToken_cookie=${jar.hasMsToken()} rooms=$maxRooms planned_requests=$plannedRequests " +
            "transport=OkHttp+desktop-JVM-TLS(indicative-only)"
    )

    var requests = 0
    val aliveResult = transport.checkAlive(rooms, identity.region, userIsLogin = true)
    requests++
    println(
        "check_alive: http=${aliveResult.httpStatus} verdict=${aliveResult.verdict} " +
            "alive_count=${aliveResult.aliveRoomIds.size}${aliveResult.note}"
    )

    val verdictCounts = mutableMapOf<Verdict, Int>()
    for (roomId in rooms.take(roomInfoMax)) {
        val result = transport.roomInfo(roomId)
        requests++
        verdictCounts[result.verdict] = (verdictCounts[result.verdict] ?: 0) + 1
        println(
            "room_info[${verdictCounts.values.sum() - 1}]: http=${result.httpStatus} " +
                "verdict=${result.verdict} api_status=${result.apiStatusCode} " +
                "has_streams=${result.hasStreams}${if (result.note.isNotEmpty()) " note=${result.note}" else ""}"
        )
        Thread.sleep(1000) // polite spacing; the Windows app paces via pacing.py
    }
    println("probe-done: requests_made=$requests room_info_verdicts=$verdictCounts (no ids printed)")
    println("REMINDER: desktop JVM TLS != Android Conscrypt TLS; this cannot pass S1a (see README).")
}
