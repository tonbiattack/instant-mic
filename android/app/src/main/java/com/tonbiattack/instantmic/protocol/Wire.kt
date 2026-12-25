package com.tonbiattack.instantmic.protocol

import org.json.JSONObject

/**
 * Wire messages shared with the Windows receiver.
 *
 * The format is JSON over a WebSocket, documented in `docs/protocol.md`.
 */
object Wire {
    const val VERSION = 1

    const val TYPE_AUTH = "auth"
    const val TYPE_READY = "ready"
    const val TYPE_TEXT = "text"
    const val TYPE_KEY = "key"
    const val TYPE_ERASE = "erase"
    const val TYPE_PING = "ping"
    const val TYPE_PONG = "pong"
    const val TYPE_ACK = "ack"
    const val TYPE_ERROR = "error"
    const val TYPE_TRANSCRIBE = "transcribe"
    const val TYPE_AUDIO = "audio"
    const val TYPE_TRANSCRIBE_CANCEL = "transcribeCancel"

    /** Audio format shared with the receiver: monaural 16 kHz PCM16, at most 30 s. */
    const val AUDIO_SAMPLE_RATE = 16000
    const val AUDIO_CHANNELS = 1
    const val AUDIO_BITS = 16
    const val AUDIO_MAX_SECONDS = 30
    const val AUDIO_MAX_BYTES =
        AUDIO_SAMPLE_RATE * AUDIO_CHANNELS * (AUDIO_BITS / 8) * AUDIO_MAX_SECONDS
}

/** The first frame on a connection. Carries the per-device token, not the code. */
data class AuthMessage(
    val deviceId: String,
    val deviceName: String,
    val token: String,
    val clientVersion: String = "",
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_AUTH)
        put("protocol", Wire.VERSION)
        put("deviceId", deviceId)
        put("deviceName", deviceName)
        put("token", token)
        if (clientVersion.isNotEmpty()) put("clientVersion", clientVersion)
    }.toString()
}

/**
 * Whether the paired PC can transcribe recorded audio locally.
 *
 * Older receivers omit this block; then [available] stays false and the phone
 * keeps using Android speech recognition.
 */
data class TranscriberStatus(
    val provider: String = "",
    val available: Boolean = false,
    val version: String = "",
    val reason: String = "",
) {
    companion object {
        fun parse(json: JSONObject?): TranscriberStatus {
            if (json == null) return TranscriberStatus()
            return TranscriberStatus(
                provider = json.optString("provider"),
                available = json.optBoolean("available", false),
                version = json.optString("version"),
                reason = json.optString("reason"),
            )
        }
    }
}

data class ReadyMessage(
    val protocol: Int,
    val serverName: String,
    val serverId: String,
    val commandPrefix: String,
    /** The window the PC will type into at connect time, when known. */
    val target: FocusTarget = FocusTarget(),
    /** PC-side local transcription availability (Hex CLI). */
    val transcriber: TranscriberStatus = TranscriberStatus(),
) {
    companion object {
        fun parse(json: JSONObject): ReadyMessage? {
            if (json.optString("type") != Wire.TYPE_READY) return null
            val protocol = json.optInt("protocol", -1)
            if (protocol != Wire.VERSION) return null
            return ReadyMessage(
                protocol = protocol,
                serverName = json.optString("serverName"),
                serverId = json.optString("serverId"),
                commandPrefix = json.optString("commandPrefix").ifEmpty { "コマンド" },
                target = FocusTarget.parse(json.optJSONObject("target")),
                transcriber = TranscriberStatus.parse(json.optJSONObject("transcriber")),
            )
        }
    }
}

/** The window the receiver is about to type into. Advisory, not a guarantee. */
data class FocusTarget(
    val title: String = "",
    val process: String = "",
    val ready: Boolean = true,
    val elevated: Boolean = false,
) {
    /** A short label for the UI, or null when there is nothing useful to show. */
    fun label(): String? = when {
        !ready -> "入力先なし（PCでウィンドウをクリックしてください）"
        elevated -> "${title.ifEmpty { process }}（管理者権限のため入力できません）"
        title.isNotEmpty() && process.isNotEmpty() -> "$title — ${process.substringAfterLast('\\')}"
        title.isNotEmpty() -> title
        process.isNotEmpty() -> process.substringAfterLast('\\')
        else -> null
    }

    companion object {
        fun parse(json: JSONObject?): FocusTarget {
            if (json == null) return FocusTarget()
            return FocusTarget(
                title = json.optString("title"),
                process = json.optString("process"),
                ready = json.optBoolean("ready", true),
                elevated = json.optBoolean("elevated", false),
            )
        }
    }
}

