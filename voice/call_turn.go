package voice

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/govengers/aikido/agent"
	"github.com/govengers/aikido/llm"
)

// CallEventKind identifies a CallEvent.
type CallEventKind string

// The kinds of CallEvent; CallEvent lists the fields each one sets.
const (
	EventPartial      CallEventKind = "partial"
	EventUtterance    CallEventKind = "utterance"
	EventReplyText    CallEventKind = "reply_text"
	EventReplyAudio   CallEventKind = "reply_audio"
	EventReplyTool    CallEventKind = "reply_tool"
	EventReplyResult  CallEventKind = "reply_tool_result"
	EventPause        CallEventKind = "pause"
	EventResume       CallEventKind = "resume"
	EventInterrupted  CallEventKind = "interrupted"
	EventTurnDecision CallEventKind = "turn_decision"
	EventTurnEnd      CallEventKind = "turn_end"
	EventCallError    CallEventKind = "call_error"
)

// CallEvent is one item of a Call's stream.
//
//   - EventPartial: Text is the caller's running transcript, each replacing
//     the one before.
//   - EventUtterance: Text is the caller's finished turn, answered by Turn.
//   - EventReplyText: Text is the next piece of Turn's reply.
//   - EventReplyAudio: Audio is the next sound of Turn's reply, PCM at
//     CallOptions.Speech's sample rate.
//   - EventReplyTool, EventReplyResult: ToolCall, ToolResult of Turn's
//     agent run. A long tool call is where a v2 narrator would speak.
//   - EventPause: the caller talks over Turn; hold its playback.
//   - EventResume: it was a backchannel or noise; play Turn on.
//   - EventInterrupted: Turn was stopped; drop what is not played yet.
//   - EventTurnDecision: the caller paused after Text; Confidence is the
//     estimate that the turn is over (Words the TurnJudge's from the words,
//     Prosody the transcriber's from the sound, 0 without one), Wait how
//     long the reply to it is held for more words. EventUtterance follows once the hold
//     passed in silence and the turn is answered.
//   - EventTurnEnd: Turn ran to its end; EndReason and Timing are set.
//   - EventCallError: Err; with Turn set only that turn failed, without the
//     call ended (Events closes next).
type CallEvent struct {
	Kind       CallEventKind
	Turn       int
	Text       string
	Audio      []byte
	ToolCall   *llm.ToolCall
	ToolResult *agent.ToolResult
	EndReason  agent.EndReason
	Timing     *TurnTiming
	Confidence float64
	Words      float64
	Prosody    float64
	Wait       time.Duration
	Err        error
}

// TurnTiming is how fast a turn answered, measured from the moment the
// caller's turn was committed (the greeting: from the start). Zero means it
// did not happen.
type TurnTiming struct {
	FirstText  time.Duration
	FirstAudio time.Duration
	Total      time.Duration
	// Wait is how long the reply was held for more words.
	Wait time.Duration
}

// turnResult is what a turn reports to the call's loop.
type turnResult struct {
	turn     *callTurn
	reason   agent.EndReason
	messages []llm.Message // the reply, tool calls included
	err      error
}

// callTurn is one reply of the call: the agent's run and its speech.
type callTurn struct {
	call      *Call
	number    int
	utterance string // empty for the greeting and prompts
	started   time.Time
	cancel    context.CancelFunc
	booked    bool // the history keeps it: not a prompt

	// owned by the call's loop
	finishedEstimate float64       // the TurnJudge's estimate
	estimated        bool          // finishedEstimate is set
	wait             time.Duration // the hold the estimate gave

	gate     sync.Mutex
	held     bool        // its events wait for release; guarded by gate
	buffered []CallEvent // guarded by gate

	speaking   atomic.Bool  // sound was handed out
	firstText  atomic.Int64 // nanoseconds after started
	firstAudio atomic.Int64
	finished   atomic.Int64
	audioBytes atomic.Int64  // the sound handed out so far
	pausedFor  time.Duration // how long the client held the sound; owned by the call's loop

	spokenMutex sync.Mutex
	spoken      strings.Builder // what was handed to the speech so far

	// owned by run
	speech      llm.LiveSpeech
	speechReady chan struct{}
	speechError error
	pending     string // reply text not yet a whole sentence
	afterTool   bool   // a tool ran since the last text
	audioDone   chan struct{}
}

