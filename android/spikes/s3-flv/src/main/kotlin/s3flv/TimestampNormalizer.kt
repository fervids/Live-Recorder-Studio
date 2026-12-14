package s3flv

/**
 * Pure timestamp normalizer ported rule-for-rule from the Windows pipeline:
 * `FlvTimestampNormalizer` in src/gui/recorder_service.py.
 *
 * Rule map (Python -> here):
 *  - defaults gapMs=2000, stepMs=40            recorder_service.py:354
 *  - per-tag-type high-water marks             recorder_service.py:360-363, 600, 631
 *  - pending-resync splice onto lastTs+step    recorder_service.py:602-610
 *  - same-type regression or >gap forward jump:
 *      constant-offset shift anchored at max(lastTs, prevTypeTs)+step
 *                                            recorder_service.py:611-623
 *  - clamp at 0                               recorder_service.py:624
 *  - duplicate-DTS bump (prev+step)           recorder_service.py:625-630
 *  - lastTs = max(lastTs, adjusted)           recorder_service.py:632
 *
 * Deliberate scope cut vs. the Python class: the byte-stream machinery
 * (chunked feed(), reconnect-header scanning, garbage resync,
 * recorder_service.py:379-573, 640-703) is NOT ported. That machinery
 * exists because the Windows recorder splices a live network byte stream.
 * On Android the demuxer below detects a reconnect header at a tag
 * boundary and calls [pendingResync] instead; bytes are never fed in
 * arbitrary chunks to this class. See spike README "Deviations".
 */
class TimestampNormalizer(
    val gapMs: Long = 2000L,
    val stepMs: Long = 40L,
) {
    var lastTs: Long = 0L
        private set

    private val lastTsByType = HashMap<Int, Long>()

    var tsOffset: Long = 0L
        private set

    var splices: Int = 0
        private set

    /** Set by the demuxer when a reconnect FLV header is seen at a tag
     *  boundary (recorder_service.py:368, 434-435, 602-610). */
    var pendingResync: Boolean = false

    fun lastTsFor(tagType: Int): Long? = lastTsByType[tagType]

    /** Returns the normalized timestamp for one tag. Call for EVERY tag
     *  (including script/sequence-header tags), in file order, exactly as
     *  the Windows _drain_tags does (recorder_service.py:595-636). */
    fun normalize(tagType: Int, tsMs: Long): Long {
        val prevTypeTs = lastTsByType[tagType]
        var adjusted = tsMs + tsOffset
        if (pendingResync) {
            tsOffset = lastTs + stepMs - tsMs
            adjusted = lastTs + stepMs
            pendingResync = false
            splices++
        } else if (prevTypeTs != null && (adjusted < prevTypeTs || adjusted - prevTypeTs > gapMs)) {
            val anchor = maxOf(lastTs, prevTypeTs)
            tsOffset = anchor + stepMs - tsMs
            adjusted = anchor + stepMs
            splices++
        }
        adjusted = maxOf(0L, adjusted)
        if (prevTypeTs != null && adjusted <= prevTypeTs) {
            tsOffset += prevTypeTs + stepMs - adjusted
            adjusted = prevTypeTs + stepMs
        }
        lastTsByType[tagType] = adjusted
        lastTs = maxOf(lastTs, adjusted)
        return adjusted
    }
}
