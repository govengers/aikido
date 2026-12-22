package segmented

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/govengers/aikido/internal/voiceactivity"
	"github.com/govengers/aikido/llm"
)

const (
	defaultSampleRate       = 16000
	defaultSilenceThreshold = 500 * time.Millisecond
	// preRoll is the audio before the first loud frame that belongs to the
	// speech: a word starts quieter than the threshold.
	preRoll = 300 * time.Millisecond
	// minimumSpeech is the loud audio a segment needs; less is a click, and
	// models make up words for noise.
	minimumSpeech = 150 * time.Millisecond
	// maximumSegment commits speech that never pauses; a clip model takes
	// about half a minute.
	maximumSegment = 30 * time.Second
	// commitBuffer holds the segments that wait for the server.
	commitBuffer     = 64
	transcriptBuffer = 64
)

var errClosed = errors.New("aikido/segmented: the transcription is over")

// liveTranscription cuts the written audio into segments in Write and
// transcribes them, one request at a time and in order, in run.
type liveTranscription struct {
	client   *Client
	model    string
	language string
	rate     int
	silence  int // bytes of pause that commit a segment; zero commits on Commit only

	commits     chan []byte
	partials    chan []byte // holds the newest speech so far, when run is free
	transcripts chan llm.LiveTranscript
	done        <-chan struct{} // closed once the transcription is over
	cancel      context.CancelFunc
	failure     error // written before transcripts closes

	mutex    sync.Mutex // guards what follows
	activity voiceactivity.Detector
	segment  []byte // the audio of the speech being heard, or the pre-roll
	loud     int    // bytes of speech in segment; zero is no speech yet
	quiet    int    // bytes of pause since the last speech
	sent     int    // length of segment at the last partial
}

// TranscribeLive starts a transcription; the server is first asked once
// speech is heard. The request's Commit is CommitVoiceActivity (empty) or
// CommitManual.
func (c *Client) TranscribeLive(ctx context.Context, request llm.LiveTranscriptionRequest) (llm.LiveTranscription, error) {
	rate := cmp.Or(request.SampleRate, defaultSampleRate)
	commit := cmp.Or(request.Commit, llm.CommitVoiceActivity)
	if rate < 0 || (commit != llm.CommitVoiceActivity && commit != llm.CommitManual) {
		return nil, fmt.Errorf("aikido/segmented: commit strategy %q at %d Hz: %w", request.Commit, rate, llm.ErrInvalidRequest)
	}
	ctx, cancel := context.WithCancel(ctx)
	transcription := &liveTranscription{
		client:      c,
		model:       cmp.Or(request.Model, c.options.Model),
		language:    request.Language,
		rate:        rate,
		commits:     make(chan []byte, commitBuffer),
		partials:    make(chan []byte, 1),
		transcripts: make(chan llm.LiveTranscript, transcriptBuffer),
		done:        ctx.Done(),
		cancel:      cancel,
	}
	if commit == llm.CommitVoiceActivity {
		transcription.silence = transcription.bytesOf(cmp.Or(request.SilenceThreshold, defaultSilenceThreshold))
	}
	go transcription.run(ctx)
	return transcription, nil
}

// over reports whether the transcription ended.
func (t *liveTranscription) over() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// bytesOf is the size of 16-bit mono audio of that duration.
func (t *liveTranscription) bytesOf(duration time.Duration) int {
	return 2 * int(duration*time.Duration(t.rate)/time.Second)
}

// Write takes the next audio, whole samples, a frame of 100 ms or less at a
// time for pauses to be found.
func (t *liveTranscription) Write(audio []byte) error {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.over() {
		return errClosed
	}
	speech := t.activity.Speech(audio)
	t.segment = append(t.segment, audio...)
	switch {
	case speech:
		t.loud += len(audio)
		t.quiet = 0
	case t.loud == 0:
		if excess := len(t.segment) - t.bytesOf(preRoll); excess > 0 {
			t.segment = t.segment[excess:]
		}
		return nil
	default:
		t.quiet += len(audio)
	}
	if (t.silence > 0 && t.quiet >= t.silence) || len(t.segment) >= t.bytesOf(maximumSegment) {
		return t.commit()
	}
	if speech && len(t.segment)-t.sent >= t.bytesOf(t.client.options.PartialInterval) {
		select {
		case t.partials <- append([]byte(nil), t.segment...):
			t.sent = len(t.segment)
		default: // the server is busy: the next frame tries again
		}
	}
	return nil
}

// Commit ends the current segment.
func (t *liveTranscription) Commit() error {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.over() {
		return errClosed
	}
	return t.commit()
}

// commit queues the segment if it holds speech and starts the next one. The
// caller holds the mutex.
func (t *liveTranscription) commit() error {
	segment, loud := t.segment, t.loud
	t.segment, t.loud, t.quiet, t.sent = nil, 0, 0, 0
	select {
	case <-t.partials: // overtaken by this segment
	default:
	}
	if loud < t.bytesOf(minimumSpeech) {
		return nil
	}
	select {
	case t.commits <- segment:
		return nil
	default:
		return fmt.Errorf("aikido/segmented: %d segments wait for the server: %w", commitBuffer, llm.ErrServerError)
	}
}

// run transcribes until the transcription is closed, its context ends or a
// request fails.
func (t *liveTranscription) run(ctx context.Context) {
	defer close(t.transcripts)
	defer t.cancel()
	defer t.recoverPanic()
	for {
		kind, audio := llm.LiveTranscriptCommitted, []byte(nil)
		select {
		case audio = <-t.commits:
		default:
			select {
			case <-ctx.Done():
				return
			case audio = <-t.commits:
			case audio = <-t.partials:
				kind = llm.LiveTranscriptPartial
			}
		}
		text, err := t.client.transcribe(ctx, t.model, t.language, t.rate, audio)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			t.failure = err
			return
		}
		if text == "" {
			continue
		}
		select {
		case t.transcripts <- llm.LiveTranscript{Kind: kind, Text: text}:
		case <-ctx.Done():
			return
		}
	}
}

// recoverPanic ends the transcription with an error instead of crashing the
// consumer's process (CON-001).
func (t *liveTranscription) recoverPanic() {
	if recovered := recover(); recovered != nil {
		t.failure = fmt.Errorf("aikido/segmented: transcription panicked: %v: %w", recovered, llm.ErrServerError)
	}
}

func (t *liveTranscription) Transcripts() <-chan llm.LiveTranscript { return t.transcripts }

func (t *liveTranscription) Err() error { return t.failure }

func (t *liveTranscription) Close() error {
	t.cancel()
	return nil
}
