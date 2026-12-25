package server

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/tonbiattack/instant-mic/internal/input"
	"github.com/tonbiattack/instant-mic/internal/protocol"
	"github.com/tonbiattack/instant-mic/internal/transcribe"
)

// transcribeTimeout bounds one local transcription. A 30-second recording on a
// CPU-only model can take a while, but the user must get control back if the
// engine hangs.
const transcribeTimeout = 120 * time.Second

// transcribeSession is the state captured when a phone starts a local
// transcription. Only a token issued for the foreground window at this moment
// may type the result, so a focus change during transcription is detectable.
type transcribeSession struct {
	id       string
	language string
	targetID string
	token    string
	running  bool
	cancel   context.CancelFunc
}

func focusTargetOf(status input.Status) protocol.FocusTarget {
	return protocol.FocusTarget{
		Title:    status.Title,
		Process:  status.Process,
		Ready:    status.HasFocus,
		Elevated: status.Elevated,
	}
}

func (c *conn) cancelSessionLocked() {
	if c.session == nil {
		return
	}
	if c.session.cancel != nil {
		c.session.cancel()
	}
	c.session = nil
}

// handleTranscribe begins a local transcription session and returns an opaque
// token bound to the foreground window it captured. No engine is started and
// no model is downloaded here.
func (c *conn) handleTranscribe(data []byte) {
	msg, err := protocol.DecodeTranscribe(data)
	if err != nil {
		_ = c.send(protocol.Error{Type: protocol.TypeError, Code: "bad_transcribe", Message: err.Error()})
		return
	}
	res := c.srv.dedupe.Do(msg.ID, func() AckResult {
		start := time.Now()
		status := c.srv.inserter.Status()
		if !status.HasFocus {
			return AckResult{OK: false, Error: "入力先のウィンドウがありません"}
		}
		if status.Elevated {
			return AckResult{OK: false, Error: "管理者権限のウィンドウには入力できません"}
		}
		if status.TargetID == "" {
			return AckResult{OK: false, Error: "入力先のウィンドウを確認できません"}
		}
		token := c.tokens.issue(status.TargetID)
		target := focusTargetOf(status)

		c.transcribeMu.Lock()
		c.cancelSessionLocked()
		c.session = &transcribeSession{
			id:       msg.ID,
			language: msg.Language,
			targetID: status.TargetID,
			token:    token,
		}
		c.transcribeMu.Unlock()

		return AckResult{
			OK:          true,
			Applied:     "transcribe",
			ElapsedMS:   time.Since(start).Milliseconds(),
			Target:      &target,
			TargetToken: token,
		}
	})
	c.replyFrom(msg.ID, res)
}

// handleAudio runs local transcription of one bounded PCM recording on its
// own goroutine so a transcribeCancel can interrupt a slow engine while the
// connection's read loop keeps reading.
func (c *conn) handleAudio(data []byte) {
	msg, err := protocol.DecodeAudio(data)
	if err != nil {
		_ = c.send(protocol.Error{Type: protocol.TypeError, Code: "bad_audio", Message: err.Error()})
		return
	}
	// Transcription runs off the read loop: a slow local engine would
	// otherwise block the connection and make transcribeCancel unreachable.
	go func() {
		res := c.srv.dedupe.Do(msg.ID, func() AckResult {
			start := time.Now()
			res := c.transcribeAudio(msg)
			res.ElapsedMS = time.Since(start).Milliseconds()
			return res
		})
		c.replyFrom(msg.ID, res)
	}()
}

