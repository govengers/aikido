package mistral

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/govengers/aikido/internal/sse"
	"github.com/govengers/aikido/llm"
)

const (
	// textBuffer holds the texts said while the one before is spoken.
	textBuffer = 256
	// audioBuffer holds sound while the consumer is busy; a consumer that
	// stops reading stalls the stream, not the server.
	audioBuffer = 256
	// maximumJoinedBytes bounds the queued texts one request joins; a local
	// server takes up to 4096 bytes.
	maximumJoinedBytes = 1000
	// A delta of two seconds of 32-bit float WAV is some 260 KB of base64.
	initialLineBytes = 64 << 10
	maximumLineBytes = 4 << 20
	// chunkBytes is the most of a chunked answer read at once: a third of a
	// second of sound.
	chunkBytes = 16 << 10
)

// The events of a streamed speech.
const (
	eventAudioDone = "speech.audio.done"
	eventError     = "error"
	streamEnd      = "[DONE]" // some OpenAI-compatible servers end with it
)

// liveSpeech is one reply: a goroutine speaks its texts in order, one
// streamed request at a time.
type liveSpeech struct {
	client *Client
	model  string
	voice  string
	texts  chan string
	audio  chan []byte
	ended  chan struct{} // closed when the speech ended, before audio
	cancel context.CancelFunc
	closed atomic.Bool

	saying   sync.Mutex // guards finished and the sends on texts
	finished bool

	failure error // written before audio closes
}

// SpeakLive starts a speech and returns at once; the first request goes out
// with the first Say. Model and Voice are the dialect's, as for Speak; the
// SampleRate must be zero or SampleRate. Each text, or each run of texts
// queued while the one before was spoken, is one streamed generation, so a
// Say should be whole sentences. The speech ends after Finish and its last
// sound, on Close, or when ctx ends.
func (c *Client) SpeakLive(ctx context.Context, request llm.LiveSpeechRequest) (llm.LiveSpeech, error) {
	if request.SampleRate != 0 && request.SampleRate != SampleRate {
		return nil, fmt.Errorf("aikido/mistral: speech at %d Hz: Voxtral speaks at %d Hz only: %w", request.SampleRate, SampleRate, llm.ErrInvalidRequest)
	}
	ctx, cancel := context.WithCancel(ctx)
	speech := &liveSpeech{
		client: c,
		model:  request.Model,
		voice:  request.Voice,
		texts:  make(chan string, textBuffer),
		audio:  make(chan []byte, audioBuffer),
		ended:  make(chan struct{}),
		cancel: cancel,
	}
	go speech.run(ctx)
	return speech, nil
}

// run speaks the texts until Finish, Close or the end of ctx, or until a
// request fails.
func (s *liveSpeech) run(ctx context.Context) {
	defer close(s.audio)
	defer close(s.ended) // before audio: a Say after the last sound fails
	defer s.cancel()
	defer s.recoverPanic()
	for {
		text, more := s.nextText(ctx)
		if !more {
			s.failure = s.stopReason(ctx, nil)
			return
		}
		if err := s.speak(ctx, text); err != nil {
			s.failure = s.stopReason(ctx, err)
			return
		}
	}
}

// recoverPanic ends the speech with an error instead of crashing the
// consumer's process (CON-001).
func (s *liveSpeech) recoverPanic() {
	if recovered := recover(); recovered != nil {
		s.failure = fmt.Errorf("aikido/mistral: speech panicked: %v: %w", recovered, llm.ErrServerError)
	}
}

// stopReason is what Err reports for a speech that stopped on err: nothing
// once Close stopped it, the end of ctx when that came first, else err.
func (s *liveSpeech) stopReason(ctx context.Context, err error) error {
	switch {
	case s.closed.Load():
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("aikido/mistral: speech: %w", ctx.Err())
	default:
		return err
	}
}

// nextText waits for the next text and joins the texts queued behind it.
// It reports false once Finish was called and every text was taken, or ctx
// ended.
func (s *liveSpeech) nextText(ctx context.Context) (string, bool) {
	var text string
	select {
	case first, open := <-s.texts:
		if !open {
			return "", false
		}
		text = strings.TrimSpace(first)
	case <-ctx.Done():
		return "", false
	}
	for len(text) < maximumJoinedBytes {
		select {
		case next, open := <-s.texts:
			if !open {
				return text, true
			}
			text += " " + strings.TrimSpace(next)
		default:
			return text, true
		}
	}
	return text, true
}

// speak streams one generation of text and hands out its sound. The
// answer is server-sent events (Mistral, voxtral-tts-server) or the audio
// itself, chunked (mlx-audio).
func (s *liveSpeech) speak(ctx context.Context, text string) error {
	body := s.client.newSpeechBody(s.model, s.voice, text, s.client.pcmFormat())
	body.Stream = true
	response, err := s.client.postSpeech(ctx, body)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var decoder pcmDecoder
	hear := func(audio []byte) error {
		sound, err := decoder.decode(audio)
		if err != nil || len(sound) == 0 {
			return err
		}
		return s.deliver(ctx, sound)
	}
	if mediaType(response) == "text/event-stream" {
		err = readStream(response.Body, hear)
	} else {
		err = readChunks(response.Body, hear)
	}
	if err != nil {
		return err
	}
	return decoder.finish()
}

