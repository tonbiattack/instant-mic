package com.tonbiattack.instantmic.speech

/**
 * Which engine turns the user's voice into text.
 *
 * The Android path uses `SpeechRecognizer` and stays the default. The Hex path
 * records on the phone and asks the paired PC to transcribe locally with the
 * Hex CLI. The two paths never fall back to each other automatically: when Hex
 * is unavailable the user sees why and can switch back explicitly.
 */
enum class TranscriptionSource(val label: String) {
    /** Android's speech recognition service, as before. */
    Android("Androidの音声認識"),

    /** Record on the phone, transcribe on the PC with Hex. */
    Hex("PCのHex文字起こし"),
    ;

    companion object {
        fun fromStorage(value: String?): TranscriptionSource =
            entries.firstOrNull { it.name.equals(value, ignoreCase = true) } ?: Android
    }
}
