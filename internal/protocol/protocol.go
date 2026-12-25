// Package protocol defines the messages exchanged between the Android client
// and the Windows receiver.
//
// The wire format is JSON over a WebSocket. Each client operation carries a
// unique ID so the receiver can acknowledge it and refuse to execute a retried
// operation twice.
package protocol

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"
)

// Version is the protocol version. Bump it on breaking changes.
const Version = 1

// Message types.
const (
	TypeAuth              = "auth"
	TypeReady             = "ready"
	TypeText              = "text"
	TypeKey               = "key"
	TypeErase             = "erase"
	TypePing              = "ping"
	TypePong              = "pong"
	TypeAck               = "ack"
	TypeError             = "error"
	TypeTranscribe        = "transcribe"
	TypeAudio             = "audio"
	TypeTranscribeCancel  = "transcribeCancel"
)

// MaxIDLen bounds an operation ID.
const MaxIDLen = 64

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Envelope is the common shape of every message. Unknown fields are ignored so
// newer clients can add metadata without breaking older receivers.
type Envelope struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

// Auth is the first message on a connection. It carries the per-device token
// issued during pairing, never the pairing code.
type Auth struct {
	Type       string `json:"type"`
	Protocol   int    `json:"protocol"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName,omitempty"`
	Token      string `json:"token"`
	// ClientVersion is informational only.
	ClientVersion string `json:"clientVersion,omitempty"`
}

// Ready confirms authentication.
type Ready struct {
	Type        string `json:"type"`
	Protocol    int    `json:"protocol"`
	ServerName  string `json:"serverName"`
	ServerID    string `json:"serverId"`
	ServerTime  int64  `json:"serverTime"`
	DeviceID    string `json:"deviceId"`
	CommandPref string `json:"commandPrefix"`
	// Target describes the window the receiver is about to type into, so the
	// phone can show it instead of making the user guess. It is advisory: the
	// focus may change at any moment, so the receiver re-checks before typing.
	Target FocusTarget `json:"target"`
	// Transcriber reports whether the PC can transcribe recorded audio locally.
	// Older receivers omit it; the phone treats that as unavailable and keeps
	// using Android speech recognition.
	Transcriber TranscriberStatus `json:"transcriber"`
}

