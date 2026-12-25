package com.tonbiattack.instantmic.domain

/**
 * Decides how a raw PC-side (Hex) transcript may be used.
 *
 * Commands are resolved from the raw transcript only, exactly as for Android
 * recognition results. Literal text is then normalized (Japanese spacing and
 * punctuation) and shaped; the result is re-checked through [CommandParser] so
 * shaping can never create a key command, an erase, or a wake-word command that
 * the raw transcript did not contain. When shaping would do so, the plan refuses
 * the input instead of typing or executing it.
 */
object HexTranscriptPlanner {

    sealed interface Plan {
        /** Literal text to send after shaping; still needs final checks. */
        data class Literal(val text: String) : Plan

        /** A key command recognized in the raw transcript. */
        data class Key(val command: KeyCommand, val raw: String) : Plan

        /** Remove the previous insertion. */
        data class Erase(val raw: String) : Plan

        /** Wake prefix used with an unsupported word. */
        data class UnknownCommand(val raw: String) : Plan

        /** Nothing usable was recognized. */
        data object Empty : Plan

        /** Shaping would turn the text into a command form. */
        data class Refused(val text: String) : Plan
    }

    /**
     * Plans what to do with [raw].
     *
     * [shapeLiteral] receives already-normalized text and applies punctuation
     * shaping and the term dictionary once. It must be non-suspending; the
     * caller applies hiragana conversion afterwards and re-checks the command
     * parser on the final string.
     */
    fun plan(
        raw: String,
        prefix: String,
        custom: List<CustomCommand>,
        shapeLiteral: (String) -> String,
    ): Plan {
        if (raw.isBlank()) return Plan.Empty
        return when (val parsed = CommandParser.interpret(raw, prefix, custom)) {
            CommandParser.Result.Empty -> Plan.Empty

            is CommandParser.Result.Text -> {
                val normalized = TranscriptShaper.normalize(raw)
                if (normalized.isEmpty()) return Plan.Empty
                val shaped = shapeLiteral(normalized)
                if (shaped.isBlank()) return Plan.Empty
                val check = CommandParser.interpret(shaped, prefix, custom)
                if (check is CommandParser.Result.Text) {
                    Plan.Literal(check.text)
                } else {
                    Plan.Refused(shaped)
                }
            }

            is CommandParser.Result.Key -> Plan.Key(parsed.command, parsed.raw)
            is CommandParser.Result.Erase -> Plan.Erase(parsed.raw)
            is CommandParser.Result.UnknownCommand -> Plan.UnknownCommand(parsed.raw)
        }
    }

    /**
     * Final check after optional hiragana conversion: the string to send must
     * still be plain text to the command parser.
     */
    fun isStillLiteral(
        text: String,
        prefix: String,
        custom: List<CustomCommand>,
    ): Boolean = CommandParser.interpret(text, prefix, custom) is CommandParser.Result.Text
}