data class TextMessage(
    val id: String,
    val text: String,
    val literal: Boolean = false,
    /** Binds this input to the window captured when a PC transcription started. */
    val targetToken: String? = null,
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_TEXT)
        put("id", id)
        put("text", text)
        if (literal) put("literal", true)
        if (!targetToken.isNullOrEmpty()) put("targetToken", targetToken)
    }.toString()
}

data class KeyMessage(
    val id: String,
    val key: String,
    val count: Int = 1,
    val targetToken: String? = null,
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_KEY)
        put("id", id)
        put("key", key)
        if (count > 1) put("count", count)
        if (!targetToken.isNullOrEmpty()) put("targetToken", targetToken)
    }.toString()
}

/** Asks the receiver to remove the last text insertion. */
data class EraseMessage(
    val id: String,
    val count: Int,
    val targetToken: String? = null,
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_ERASE)
        put("id", id)
        put("count", count)
        if (!targetToken.isNullOrEmpty()) put("targetToken", targetToken)
    }.toString()
}

/** Begins a PC-side transcription session and captures the foreground window. */
data class TranscribeMessage(
    val id: String,
    val language: String = "ja",
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_TRANSCRIBE)
        put("id", id)
        if (language.isNotEmpty()) put("language", language)
    }.toString()
}

/** Carries one bounded PCM16 recording (base64) to the receiver. */
data class AudioMessage(
    val id: String,
    val transcribeId: String,
    val data: String,
    val sampleRate: Int = Wire.AUDIO_SAMPLE_RATE,
    val channels: Int = Wire.AUDIO_CHANNELS,
    val bits: Int = Wire.AUDIO_BITS,
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_AUDIO)
        put("id", id)
        put("transcribeId", transcribeId)
        put("sampleRate", sampleRate)
        put("channels", channels)
        put("bits", bits)
        put("data", data)
    }.toString()
}

/** Abandons a recording session or interrupts an in-flight transcription. */
data class TranscribeCancelMessage(
    val id: String,
    val transcribeId: String,
) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_TRANSCRIBE_CANCEL)
        put("id", id)
        put("transcribeId", transcribeId)
    }.toString()
}

data class PingMessage(val id: String, val sentAt: Long) {
    fun toJson(): String = JSONObject().apply {
        put("type", Wire.TYPE_PING)
        put("id", id)
        put("sentAt", sentAt)
    }.toString()
}

data class AckMessage(
    val id: String,
    val ok: Boolean,
    val duplicate: Boolean,
    val error: String?,
    val applied: String?,
    val elapsedMs: Long,
    /** Raw text from a completed PC-side transcription. */
    val transcript: String? = null,
    /** True when the foreground window moved during transcription; nothing was typed. */
    val targetChanged: Boolean = false,
    /** Foreground window when the acknowledgment was produced. */
    val target: FocusTarget? = null,
    /** Opaque token authorizing input into the window a transcription captured. */
    val targetToken: String? = null,
) {
    companion object {
        fun parse(json: JSONObject): AckMessage? {
            if (json.optString("type") != Wire.TYPE_ACK) return null
            val id = json.optString("id")
            if (id.isEmpty()) return null
            val changed = json.optBoolean("targetChanged", false)
            return AckMessage(
                id = id,
                ok = json.optBoolean("ok", false),
                duplicate = json.optBoolean("duplicate", false),
                error = json.optString("error").ifEmpty { null },
                applied = json.optString("applied").ifEmpty { null },
                elapsedMs = json.optLong("elapsedMs", 0L),
                transcript = json.optString("transcript").ifEmpty { null },
                targetChanged = changed,
                target = if (changed || json.has("target")) FocusTarget.parse(json.optJSONObject("target")) else null,
                targetToken = json.optString("targetToken").ifEmpty { null },
            )
        }
    }
}

data class ErrorMessage(val id: String?, val code: String, val message: String) {
    companion object {
        fun parse(json: JSONObject): ErrorMessage? {
            if (json.optString("type") != Wire.TYPE_ERROR) return null
            return ErrorMessage(
                id = json.optString("id").ifEmpty { null },
                code = json.optString("code"),
                message = json.optString("message"),
            )
        }
    }
}

data class PongMessage(val id: String?, val sentAt: Long) {
    companion object {
        fun parse(json: JSONObject): PongMessage? {
            if (json.optString("type") != Wire.TYPE_PONG) return null
            return PongMessage(
                id = json.optString("id").ifEmpty { null },
                sentAt = json.optLong("sentAt", 0L),
            )
        }
    }
}
