package com.tonbiattack.instantmic.ui

/** Where the PC-side recording flow currently is. */
enum class HexPhase {
    /** Not recording. */
    Idle,
    /** Asking the PC to bind a target window before opening the microphone. */
    Starting,
    /** The microphone is open on the phone. */
    Recording,
    /** The recording was sent and the PC is transcribing. */
    Transcribing,
}

/** State for the PC-side (Hex) recording flow. */
data class HexState(
    val phase: HexPhase = HexPhase.Idle,
)
