package elevenlabs

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/govengers/aikido/llm"
)

// transcriptionMessage is a message of the realtime speech-to-text socket,
// either way.
type transcriptionMessage struct {
	Type            string  `json:"message_type"`
	Audio           string  `json:"audio_base_64,omitempty"`
	Commit          bool    `json:"commit,omitempty"`
	SampleRate      int     `json:"sample_rate,omitempty"`
	Text            string  `json:"text,omitempty"`
	TurnProbability float64 `json:"turn_probability,omitempty"`
	Error           string  `json:"error,omitempty"`
}

const (
	messageAudioChunk      = "input_audio_chunk"
	messageSessionStarted  = "session_started"
	messagePartial         = "partial_transcript"
	messageCommitted       = "committed_transcript"
	messageCommittedTimed  = "committed_transcript_with_timestamps"
	messageCommitThrottled = "commit_throttled"
)

// minimumCommittedSeconds is the least audio the API commits; it refuses a
// shorter segment with commit_throttled.
const minimumCommittedSeconds = 0.3

// transcription is one live transcription on its own socket.
type transcription struct {
	connection  *websocket.Conn
	sampleRate  int
	writes      sync.Mutex
	uncommitted atomic.Int64 // audio bytes since the last commit
	transcripts chan llm.LiveTranscript
	closed      atomic.Bool
	done        chan struct{} // closed by Close: the reader stops delivering
	closeOnce   sync.Once
	failure     error // read after transcripts closed
}

// TranscribeLive opens a live transcription and returns once the API
// accepted the session.
func (c *Client) TranscribeLive(ctx context.Context, request llm.LiveTranscriptionRequest) (llm.LiveTranscription, error) {
	parameters := transcriptionParameters(request)
	connection, err := c.dial(ctx, "/v1/speech-to-text/realtime", parameters)
	if err != nil {
		return nil, err
	}
	if err := awaitSession(connection); err != nil {
		_ = connection.Close()
		return nil, err
	}
	stream := &transcription{
		connection:  connection,
		sampleRate:  sampleRateOr(request.SampleRate, DefaultInputSampleRate),
		transcripts: make(chan llm.LiveTranscript, channelBuffer),
		done:        make(chan struct{}),
	}
	go stream.read()
	return stream, nil
}

func transcriptionParameters(request llm.LiveTranscriptionRequest) url.Values {
	model := request.Model
	if model == "" {
		model = DefaultTranscriptionModel
	}
	parameters := url.Values{
		"model_id":     {model},
		"audio_format": {"pcm_" + strconv.Itoa(sampleRateOr(request.SampleRate, DefaultInputSampleRate))},
	}
	if request.Commit != "" {
		parameters.Set("commit_strategy", string(request.Commit))
	}
	if request.SilenceThreshold > 0 {
		parameters.Set("vad_silence_threshold_secs", strconv.FormatFloat(request.SilenceThreshold.Seconds(), 'f', 3, 64))
	}
	if request.Language != "" {
		parameters.Set("language_code", request.Language)
	}
	return parameters
}

func sampleRateOr(sampleRate, fallback int) int {
	if sampleRate > 0 {
		return sampleRate
	}
	return fallback
}

// awaitSession reads the session's first message: the API's yes, or its
// refusal (a wrong key, an exhausted quota, an unknown model).
func awaitSession(connection *websocket.Conn) error {
	if err := connection.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return fmt.Errorf("aikido/elevenlabs: transcription: %w", err)
	}
	var first transcriptionMessage
	if err := connection.ReadJSON(&first); err != nil {
		return fmt.Errorf("aikido/elevenlabs: transcription: no session: %w", err)
	}
	if first.Type != messageSessionStarted {
		return fmt.Errorf("aikido/elevenlabs: transcription refused: %s %s: %w", first.Type, first.Error, llm.ErrInvalidRequest)
	}
	return connection.SetReadDeadline(time.Time{})
}

// read is the socket's one reader; it ends when the socket does.
func (t *transcription) read() {
	defer close(t.transcripts)
	for {
		var message transcriptionMessage
		if err := t.connection.ReadJSON(&message); err != nil {
			if !t.closed.Load() {
				t.failure = fmt.Errorf("aikido/elevenlabs: transcription ended: %w", err)
			}
			return
		}
		if failure := t.take(message); failure != nil {
			t.failure = failure
			_ = t.connection.Close()
			return
		}
	}
}

// take handles one message of the API and returns the failure that ends the
// transcription, if it is one.
func (t *transcription) take(message transcriptionMessage) error {
	switch message.Type {
	case messagePartial:
		if message.Text != "" { // an empty partial is the API's keepalive
			t.deliver(llm.LiveTranscript{Kind: llm.LiveTranscriptPartial, Text: message.Text, TurnProbability: message.TurnProbability})
		}
	case messageCommitted, messageCommittedTimed:
		t.deliver(llm.LiveTranscript{Kind: llm.LiveTranscriptCommitted, Text: message.Text})
	case messageSessionStarted, messageCommitThrottled:
		// a segment too short to commit is dropped, as Commit promises
	default:
		if message.Error != "" {
			return fmt.Errorf("aikido/elevenlabs: transcription: %s: %s", message.Type, message.Error)
		}
	}
	return nil
}

// deliver hands a result to the consumer unless the transcription was closed.
func (t *transcription) deliver(transcript llm.LiveTranscript) {
	select {
	case t.transcripts <- transcript:
	case <-t.done:
	}
}

func (t *transcription) Write(audio []byte) error {
	t.uncommitted.Add(int64(len(audio)))
	return t.send(transcriptionMessage{Type: messageAudioChunk, Audio: base64.StdEncoding.EncodeToString(audio), SampleRate: t.sampleRate})
}

func (t *transcription) Commit() error {
	minimum := int64(float64(t.sampleRate*2) * minimumCommittedSeconds)
	if t.uncommitted.Swap(0) < minimum {
		return nil
	}
	return t.send(transcriptionMessage{Type: messageAudioChunk, Commit: true, SampleRate: t.sampleRate})
}

func (t *transcription) Transcripts() <-chan llm.LiveTranscript { return t.transcripts }

func (t *transcription) Err() error { return t.failure }

func (t *transcription) Close() error {
	t.closeOnce.Do(func() {
		t.closed.Store(true)
		close(t.done)
		_ = t.connection.Close()
	})
	return nil
}

func (t *transcription) send(message transcriptionMessage) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	if err := writeJSON(t.connection, message); err != nil {
		return fmt.Errorf("aikido/elevenlabs: transcription: send: %w", err)
	}
	return nil
}