// TranscriberStatus describes the PC-side local transcription provider. It is
// safe to show to the user and never contains audio or transcript text.
type TranscriberStatus struct {
	Provider  string `json:"provider,omitempty"`
	Available bool   `json:"available"`
	Version   string `json:"version,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// FocusTarget is the foreground window at the moment the connection was
// accepted. Empty fields mean the receiver could not identify one.
type FocusTarget struct {
	Title   string `json:"title,omitempty"`
	Process string `json:"process,omitempty"`
	// Ready is false when no window has keyboard focus, so typing would fail.
	Ready bool `json:"ready"`
	// Elevated is true when the target refuses input from a non-elevated
	// process; the phone shows this so the user is not left guessing.
	Elevated bool `json:"elevated,omitempty"`
}

// Text asks the receiver to type literal Unicode text into the focused window.
type Text struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Text string `json:"text"`
	// Literal marks text that must be typed as-is, never interpreted as a
	// voice command. Clients set it for settled phrases typed while the user is
	// still speaking, so a half-heard utterance can never press Enter or
	// Backspace on the PC.
	Literal bool `json:"literal,omitempty"`
	// TargetToken, when set, requires the foreground window to be the same one
	// captured when a local transcription began. An empty token keeps the
	// existing behavior for Android speech recognition.
	TargetToken string `json:"targetToken,omitempty"`
}

// Key asks the receiver to press a validated key sequence.
type Key struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Key  string `json:"key"`
	// Count repeats the sequence 1-5 times (optional, defaults to 1).
	Count int `json:"count,omitempty"`
	// TargetToken is checked like Text.TargetToken when set.
	TargetToken string `json:"targetToken,omitempty"`
}

// Ping is a keepalive and round-trip measurement request.
type Ping struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// SentAt is the client clock in milliseconds, echoed back in the pong.
	SentAt int64 `json:"sentAt,omitempty"`
}

// Erase asks the receiver to remove the most recent text insertion.
//
// It is a separate message rather than a burst of Backspace key operations so
// the receiver can verify the count, refuse when nothing was typed, and keep the
// normal key allowlist (with its 5-step repeat cap) untouched.
type Erase struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Count is the number of characters to delete, 1..MaxEraseCount.
	Count int `json:"count"`
	// TargetToken is checked like Text.TargetToken when set.
	TargetToken string `json:"targetToken,omitempty"`
}

// Pong answers a ping.
type Pong struct {
	Type   string `json:"type"`
	ID     string `json:"id,omitempty"`
	SentAt int64  `json:"sentAt,omitempty"`
	RecvAt int64  `json:"recvAt,omitempty"`
}

// Ack reports the result of a text or key operation. Duplicate means the ID had
// already been executed and was deliberately not executed a second time.
type Ack struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	OK        bool   `json:"ok"`
	Duplicate bool   `json:"duplicate,omitempty"`
	Error     string `json:"error,omitempty"`
	// ElapsedMS is the receiver-side execution time for latency measurement.
	ElapsedMS int64 `json:"elapsedMs,omitempty"`
	// Applied describes what happened, e.g. "text" or "enter".
	Applied string `json:"applied,omitempty"`
	// Transcript carries the raw text from a completed local transcription.
	Transcript string `json:"transcript,omitempty"`
	// TargetChanged is set when the foreground window moved while the audio
	// was being transcribed; the receiver did not type anything.
	TargetChanged bool `json:"targetChanged,omitempty"`
	// Target is the foreground window at the time the acknowledgment was
	// produced, so the phone can show what changed.
	Target *FocusTarget `json:"target,omitempty"`
	// TargetToken authorizes a follow-up operation against the same window that
	// was captured when the transcription began. It is opaque to the client.
	TargetToken string `json:"targetToken,omitempty"`
}

// Transcribe starts a local transcription session. The receiver captures the
// foreground window at this moment and never starts an engine or downloads a
// model just because this message arrived.
type Transcribe struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Language is an optional BCP-47-like tag; empty means Japanese.
	Language string `json:"language,omitempty"`
}

// Audio carries one bounded PCM16 recording to the receiver. The receiver wraps
// it into a temporary WAV file, transcribes it locally, and deletes the file
// immediately afterwards. The decoded bytes live in PCM and are never logged.
type Audio struct {
	Type         string `json:"type"`
	ID           string `json:"id"`
	TranscribeID string `json:"transcribeId"`
	SampleRate   int    `json:"sampleRate"`
	Channels     int    `json:"channels"`
	Bits         int    `json:"bits"`
	Data         string `json:"data"`
	// PCM is the decoded audio, filled by DecodeAudio.
	PCM []byte `json:"-"`
}

// Audio format limits shared with the Android client. Only monaural 16 kHz
// PCM16 is accepted; a recording longer than 30 seconds is refused.
const (
	AudioSampleRate = 16000
	AudioChannels   = 1
	AudioBits       = 16
	MaxAudioSeconds = 30
	MaxAudioBytes   = AudioSampleRate * AudioChannels * (AudioBits / 8) * MaxAudioSeconds
)

// TranscribeCancel abandons a recording session or an in-flight transcription.
type TranscribeCancel struct {
	Type         string `json:"type"`
	ID           string `json:"id"`
	TranscribeID string `json:"transcribeId"`
}

// Error is a connection or protocol level error. It may carry the operation ID
// when it relates to one.
type Error struct {
	Type    string `json:"type"`
	ID      string `json:"id,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidID reports whether id is an acceptable operation ID.
func ValidID(id string) bool {
	return idPattern.MatchString(id)
}

// DecodeText validates and decodes a text message.
func DecodeText(data []byte) (Text, error) {
	var m Text
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeText {
		return m, errors.New("not a text message")
	}
	if !ValidID(m.ID) {
		return m, errors.New("missing or invalid id")
	}
	if m.Text == "" {
		return m, errors.New("empty text")
	}
	if !utf8.ValidString(m.Text) {
		return m, errors.New("text is not valid UTF-8")
	}
	return m, nil
}

// DecodeKey validates and decodes a key message. The key name itself is checked
// against the supported set by the caller so this package stays transport-only.
func DecodeKey(data []byte) (Key, error) {
	var m Key
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeKey {
		return m, errors.New("not a key message")
	}
	if !ValidID(m.ID) {
		return m, errors.New("missing or invalid id")
	}
	if m.Key == "" {
		return m, errors.New("missing key")
	}
	if m.Count < 0 || m.Count > 5 {
		return m, errors.New("count out of range")
	}
	return m, nil
}

// MaxEraseCount bounds a single undo so a malformed message cannot delete an
// arbitrary amount of the user's text. It matches the text length limit.
const MaxEraseCount = 4000

// DecodeErase validates and decodes an erase message.
func DecodeErase(data []byte) (Erase, error) {
	var m Erase
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeErase {
		return m, errors.New("not an erase message")
	}
	if !ValidID(m.ID) {
		return m, errors.New("missing or invalid id")
	}
	if m.Count < 1 || m.Count > MaxEraseCount {
		return m, errors.New("count out of range")
	}
	return m, nil
}

// DecodeTranscribe validates and decodes a transcribe begin message.
func DecodeTranscribe(data []byte) (Transcribe, error) {
	var m Transcribe
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeTranscribe {
		return m, errors.New("not a transcribe message")
	}
	if !ValidID(m.ID) {
		return m, errors.New("missing or invalid id")
	}
	if m.Language == "" {
		m.Language = "ja"
	}
	if !validLanguage(m.Language) {
		return m, errors.New("invalid language")
	}
	return m, nil
}

// DecodeAudio validates and decodes an audio message. The base64 payload is
// decoded only after the format and size limits are checked.
func DecodeAudio(data []byte) (Audio, error) {
	var m Audio
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeAudio {
		return m, errors.New("not an audio message")
	}
	if !ValidID(m.ID) || !ValidID(m.TranscribeID) {
		return m, errors.New("missing or invalid id")
	}
	if m.SampleRate != AudioSampleRate || m.Channels != AudioChannels || m.Bits != AudioBits {
		return m, errors.New("unsupported audio format")
	}
	if m.Data == "" {
		return m, errors.New("empty audio")
	}
	pcm, err := base64.StdEncoding.DecodeString(m.Data)
	if err != nil {
		return m, errors.New("invalid audio encoding")
	}
	if len(pcm) == 0 {
		return m, errors.New("empty audio")
	}
	if len(pcm)%(AudioBits/8) != 0 {
		return m, errors.New("misaligned audio")
	}
	if len(pcm) > MaxAudioBytes {
		return m, errors.New("audio is too long")
	}
	m.PCM = pcm
	return m, nil
}

// DecodeTranscribeCancel validates and decodes a transcription cancel request.
func DecodeTranscribeCancel(data []byte) (TranscribeCancel, error) {
	var m TranscribeCancel
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeTranscribeCancel {
		return m, errors.New("not a transcribeCancel message")
	}
	if !ValidID(m.ID) || !ValidID(m.TranscribeID) {
		return m, errors.New("missing or invalid id")
	}
	return m, nil
}

var languagePattern = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})?$`)

func validLanguage(tag string) bool { return languagePattern.MatchString(tag) }

// DecodeAuth validates and decodes an auth message.
func DecodeAuth(data []byte) (Auth, error) {
	var m Auth
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("invalid JSON: %w", err)
	}
	if m.Type != TypeAuth {
		return m, errors.New("first message must be auth")
	}
	if m.Protocol != Version {
		return m, fmt.Errorf("unsupported protocol version %d", m.Protocol)
	}
	if m.DeviceID == "" || len(m.DeviceID) > 128 {
		return m, errors.New("missing or invalid deviceId")
	}
	if m.Token == "" {
		return m, errors.New("missing token")
	}
	return m, nil
}