func (c *conn) transcribeAudio(msg protocol.Audio) AckResult {
	if c.srv.transcriber == nil {
		return AckResult{OK: false, Error: "PC側の文字起こしは利用できません"}
	}
	// The provider reports availability from cached model state; refusing here
	// keeps a stale phone from launching an unprepared engine.
	if st := c.srv.transcriber.Status(context.Background()); !st.Available {
		reason := strings.TrimSpace(st.Reason)
		if reason == "" {
			reason = "PC側の文字起こしは利用できません"
		}
		return AckResult{OK: false, Error: reason}
	}

	c.transcribeMu.Lock()
	session := c.session
	if session == nil || session.id != msg.TranscribeID {
		c.transcribeMu.Unlock()
		return AckResult{OK: false, Error: "文字起こしの開始情報が見つかりません。録音をやり直してください"}
	}
	if session.running {
		c.transcribeMu.Unlock()
		return AckResult{OK: false, Error: "この録音はすでに文字起こし中です"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), transcribeTimeout)
	session.running = true
	session.cancel = cancel
	language := session.language
	targetID := session.targetID
	token := session.token
	sessionID := session.id
	c.transcribeMu.Unlock()

	defer func() {
		cancel()
		c.transcribeMu.Lock()
		if c.session != nil && c.session.id == sessionID {
			c.session.running = false
			c.session.cancel = nil
			// Keep the session so the token issued at begin stays inspectable
			// and a duplicate audio message still finds its session.
		}
		c.transcribeMu.Unlock()
	}()

	// One slow engine at a time; cancellation while waiting is respected.
	select {
	case c.srv.transcribeQueue <- struct{}{}:
		defer func() { <-c.srv.transcribeQueue }()
	case <-ctx.Done():
		return transcribeFailure(ctx, ctx.Err())
	}

	wavPath, err := writeTempWAV(msg.PCM)
	if err != nil {
		c.srv.emit("warn", "文字起こし用の一時ファイルを作成できませんでした")
		return AckResult{OK: false, Error: "文字起こし用の一時ファイルを作成できませんでした"}
	}
	// The recording is deleted on every path: success, error and cancel.
	defer func() {
		if err := os.Remove(wavPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			c.srv.emit("warn", "文字起こし用の一時ファイルを削除できませんでした")
		}
	}()

	text, err := c.srv.transcriber.Transcribe(ctx, wavPath, language)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			c.srv.emit("warn", "文字起こしがタイムアウトしました")
		} else if !errors.Is(ctx.Err(), context.Canceled) {
			c.srv.emit("warn", "文字起こしに失敗しました: "+err.Error())
		}
		return transcribeFailure(ctx, err)
	}

	status := c.srv.inserter.Status()
	target := focusTargetOf(status)
	changed := !status.HasFocus || status.TargetID == "" || status.TargetID != targetID
	return AckResult{
		OK:            true,
		Applied:       "transcript",
		Transcript:    text,
		TargetChanged: changed,
		Target:        &target,
		TargetToken:   token,
	}
}

func transcribeFailure(ctx context.Context, err error) AckResult {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return AckResult{OK: false, Error: "文字起こしがタイムアウトしました"}
	case errors.Is(ctx.Err(), context.Canceled):
		return AckResult{OK: false, Error: "文字起こしを中断しました"}
	case errors.Is(err, transcribe.ErrNoSpeech):
		return AckResult{OK: false, Error: "音声が聞き取れませんでした"}
	case errors.Is(err, transcribe.ErrUnsupportedAudio):
		return AckResult{OK: false, Error: "音声ファイルを文字起こしできませんでした"}
	default:
		return AckResult{OK: false, Error: "PC側で文字起こしに失敗しました"}
	}
}

func (c *conn) handleTranscribeCancel(data []byte) {
	msg, err := protocol.DecodeTranscribeCancel(data)
	if err != nil {
		_ = c.send(protocol.Error{Type: protocol.TypeError, Code: "bad_cancel", Message: err.Error()})
		return
	}
	res := c.srv.dedupe.Do(msg.ID, func() AckResult {
		c.transcribeMu.Lock()
		session := c.session
		if session == nil || session.id != msg.TranscribeID {
			c.transcribeMu.Unlock()
			return AckResult{OK: true, Applied: "cancel"}
		}
		cancel := session.cancel
		c.session = nil
		c.transcribeMu.Unlock()
		if cancel != nil {
			cancel()
		}
		return AckResult{OK: true, Applied: "cancel"}
	})
	c.replyFrom(msg.ID, res)
}

// writeTempWAV wraps PCM16 mono 16 kHz data in a WAV file created with owner-
// only permissions. The caller removes the file.
func writeTempWAV(pcm []byte) (string, error) {
	f, err := os.CreateTemp("", "instant-mic-*.wav")
	if err != nil {
		return "", err
	}
	name := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(name)
	}
	header := make([]byte, 44)
	copy(header[0:], "RIFF")
	binary.LittleEndian.PutUint32(header[4:], uint32(36+len(pcm)))
	copy(header[8:], "WAVE")
	copy(header[12:], "fmt ")
	binary.LittleEndian.PutUint32(header[16:], 16)
	binary.LittleEndian.PutUint16(header[20:], 1) // PCM
	binary.LittleEndian.PutUint16(header[22:], uint16(protocol.AudioChannels))
	binary.LittleEndian.PutUint32(header[24:], uint32(protocol.AudioSampleRate))
	bytesPerFrame := protocol.AudioChannels * (protocol.AudioBits / 8)
	binary.LittleEndian.PutUint32(header[28:], uint32(protocol.AudioSampleRate*bytesPerFrame))
	binary.LittleEndian.PutUint16(header[32:], uint16(bytesPerFrame))
	binary.LittleEndian.PutUint16(header[34:], uint16(protocol.AudioBits))
	copy(header[36:], "data")
	binary.LittleEndian.PutUint32(header[40:], uint32(len(pcm)))

	if _, err := f.Write(header); err != nil {
		cleanup()
		return "", err
	}
	if _, err := f.Write(pcm); err != nil {
		cleanup()
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}