func (s *liveSpeech) deliver(ctx context.Context, sound []byte) error {
	select {
	case s.audio <- sound:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("aikido/mistral: speech: %w", ctx.Err())
	}
}

// Say queues text. It fails after Finish, and once the speech ended.
func (s *liveSpeech) Say(text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	s.saying.Lock()
	defer s.saying.Unlock()
	if s.finished {
		return fmt.Errorf("aikido/mistral: speech: Say after Finish: %w", llm.ErrInvalidRequest)
	}
	select {
	case <-s.ended:
		return s.overError()
	default:
	}
	select {
	case s.texts <- text:
		return nil
	case <-s.ended:
		return s.overError()
	}
}

// overError is the error of a Say to a speech that ended; it wraps the
// failure that ended it, if any. The caller saw ended closed.
func (s *liveSpeech) overError() error {
	return errors.Join(errSpeechOver, s.failure)
}

var errSpeechOver = errors.New("aikido/mistral: the speech is over")

func (s *liveSpeech) Finish() error {
	s.saying.Lock()
	defer s.saying.Unlock()
	if !s.finished {
		s.finished = true
		close(s.texts)
	}
	return nil
}

func (s *liveSpeech) Audio() <-chan []byte { return s.audio }

func (s *liveSpeech) Err() error { return s.failure }

func (s *liveSpeech) Close() error {
	s.closed.Store(true)
	s.cancel()
	return nil
}

// readChunks hands a body of audio to hear as it arrives.
func readChunks(body io.Reader, hear func(audio []byte) error) error {
	buffer := make([]byte, chunkBytes)
	for {
		read, err := body.Read(buffer)
		if read > 0 {
			if hearError := hear(bytes.Clone(buffer[:read])); hearError != nil {
				return hearError
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("aikido/mistral: speech: read: %s: %w", err.Error(), llm.ErrServerError)
		}
	}
}

// streamEvent is the data of one server-sent event of a streamed speech.
// Mistral sends the audio in audio_data, OpenAI-compatible servers in delta
// or audio.
type streamEvent struct {
	Type      string          `json:"type"`
	AudioData string          `json:"audio_data"`
	Delta     string          `json:"delta"`
	Audio     string          `json:"audio"`
	Error     json.RawMessage `json:"error"`
	Message   string          `json:"message"`
}

// readStream hands the audio of each event of a streamed speech to hear, in
// order, until the stream says it is done. A stream that ends before, or
// reports an error, fails with llm.ErrServerError; an event that does not
// decode with llm.ErrInvalidResponse. hear's error ends the reading.
func readStream(body io.Reader, hear func(audio []byte) error) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, initialLineBytes), maximumLineBytes)
	for scanner.Scan() {
		payload, ok := sse.Data(scanner.Text())
		if !ok {
			continue
		}
		done, err := handleEvent(payload, hear)
		if err != nil || done {
			return err
		}
	}
	cause := "the body ended"
	if err := scanner.Err(); err != nil {
		cause = err.Error() // LIB-010: the scanner and transport errors are not part of the API
	}
	return fmt.Errorf("aikido/mistral: speech: stream ended before %s: %s: %w", eventAudioDone, cause, llm.ErrServerError)
}

// handleEvent hears the audio of one event and reports whether the stream
// is done. Events without audio, such as a usage report, are skipped.
func handleEvent(payload string, hear func(audio []byte) error) (bool, error) {
	if payload == streamEnd {
		return true, nil
	}
	var event streamEvent
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		return false, fmt.Errorf("aikido/mistral: speech: event: %s: %w", err.Error(), llm.ErrInvalidResponse)
	}
	switch event.Type {
	case eventAudioDone:
		return true, nil
	case eventError:
		return false, fmt.Errorf("aikido/mistral: speech: %s: %w", eventErrorMessage(event), llm.ErrServerError)
	}
	encoded := cmp.Or(event.AudioData, event.Delta, event.Audio)
	if encoded == "" {
		return false, nil
	}
	audio, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false, fmt.Errorf("aikido/mistral: speech: audio: %s: %w", err.Error(), llm.ErrInvalidResponse)
	}
	return false, hear(audio)
}

// eventErrorMessage is the message of an error event: {"error": {"message":
// ...}}, {"error": "..."} or {"message": ...}.
func eventErrorMessage(event streamEvent) string {
	if len(event.Error) > 0 {
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(event.Error, &nested) == nil && nested.Message != "" {
			return nested.Message
		}
		return jsonText(event.Error)
	}
	return cmp.Or(event.Message, "error event without a message")
}