// run does the turn's work with its speech open and returns once the last
// sound was handed out or ctx is over.
func (t *callTurn) run(ctx context.Context, work func(context.Context) turnResult) turnResult {
	t.openSpeech(ctx)
	defer t.closeSpeech()
	result := work(ctx)
	if result.err == nil {
		result.err = t.finishSpeech(ctx)
	}
	t.finished.Store(int64(time.Since(t.started)))
	return result
}

// sayOnly says text without the agent: the greeting or a prompt.
func (t *callTurn) sayOnly(ctx context.Context, text string) turnResult {
	t.out(ctx, CallEvent{Kind: EventReplyText, Turn: t.number, Text: text})
	t.say(ctx, text)
	return turnResult{turn: t, reason: agent.EndReasonStop, messages: []llm.Message{{Role: llm.RoleAssistant, Content: text}}}
}

// answer runs the agent and speaks its text sentence by sentence; what the
// model says before a tool call is spoken while the tool runs.
func (t *callTurn) answer(ctx context.Context, messages []llm.Message) turnResult {
	result := turnResult{turn: t, reason: agent.EndReasonError}
	events, err := t.call.options.Runner.RunWithMessages(ctx, messages)
	if err != nil {
		result.err = fmt.Errorf("aikido/voice: call: run: %w", err)
		return result
	}
	recorded := make(chan agent.Event, eventBufferSize)
	produced := make(chan []llm.Message, 1)
	go func() {
		drained, _ := agent.Drain(recorded) // the run's failure is read from its events below
		produced <- drained
	}()
	var answered bool
	for event := range events {
		recorded <- event
		answered = t.take(ctx, event, &result) || answered
	}
	close(recorded)
	result.messages = <-produced
	t.say(ctx, t.pending)
	t.pending = ""
	if result.err == nil && ctx.Err() == nil && !answered {
		result.err = errNoAnswer
	}
	return result
}

// take handles one event of the agent's run and reports whether it was text.
func (t *callTurn) take(ctx context.Context, event agent.Event, result *turnResult) bool {
	switch event.Kind {
	case agent.EventText:
		text := event.Text
		if t.afterTool && t.spokenText() != "" && !strings.HasPrefix(text, " ") {
			text = " " + text // the replies before and after a lookup are one text
		}
		t.afterTool = false
		t.out(ctx, CallEvent{Kind: EventReplyText, Turn: t.number, Text: text})
		sentences, rest := splitSentences(t.pending + text)
		t.pending = rest
		for _, sentence := range sentences {
			t.say(ctx, sentence)
		}
		return text != ""
	case agent.EventToolCall:
		t.afterTool = true
		t.say(ctx, t.pending)
		t.pending = ""
		t.out(ctx, CallEvent{Kind: EventReplyTool, Turn: t.number, ToolCall: event.ToolCall})
	case agent.EventToolResult:
		t.out(ctx, CallEvent{Kind: EventReplyResult, Turn: t.number, ToolResult: event.ToolResult})
	case agent.EventError:
		if result.err == nil {
			result.err = fmt.Errorf("aikido/voice: call: model: %w", event.Err)
		}
	case agent.EventEnd:
		result.reason = event.EndReason
	default:
		// thinking, images and usage have no place in a spoken reply
	}
	return false
}

// openSpeech opens the reply's speech beside the model's first call, so the
// socket is ready when the first sentence is.
func (t *callTurn) openSpeech(ctx context.Context) {
	t.speechReady = make(chan struct{})
	t.audioDone = make(chan struct{})
	go func() {
		defer close(t.speechReady)
		speech, err := t.call.options.Speaker.SpeakLive(ctx, t.call.options.Speech)
		if err != nil {
			t.speechError = fmt.Errorf("aikido/voice: call: open speech: %w", err)
			close(t.audioDone)
			return
		}
		t.speech = speech
		go t.handOutAudio(ctx)
	}()
}

// handOutAudio forwards the speech's sound until it ends.
func (t *callTurn) handOutAudio(ctx context.Context) {
	defer close(t.audioDone)
	for chunk := range t.speech.Audio() {
		t.out(ctx, CallEvent{Kind: EventReplyAudio, Turn: t.number, Audio: chunk})
	}
}

// out hands an event of the turn to the consumer, or keeps it while the
// turn is held.
func (t *callTurn) out(ctx context.Context, event CallEvent) {
	t.gate.Lock()
	defer t.gate.Unlock()
	if t.held {
		t.buffered = append(t.buffered, event)
		return
	}
	t.deliver(ctx, event)
}

