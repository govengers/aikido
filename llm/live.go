package llm

import (
	"context"
	"time"
)

// Live speech is the streaming counterpart of Transcribe and SpeechGenerator
// for conversations that must answer within a second: audio is transcribed
// while it is spoken, and a reply is synthesized while it is still being
// written. Both are optional capabilities a provider client implements
// (package llm/elevenlabs does); callers type-assert or take the interface.

// CommitStrategy says what ends a segment of a live transcription.
type CommitStrategy string

const (
	// CommitManual ends a segment only on LiveTranscription.Commit, e.g. on
	// the release of a talk button.
	CommitManual CommitStrategy = "manual"
	// CommitVoiceActivity ends a segment after a pause of
	// LiveTranscriptionRequest.SilenceThreshold.
	CommitVoiceActivity CommitStrategy = "vad"
	// CommitTurnPrediction ends a segment as soon as the model predicts the
	// speaker has finished, or after the pause of CommitVoiceActivity.
	CommitTurnPrediction CommitStrategy = "turn_prediction"
)

// LiveTranscriptionRequest opens one live transcription. Audio is 16-bit
// little-endian mono PCM.
type LiveTranscriptionRequest struct {
	// Model is the provider's realtime model id; empty is the provider default.
	Model string
	// SampleRate of the audio in Hz; zero is 16000.
	SampleRate int
	// Language pins the transcription to one language code ("de"); empty lets
	// the model detect it.
	Language string
	// Commit is the commit strategy; empty is the provider default.
	Commit CommitStrategy
	// SilenceThreshold is the pause that ends a segment under
	// CommitVoiceActivity and CommitTurnPrediction; zero is the provider
	// default.
	SilenceThreshold time.Duration
}

// LiveTranscriptKind tells a running transcript from a final one.
type LiveTranscriptKind string

const (
	// LiveTranscriptPartial is the running transcript of the current segment;
	// each one replaces the one before.
	LiveTranscriptPartial LiveTranscriptKind = "partial"
	// LiveTranscriptCommitted is the final transcript of a segment.
	LiveTranscriptCommitted LiveTranscriptKind = "committed"
)

// LiveTranscript is one result of a live transcription.
type LiveTranscript struct {
	Kind LiveTranscriptKind
	Text string
	// TurnProbability is the model's estimate that the speaker finished, on
	// partials of turn-predicting models; zero otherwise.
	TurnProbability float64
}

// LiveTranscription is one open live transcription. Write and Commit are
// safe for concurrent use.
type LiveTranscription interface {
	// Write sends the next audio.
	Write(audio []byte) error
	// Commit ends the current segment (CommitManual). A segment too short for
	// the provider to commit is dropped without an error.
	Commit() error
	// Transcripts delivers the results in order. It closes when the
	// transcription ends; Err then says why.
	Transcripts() <-chan LiveTranscript
	// Err is nil while the transcription runs and after Close; otherwise the
	// failure that ended it. Read it after Transcripts closed.
	Err() error
	// Close ends the transcription. It is safe to call more than once.
	Close() error
}

// LiveTranscriber opens live transcriptions.
type LiveTranscriber interface {
	TranscribeLive(ctx context.Context, request LiveTranscriptionRequest) (LiveTranscription, error)
}

// LiveSpeechRequest opens one live speech. The audio is 16-bit little-endian
// mono PCM.
type LiveSpeechRequest struct {
	// Model is the provider's streaming text-to-speech model; empty is the
	// provider default.
	Model string
	// Voice is the provider's voice id. Required by most providers.
	Voice string
	// SampleRate of the audio in Hz; zero is 24000.
	SampleRate int
}

// LiveSpeech is one reply spoken while it is written.
type LiveSpeech interface {
	// Say appends text to what is spoken. The first text is spoken at once;
	// later text may be held by the provider for natural intonation until
	// Finish.
	Say(text string) error
	// Finish says no more text follows. Audio closes after the last chunk.
	Finish() error
	// Audio delivers the sound in order, each chunk whole samples. It closes
	// when the speech ended; Err then says whether it is complete.
	Audio() <-chan []byte
	// Err is nil for a complete or closed speech; otherwise the failure that
	// ended it. Read it after Audio closed.
	Err() error
	// Close stops the speech at once, e.g. when the listener interrupts. It
	// is safe to call more than once.
	Close() error
}

// LiveSpeaker opens live speeches.
type LiveSpeaker interface {
	SpeakLive(ctx context.Context, request LiveSpeechRequest) (LiveSpeech, error)
}
