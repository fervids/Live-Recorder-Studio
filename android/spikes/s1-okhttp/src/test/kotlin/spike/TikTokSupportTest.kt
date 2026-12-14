package spike

import okhttp3.HttpUrl.Companion.toHttpUrl
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

/**
 * Unit tests for the Kotlin-replicable tiktok_api.py subset and the probe
 * classifiers, using synthetic values only (no real cookies, no network).
 * Expected device-id derivations were computed with Python's hashlib/json
 * from the state.py:1007-1010 formula (see comments inline).
 */
class TikTokSupportTest {

    // ---- msToken (tiktok_api.py:809-834) ----

    @Test
    fun `msToken prefers exact jar key then lowercase jar key`() {
        assertEquals("A", TikTokSupport.readMsToken(mapOf("msToken" to "A", "mstoken" to "B"), emptyMap()))
        assertEquals("B", TikTokSupport.readMsToken(mapOf("mstoken" to "B"), emptyMap()))
    }

    @Test
    fun `msToken falls back to case-insensitive header and skips empties`() {
        assertEquals(
            "H",
            TikTokSupport.readMsToken(mapOf("msToken" to ""), mapOf("MSTOKEN" to "H")),
        )
        assertEquals("", TikTokSupport.readMsToken(emptyMap(), mapOf("other" to "x")))
        assertEquals("", TikTokSupport.readMsToken(emptyMap(), emptyMap()))
    }

    @Test
    fun `msToken rotation mirrors followers seed-then-refresh`() {
        val rotation = MsTokenRotation()
        assertEquals("", rotation.current)
        rotation.refresh(mapOf("msToken" to "T1"), emptyMap())
        assertEquals("T1", rotation.current)
        rotation.refresh(emptyMap(), emptyMap()) // no token: keep current
        assertEquals("T1", rotation.current)
        rotation.refresh(emptyMap(), mapOf("mstoken" to "T2"))
        assertEquals("T2", rotation.current)
        rotation.refresh(emptyMap(), mapOf("mstoken" to "T2")) // same: unchanged
        assertEquals("T2", rotation.current)
    }

    // ---- verifyFp (tiktok_api.py:737-752) ----

    @Test
    fun `verifyFp comes from cookies case-insensitively else placeholder`() {
        assertEquals("V1", TikTokSupport.verifyFpValue(mapOf("VERIFYFP" to "V1")))
        assertEquals("V2", TikTokSupport.verifyFpValue(mapOf("__ac_verifyfp" to "V2")))
        assertEquals(
            TikTokSupport.DEFAULT_VERIFY_FP,
            TikTokSupport.verifyFpValue(mapOf("other" to "x")),
        )
        assertEquals(TikTokSupport.DEFAULT_VERIFY_FP, TikTokSupport.verifyFpValue(emptyMap()))
    }

    // ---- browser_identity (tiktok_api.py:527-576) ----

    @Test
    fun `browserIdentity derives platform os region language from profile`() {
        val mac = TikTokSupport.browserIdentity(BrowserIdentity(version = "136", deviceId = "7"))
        assertEquals("MacIntel", mac.platform)
        assertEquals("mac", mac.os)
        assertEquals("en", mac.language)
        assertEquals("US", mac.region)
        assertEquals("7", mac.deviceId)

        val win = TikTokSupport.browserIdentity(
            BrowserIdentity(version = "151", locale = "de-DE", deviceId = "8"),
        )
        assertEquals("Win32", win.platform)
        assertEquals("windows", win.os)
        assertEquals("de", win.language)
        assertEquals("DE", win.region)
    }

    @Test
    fun `odin id is a cached 19-digit tiktok-range id`() {
        val odin = OdinId()
        val first = odin.value
        assertEquals(19, first.length)
        assertEquals(first, odin.value)
        // 19-digit ids can exceed Long.MAX; compare as BigInteger (Python ints are unbounded).
        assertTrue(java.math.BigInteger(first) >= java.math.BigInteger("1000000000000000000"))
    }

    // ---- cookie profile parsing (state.py:991-1019 shapes) ----

    @Test
    fun `cookie profiles parse bare dict and cookies-wrapper shapes`() {
        val bare = CookieProfiles.parse("""{"a":"1","b":"2"}""")
        assertEquals(1, bare.size)
        assertEquals(mapOf("a" to "1", "b" to "2"), bare[0].cookies)
        // Python: int(sha256('{"a": "1", "b": "2"}').hexdigest()[:16], 16) - computed for {"a":"1"} below;
        // here only shape is asserted, derivation anchored in the next tests.

        val wrapped = CookieProfiles.parse(
            """{"name":"p","cookies":{"sessionid":"abc","x":"y"},"device_id":"42"}""",
        )
        assertEquals(1, wrapped.size)
        assertEquals("42", wrapped[0].deviceId)
        assertEquals(2, wrapped[0].cookies.size)
    }

