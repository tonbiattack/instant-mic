package com.tonbiattack.instantmic.speech

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import com.tonbiattack.instantmic.protocol.Wire
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import java.io.ByteArrayOutputStream

/**
 * Records microphone PCM16 (16 kHz, mono) in memory for PC-side transcription.
 *
 * Nothing is written to a file and recording only runs while the screen's
 * foreground recorder is open: the owner stops or cancels it when the activity
 * leaves the foreground. The byte count is capped at the protocol limit
 * ([Wire.AUDIO_MAX_BYTES], 30 seconds), and the owner is told as soon as the
 * cap is reached so it can stop automatically.
 */
class HexRecorder {

    private var record: AudioRecord? = null
    private var loop: Job? = null
    private val data = ByteArrayOutputStream()
    @Volatile private var stopRequested = false
    @Volatile private var discard = false
    @Volatile private var started = false

    /** True while the microphone is open. */
    val isRecording: Boolean
        get() = started && !stopRequested

    /**
     * Opens the microphone and begins collecting audio on [scope].
     *
     * [onLimitReached] is called on the main dispatcher once the 30-second
     * protocol cap has been reached; the recorder stops itself at that point and
     * the caller should finish the same way as a manual stop.
     */
    @SuppressLint("MissingPermission")
    fun start(scope: CoroutineScope, onLimitReached: () -> Unit): Boolean {
        if (started) return false
        val minBuffer = AudioRecord.getMinBufferSize(
            Wire.AUDIO_SAMPLE_RATE,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
        )
        if (minBuffer <= 0) return false
        val recorder = try {
            AudioRecord(
                MediaRecorder.AudioSource.MIC,
                Wire.AUDIO_SAMPLE_RATE,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
                maxOf(minBuffer, 3200),
            )
        } catch (e: Exception) {
            return false
        }
        if (recorder.state != AudioRecord.STATE_INITIALIZED) {
            recorder.release()
            return false
        }
        record = recorder
        started = true
        stopRequested = false
        discard = false
        data.reset()
        loop = scope.launch(Dispatchers.IO) {
            val buffer = ByteArray(maxOf(minBuffer, 3200))
            try {
                recorder.startRecording()
                var limitHit = false
                while (!stopRequested) {
                    val read = recorder.read(buffer, 0, buffer.size)
                    if (read <= 0) {
                        if (read < 0) break
                        continue
                    }
                    val room = Wire.AUDIO_MAX_BYTES - data.size()
                    if (room <= 0) {
                        limitHit = true
                        break
                    }
                    val take = minOf(read, room)
                    data.write(buffer, 0, take)
                    if (take < read || data.size() >= Wire.AUDIO_MAX_BYTES) {
                        limitHit = true
                        break
                    }
                }
                if (limitHit && !stopRequested) {
                    scope.launch(Dispatchers.Main) { onLimitReached() }
                }
            } catch (e: Exception) {
                // Leave whatever was captured; stop() reports an empty result
                // when nothing usable arrived.
            } finally {
                try {
                    recorder.stop()
                } catch (e: Exception) {
                    // Already stopped or never started.
                }
            }
        }
        return true
    }

    /**
     * Stops recording and returns the captured PCM16 bytes, or null when
     * nothing usable was captured or the recording was discarded.
     */
    suspend fun stop(): ByteArray? {
        if (!started) return null
        stopRequested = true
        loop?.join()
        releaseResources()
        val result = if (discard || data.size() == 0) null else data.toByteArray()
        started = false
        return result
    }

    /** Discards the recording without returning audio. */
    suspend fun cancel() {
        discard = true
        if (started) stopRequested = true
        loop?.join()
        releaseResources()
        started = false
    }

    /** Releases the microphone immediately (used from non-suspending teardown). */
    fun cancelNow() {
        discard = true
        stopRequested = true
        loop?.cancel()
        loop = null
        releaseResources()
        started = false
    }

    /** Releases the microphone and drops any recorded audio (ViewModel teardown). */
    fun release() {
        cancelNow()
    }

    private fun releaseResources() {
        val recorder = record
        record = null
        if (recorder != null) {
            try {
                recorder.stop()
            } catch (e: Exception) {
                // Not recording.
            }
            try {
                recorder.release()
            } catch (e: Exception) {
                // Already released.
            }
        }
        loop = null
    }
}
