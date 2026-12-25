// Package transcribe asks a local speech-to-text engine on the PC to turn a
// recorded WAV file into text. It never uploads audio to a remote service and
// never pastes or types the result itself.
package transcribe

import (
	"context"
	"errors"
)

// ErrNoSpeech means the engine heard no usable speech in the recording.
var ErrNoSpeech = errors.New("no speech was heard in the audio")

// ErrUnsupportedAudio means the engine refused the audio file.
var ErrUnsupportedAudio = errors.New("the audio file is not supported")

// Status describes whether the provider can accept a transcription request.
// It is safe to show to the user and never includes audio or transcript text.
type Status struct {
	Provider  string
	Available bool
	Version   string
	Reason    string
}

// Transcriber is a local file-to-text engine.
type Transcriber interface {
	// Status reports availability and model readiness. It should be cheap
	// enough to call when a phone connects and should never launch or update
	// the engine or download a model.
	Status(ctx context.Context) Status
	// Transcribe returns the transcribed text for wavPath. Implementations must
	// treat the file as read-only and must delete nothing outside the file.
	Transcribe(ctx context.Context, wavPath, language string) (string, error)
}