    @Test
    fun `cookie profile device_id derivation matches python formula`() {
        // Python: int(sha256('{"a": "1"}').hexdigest()[:16], 16) = 4982749067215427046
        val noSession = CookieProfiles.parse("""{"a":"1"}""")
        assertEquals("4982749067215427046", noSession[0].deviceId)
        // Python: int(sha256("abc").hexdigest()[:16], 16) = 13436514500253700074 (sessionid wins)
        val withSession = CookieProfiles.parse("""{"sessionid":"abc","x":"y"}""")
        assertEquals("13436514500253700074", withSession[0].deviceId)
    }

    @Test
    fun `cookie profiles parse list shape and skip unusable entries`() {
        val profiles = CookieProfiles.parse(
            """[{"cookies":{"a":"1"}},{"cookies":{}},{"nope":1},"junk"]""",
        )
        // {} is empty -> skipped; {"nope":1} has no "cookies" key so the entry
        // itself is the cookie dict ({"nope":"1"}), mirroring state.py:1004.
        assertEquals(2, profiles.size)
        assertEquals(mapOf("a" to "1"), profiles[0].cookies)
        assertEquals(mapOf("nope" to "1"), profiles[1].cookies)
    }

    // ---- JsonMini ----

    @Test
    fun `jsonmini parses nesting escapes and numbers, rejects trailing garbage`() {
        val parsed = JsonMini.parse("""{"a":[1,2.5,true,null,"xé"] ,"b":{"c":"d"}}""") as Map<*, *>
        assertEquals(listOf(1.0, 2.5, true, null, "xé"), parsed["a"])
        assertEquals("d", (parsed["b"] as Map<*, *>)["c"])
        assertThrows(IllegalArgumentException::class.java) { JsonMini.parse("{} extra") }
        assertThrows(IllegalArgumentException::class.java) { JsonMini.parse("""{"a":}""") }
    }

    // ---- scoped cookie jar (http_client.py:321-352) ----

    @Test
    fun `scoped jar only sends cookies to tiktok hosts`() {
        val jar = ScopedCookieJar(mapOf("sessionid" to "s"))
        assertEquals(1, jar.loadForRequest("https://webcast.tiktok.com/".toHttpUrl()).size)
        assertEquals(1, jar.loadForRequest("https://www.tiktok.com/".toHttpUrl()).size)
        assertTrue(jar.loadForRequest("https://cdn.example.net/".toHttpUrl()).isEmpty())
        assertTrue(jar.loadForRequest("https://tiktokcdn.com/".toHttpUrl()).isEmpty())
        assertEquals(1, jar.count())
    }

    // ---- verdict classifiers (synthetic bodies only) ----

    @Test
    fun `room info classification distinguishes live offline blocked challenge`() {
        val live = """{"status_code":0,"data":{"status":2,"stream_url":{"flv_pull_url":{"FULL_HD":"https://cdn.example.net/a.flv"}}}}"""
        val liveResult = TikTokTransport.classifyRoomInfo(200, live)
        assertEquals(Verdict.LIVE, liveResult.verdict)
        assertTrue(liveResult.hasStreams)

        val ended = """{"status_code":0,"data":{"status":1,"stream_url":{}}}"""
        assertEquals(Verdict.OFFLINE, TikTokTransport.classifyRoomInfo(200, ended).verdict)

        val noStreams = """{"status_code":0,"data":{"status":2,"stream_url":{}}}"""
        assertEquals(Verdict.OFFLINE, TikTokTransport.classifyRoomInfo(200, noStreams).verdict)

        val restricted = """{"status_code":4003110,"data":{}}"""
        val restrictedResult = TikTokTransport.classifyRoomInfo(200, restricted)
        assertEquals(Verdict.OFFLINE, restrictedResult.verdict)
        assertEquals("restricted-4003110", restrictedResult.note)

        assertEquals(Verdict.BLOCKED, TikTokTransport.classifyRoomInfo(403, "forbidden").verdict)
        assertEquals(Verdict.BLOCKED, TikTokTransport.classifyRoomInfo(429, "").verdict)
        assertEquals(Verdict.CHALLENGE, TikTokTransport.classifyRoomInfo(200, "<html>captcha challenge</html>").verdict)
        assertEquals(Verdict.UNKNOWN, TikTokTransport.classifyRoomInfo(200, "not json").verdict)
    }

    @Test
    fun `check alive classification parses alive entries and ids`() {
        val body = """{"data":[{"room_id":"111","alive":true},{"room_id":"222","alive":false}]}"""
        val result = TikTokTransport.classifyCheckAlive(200, body, listOf("111", "222"))
        assertEquals(setOf("111"), result.aliveRoomIds)
        assertEquals(Verdict.BLOCKED, TikTokTransport.classifyCheckAlive(503, "", listOf("1")).verdict)
        assertEquals(Verdict.UNKNOWN, TikTokTransport.classifyCheckAlive(200, "{}", listOf("1")).verdict)
    }

    @Test
    fun `device id generation stays in tiktok range`() {
        repeat(20) {
            val id = randomTikTokId()
            assertEquals(19, id.length)
            assertTrue(java.math.BigInteger(id) >= java.math.BigInteger("1000000000000000000"), id)
        }
        assertFalse(BrowserIdentity(deviceId = "fixed").deviceId == randomTikTokId())
    }
}
