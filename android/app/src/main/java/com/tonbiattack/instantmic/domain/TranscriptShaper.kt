package com.tonbiattack.instantmic.domain

/**
 * Minimal formatting for PC-side (Hex) transcription results.
 *
 * Whisper-style engines often put single half-width spaces between Japanese
 * words ("こんにちは 世界"). Those spaces are removed only between two Japanese
 * characters or next to Japanese punctuation. Spaces between English words,
 * code, paths, URLs, numbers and negation are left untouched, because removing
 * them would change meaning.
 *
 * Callers must parse commands from the raw transcript first and re-check that
 * the shaped text is still plain text, so shaping can never create a command.
 */
object TranscriptShaper {

    /** Normalizes the spacing and repeated punctuation of a raw transcript. */
    fun normalize(text: String): String {
        val trimmed = text.trim()
        if (trimmed.isEmpty()) return trimmed
        val spaced = removeJapaneseSpaces(trimmed)
        return collapseRepeatedJapanesePunctuation(spaced)
    }

    private fun removeJapaneseSpaces(text: String): String {
        val out = StringBuilder(text.length)
        var i = 0
        while (i < text.length) {
            val cp = text.codePointAt(i)
            if (cp == ' '.code || cp == '\u3000'.code) {
                var end = i
                while (end < text.length && isSpaceAt(text, end)) {
                    end += Character.charCount(text.codePointAt(end))
                }
                val left = if (out.isNotEmpty()) Character.codePointBefore(out, out.length) else -1
                val right = if (end < text.length) text.codePointAt(end) else -1
                val drop = left != -1 && right != -1 && (
                    (isJapaneseLetter(left) && isJapaneseLetter(right)) ||
                        isJapanesePunctuation(right) ||
                        isJapanesePunctuation(left)
                    )
                if (!drop) {
                    out.append(text, i, end)
                }
                i = end
                continue
            }
            out.append(text, i, i + Character.charCount(cp))
            i += Character.charCount(cp)
        }
        return out.toString()
    }

    private fun collapseRepeatedJapanesePunctuation(text: String): String {
        val out = StringBuilder(text.length)
        var i = 0
        while (i < text.length) {
            val cp = text.codePointAt(i)
            i += Character.charCount(cp)
            if (cp == '、'.code || cp == '。'.code) {
                while (i < text.length && text.codePointAt(i) == cp) {
                    i += Character.charCount(cp)
                }
            }
            out.appendCodePoint(cp)
        }
        return out.toString()
    }

    private fun isSpaceAt(text: String, index: Int): Boolean {
        val cp = text.codePointAt(index)
        return cp == ' '.code || cp == '\u3000'.code
    }

    private fun isJapaneseLetter(cp: Int): Boolean =
        cp in 0x3040..0x309F || // hiragana
            cp in 0x30A0..0x30FF || // katakana (includes ー)
            cp in 0x3400..0x4DBF || // CJK extension A
            cp in 0x4E00..0x9FFF || // CJK unified ideographs
            cp in 0xF900..0xFAFF || // CJK compatibility ideographs
            cp == '々'.code || cp == '〇'.code || cp == '〆'.code || cp == 'ヶ'.code

    private fun isJapanesePunctuation(cp: Int): Boolean =
        cp == '、'.code || cp == '。'.code || cp == '，'.code || cp == '．'.code ||
            cp == '・'.code || cp == '「'.code || cp == '」'.code || cp == '『'.code ||
            cp == '』'.code || cp == '（'.code || cp == '）'.code || cp == '【'.code ||
            cp == '】'.code || cp == '〔'.code || cp == '〕'.code || cp == '！'.code ||
            cp == '？'.code || cp == '：'.code || cp == '；'.code || cp == '〜'.code ||
            cp == '～'.code || cp == '…'.code
}
