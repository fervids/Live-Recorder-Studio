package spike

/**
 * Minimal JSON parser producing Map/List/String/Double/Boolean/null.
 *
 * Exists because the desktop JVM has no org.json (Android does, but this
 * spike must also run on desktop and stay verbatim-reusable). Only what the
 * cookie-profile loader and the probe verdict classifier need: objects,
 * arrays, strings with escapes (incl. \uXXXX surrogate pairs), numbers,
 * booleans, null. Trailing garbage and malformed input throw
 * [IllegalArgumentException].
 */
object JsonMini {
    fun parse(text: String): Any? {
        val parser = Parser(text)
        parser.skipWhitespace()
        val value = parser.parseValue(0)
        parser.skipWhitespace()
        if (!parser.atEnd()) throw IllegalArgumentException("trailing characters")
        return value
    }

    private class Parser(private val text: String) {
        private var pos = 0

        fun atEnd(): Boolean = pos >= text.length

        fun skipWhitespace() {
            while (pos < text.length && text[pos] in " \t\n\r") pos++
        }

        private fun peek(): Char =
            if (pos < text.length) text[pos] else throw IllegalArgumentException("unexpected end")

        private fun expect(char: Char) {
            if (peek() != char) throw IllegalArgumentException("expected '$char'")
            pos++
        }

        fun parseValue(depth: Int): Any? {
            if (depth > 512) throw IllegalArgumentException("nesting too deep")
            skipWhitespace()
            return when (peek()) {
                '{' -> parseObject(depth)
                '[' -> parseArray(depth)
                '"' -> parseString()
                't' -> parseLiteral("true", true)
                'f' -> parseLiteral("false", false)
                'n' -> parseLiteral("null", null)
                else -> parseNumber()
            }
        }

        private fun parseLiteral(word: String, value: Any?): Any? {
            if (!text.regionMatches(pos, word, 0, word.length)) {
                throw IllegalArgumentException("invalid literal")
            }
            pos += word.length
            return value
        }

        private fun parseObject(depth: Int): Map<String, Any?> {
            expect('{')
            val out = linkedMapOf<String, Any?>()
            skipWhitespace()
            if (peek() == '}') {
                pos++
                return out
            }
            while (true) {
                skipWhitespace()
                val key = parseString()
                skipWhitespace()
                expect(':')
                out[key] = parseValue(depth + 1)
                skipWhitespace()
                when (peek()) {
                    ',' -> pos++
                    '}' -> {
                        pos++
                        return out
                    }
                    else -> throw IllegalArgumentException("expected ',' or '}'")
                }
            }
        }

        private fun parseArray(depth: Int): List<Any?> {
            expect('[')
            val out = mutableListOf<Any?>()
            skipWhitespace()
            if (peek() == ']') {
                pos++
                return out
            }
            while (true) {
                out.add(parseValue(depth + 1))
                skipWhitespace()
                when (peek()) {
                    ',' -> pos++
                    ']' -> {
                        pos++
                        return out
                    }
                    else -> throw IllegalArgumentException("expected ',' or ']'")
                }
            }
        }

        private fun parseString(): String {
            expect('"')
            val sb = StringBuilder()
            while (true) {
                if (pos >= text.length) throw IllegalArgumentException("unterminated string")
                val c = text[pos++]
                when (c) {
                    '"' -> return sb.toString()
                    '\\' -> {
                        if (pos >= text.length) throw IllegalArgumentException("unterminated escape")
                        when (val e = text[pos++]) {
                            '"' -> sb.append('"')
                            '\\' -> sb.append('\\')
                            '/' -> sb.append('/')
                            'b' -> sb.append('\b')
                            'f' -> sb.append('\u000C')
                            'n' -> sb.append('\n')
                            'r' -> sb.append('\r')
                            't' -> sb.append('\t')
                            'u' -> {
                                val first = parseHex4()
                                if (first in 0xD800..0xDBFF && pos + 1 < text.length &&
                                    text[pos] == '\\' && text[pos + 1] == 'u'
                                ) {
                                    pos += 2
                                    val second = parseHex4()
                                    sb.append(first.toChar())
                                    sb.append(second.toChar())
                                } else {
                                    sb.append(first.toChar())
                                }
                            }
                            else -> throw IllegalArgumentException("invalid escape: $e")
                        }
                    }
                    else -> {
                        if (c < ' ') throw IllegalArgumentException("control char in string")
                        sb.append(c)
                    }
                }
            }
        }

        private fun parseHex4(): Int {
            if (pos + 4 > text.length) throw IllegalArgumentException("bad \\u escape")
            val hex = text.substring(pos, pos + 4)
            pos += 4
            return try {
                hex.toInt(16)
            } catch (e: NumberFormatException) {
                throw IllegalArgumentException("bad \\u escape")
            }
        }

        private fun parseNumber(): Double {
            val start = pos
            if (pos < text.length && text[pos] == '-') pos++
            while (pos < text.length && text[pos].isDigit()) pos++
            if (pos < text.length && text[pos] == '.') {
                pos++
                while (pos < text.length && text[pos].isDigit()) pos++
            }
            if (pos < text.length && (text[pos] == 'e' || text[pos] == 'E')) {
                pos++
                if (pos < text.length && (text[pos] == '+' || text[pos] == '-')) pos++
                while (pos < text.length && text[pos].isDigit()) pos++
            }
            if (start == pos) throw IllegalArgumentException("invalid value")
            return text.substring(start, pos).toDoubleOrNull()
                ?: throw IllegalArgumentException("invalid number")
        }
    }
}