// deliver emits event and books when the caller got the first text and
// sound. The caller holds gate.
func (t *callTurn) deliver(ctx context.Context, event CallEvent) {
	switch event.Kind {
	case EventReplyText:
		t.firstText.CompareAndSwap(0, int64(time.Since(t.started)))
	case EventReplyAudio:
		if t.firstAudio.CompareAndSwap(0, int64(time.Since(t.started))) {
			t.speaking.Store(true)
		}
		t.audioBytes.Add(int64(len(event.Audio)))
	default:
	}
	t.call.emit(ctx, event)
}

// release hands out what the turn kept while it was held, and the rest as it
// comes.
func (t *callTurn) release(ctx context.Context) {
	t.gate.Lock()
	defer t.gate.Unlock()
	t.held = false
	for _, event := range t.buffered {
		t.deliver(ctx, event)
	}
	t.buffered = nil
}

func (t *callTurn) isHeld() bool {
	t.gate.Lock()
	defer t.gate.Unlock()
	return t.held
}

func (t *callTurn) judged() bool { return t.estimated }

// say hands text to the speech once it is open.
func (t *callTurn) say(ctx context.Context, text string) {
	spoken := Speakable(text)
	if spoken == "" || ctx.Err() != nil {
		return
	}
	select {
	case <-t.speechReady:
	case <-ctx.Done():
		return
	}
	if t.speech == nil {
		return
	}
	if err := t.speech.Say(spoken); err != nil && t.speechError == nil {
		t.speechError = fmt.Errorf("aikido/voice: call: speak: %w", err)
		return
	}
	t.spokenMutex.Lock()
	defer t.spokenMutex.Unlock()
	if t.spoken.Len() > 0 {
		t.spoken.WriteByte(' ')
	}
	t.spoken.WriteString(spoken)
}

// finishSpeech ends the speech's text and waits for its last sound.
func (t *callTurn) finishSpeech(ctx context.Context) error {
	select {
	case <-t.speechReady:
	case <-ctx.Done():
		return nil
	}
	if t.speech != nil && t.speechError == nil {
		if err := t.speech.Finish(); err != nil {
			t.speechError = fmt.Errorf("aikido/voice: call: finish speech: %w", err)
		}
	}
	select {
	case <-t.audioDone:
	case <-ctx.Done():
		return nil
	}
	if t.speechError != nil {
		return t.speechError
	}
	if t.speech != nil && t.speech.Err() != nil {
		return fmt.Errorf("aikido/voice: call: speech: %w", t.speech.Err())
	}
	return nil
}

// closeSpeech closes the speech, also one still opening when the turn ends.
func (t *callTurn) closeSpeech() {
	go func() {
		<-t.speechReady
		if t.speech != nil {
			_ = t.speech.Close()
		}
	}()
}

// playbackEnd is when the client will have played the sound handed out so
// far, if it plays it from the first chunk on without a gap.
func (t *callTurn) playbackEnd(sampleRate int) time.Time {
	return t.started.Add(time.Duration(t.firstAudio.Load()) + t.pausedFor + t.audioDuration(sampleRate) + playbackSlack)
}

func (t *callTurn) audioDuration(sampleRate int) time.Duration {
	return time.Duration(t.audioBytes.Load()) * time.Second / time.Duration(2*sampleRate)
}

// heardText is the part of the spoken text the client played until now, cut
// at a word: the share of the sound played is taken as the share of the text.
func (t *callTurn) heardText(now time.Time, sampleRate int) string {
	spoken := []rune(t.spokenText())
	total := t.audioDuration(sampleRate)
	played := now.Sub(t.started.Add(time.Duration(t.firstAudio.Load()) + t.pausedFor))
	if total <= 0 || played >= total {
		return string(spoken)
	}
	if played <= 0 {
		return ""
	}
	cut := int(float64(len(spoken)) * float64(played) / float64(total))
	for cut < len(spoken) && !unicode.IsSpace(spoken[cut]) {
		cut++
	}
	return strings.TrimSpace(string(spoken[:cut]))
}

func (t *callTurn) spokenText() string {
	t.spokenMutex.Lock()
	defer t.spokenMutex.Unlock()
	return t.spoken.String()
}

func (t *callTurn) timing() TurnTiming {
	return TurnTiming{
		FirstText:  time.Duration(t.firstText.Load()),
		FirstAudio: time.Duration(t.firstAudio.Load()),
		Total:      time.Duration(t.finished.Load()),
		Wait:       t.wait,
	}
}
