package voice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/govengers/aikido/agent"
	"github.com/govengers/aikido/internal/voiceactivity"
	"github.com/govengers/aikido/llm"
)

// Defaults StartCall applies to unset CallOptions fields.
const (
	// DefaultInterruptWords is how many words that are not backchannels the
	// caller says over a reply before the reply stops.
	DefaultInterruptWords = 3
	// DefaultResumeAfter is how long a reply stays paused after the caller's
	// last word before it goes on: a cough, a word lost in the noise.
	DefaultResumeAfter = 1200 * time.Millisecond
	// DefaultMaximumTurnWait is how long a reply is held after a pause the
	// TurnJudge is sure is not the end of the turn.
	DefaultMaximumTurnWait = 3 * time.Second
	// DefaultCheckInBelow is the TurnJudge estimate under which the call
	// asks whether the caller is done instead of answering.
	DefaultCheckInBelow = 0.25
	// DefaultCheckInPrompt and DefaultGoAheadPrompt are said when the call
	// is unsure whether the caller is done, and when the caller is not.
	DefaultCheckInPrompt = "Are you done?"
	DefaultGoAheadPrompt = "Okay, go ahead."
	// DefaultSpeechSampleRate is the rate the playback estimate assumes when
	// CallOptions.Speech names none.
	DefaultSpeechSampleRate = 24000
	// playbackSlack covers the client's start delay and the network: a reply
	// counts as audible this long after its sound should have run out.
	playbackSlack = 300 * time.Millisecond
	// interruptedMarker closes the history entry of a reply the caller
	// talked over, so the model knows its answer was cut.
	interruptedMarker = " [interrupted by the user]"
)

// MessageRunner runs one agent turn on a history the caller owns.
// *agent.Session implements it.
type MessageRunner interface {
	RunWithMessages(ctx context.Context, history []llm.Message) (<-chan agent.Event, error)
}

// CallOptions configure a Call. Transcriber, Speaker and Runner are
// required, and Speech.Voice for most speakers.
type CallOptions struct {
	// Transcriber hears the caller. Transcription is its request: a
	// CommitVoiceActivity or CommitTurnPrediction strategy ends a stretch of
	// speech on a pause, with CommitManual Call.Commit does. A pause is not
	// yet the end of the caller's turn: TurnJudge decides that.
	Transcriber   llm.LiveTranscriber
	Transcription llm.LiveTranscriptionRequest
	// Speaker says the replies, Speech is its request.
	Speaker llm.LiveSpeaker
	Speech  llm.LiveSpeechRequest
	// Runner answers each turn of the caller. Its system prompt should ask
	// for spoken style, e.g. DefaultSpokenStyle.
	Runner MessageRunner
	// History seeds the conversation; it is copied.
	History []llm.Message
	// Greeting is said when the call starts; empty says nothing.
	Greeting string

	// TurnJudge estimates after each pause whether the caller finished; nil
	// is TextTurnJudge. NewDecisionTurnJudge asks a decision model. With
	// CommitTurnPrediction the transcriber's own estimate from the sound
	// weighs in: the judge reads the words, the transcriber hears whether
	// the voice dropped.
	TurnJudge TurnJudge
	// MaximumTurnWait is how long the reply is held after a pause judged
	// surely unfinished; the hold shrinks in proportion to the estimate (an
	// estimate of 0.7 holds 30 % of it). Zero is DefaultMaximumTurnWait.
	MaximumTurnWait time.Duration
	// CheckInBelow is the estimate under which the call, after the hold
	// passed in silence, asks CheckInPrompt instead of answering. Zero is
	// DefaultCheckInBelow, negative never asks.
	CheckInBelow float64
	// CheckInPrompt asks whether the caller is done; GoAheadPrompt answers a
	// "no". Empty are the English defaults.
	CheckInPrompt string
	GoAheadPrompt string

	// InterruptWords is how many words that are not backchannels stop a
	// reply the caller hears; zero is DefaultInterruptWords.
	InterruptWords int
	// Backchannels are the words that never stop a reply ("mhm", "okay",
	// "genau"); nil is DefaultBackchannels. Words are compared lower case,
	// letters and digits only.
	Backchannels []string
	// ResumeAfter is how long a paused reply waits for more words before it
	// goes on; zero is DefaultResumeAfter.
	ResumeAfter time.Duration
}

// Call is one hands-free conversation: the caller's audio goes in with
// Write, everything that happens comes out of Events.
//
// When the caller pauses, the TurnJudge estimates whether they finished, and
// the reply starts at once but is held: nothing of it reaches Events until
// the hold, which is the longer the less sure the judge is, passed in
// silence. Words before that join the turn and the held reply is dropped
// unheard. When the judge stays unsure, the call asks CheckInPrompt; a yes
// gets the answer, a no gets GoAheadPrompt and the turn stays open.
//
// When the caller talks over a reply they hear, it pauses (EventPause); a
// backchannel or silence lets it go on (EventResume), real words stop it
// (EventInterrupted) and the caller's words begin the next turn.
//
// Events of a turn carry its number. A client that plays the audio drops
// what it holds of a turn on EventInterrupted and ignores late audio of that
// turn: an event or two may still be on the way.
type Call struct {
	options       CallOptions
	backchannels  map[string]bool
	transcription llm.LiveTranscription
	events        chan CallEvent
	turnsDone     chan turnResult
	judged        chan judgement
	voiced        chan struct{} // the caller's audio holds speech
	activity      voiceactivity.Detector
	cancel        context.CancelFunc
	finished      chan struct{}
	turns         sync.WaitGroup

	historyMutex sync.Mutex
	history      []llm.Message

	// owned by the loop goroutine
	current          *callTurn
	heldResult       *turnResult   // the end of a reply that ran out while still held
	audible          *audibleReply // a reply that is fully sent but still plays
	lastTurn         int
	pendingUtterance string  // the caller's words that got no answer yet
	turnProbability  float64 // the transcriber's estimate on the last partial, from the sound
	checkingIn       bool    // CheckInPrompt was asked: the next words answer it
	paused           bool
	pausedAt         time.Time
	resumeTimer      *time.Timer
	holdTimer        *time.Timer
}

// audibleReply is a reply whose sound was all handed out while the client
// still plays it: the caller can still talk over it. Its history is booked
// when the sound ran out, or as far as it was heard when it is interrupted.
type audibleReply struct {
	turn     *callTurn
	messages []llm.Message
}

// judgement is a TurnJudge's estimate for a held turn.
type judgement struct {
	turn     *callTurn
	finished float64
	prosody  float64 // the transcriber's estimate from the sound, 0 when it gives none
}

// StartCall opens the transcription and starts the call. Cancelling ctx or
// Close ends it; Events then closes.
func StartCall(ctx context.Context, options *CallOptions) (*Call, error) {
	if err := validateCallOptions(options); err != nil {
		return nil, err
	}
	call := &Call{
		options:      withCallDefaults(*options),
		events:       make(chan CallEvent, eventBufferSize*8),
		turnsDone:    make(chan turnResult, 1),
		judged:       make(chan judgement, 1),
		voiced:       make(chan struct{}, 1),
		finished:     make(chan struct{}),
		history:      slices.Clone(options.History),
		resumeTimer:  stoppedTimer(),
		holdTimer:    stoppedTimer(),
		backchannels: map[string]bool{},
	}
	for _, word := range call.options.Backchannels {
		call.backchannels[normalizeWord(word)] = true
	}
	transcription, err := options.Transcriber.TranscribeLive(ctx, options.Transcription)
	if err != nil {
		return nil, fmt.Errorf("aikido/voice: call: open transcription: %w", err)
	}
	call.transcription = transcription
	callContext, cancel := context.WithCancel(ctx)
	call.cancel = cancel
	go call.loop(callContext)
	return call, nil
}

func validateCallOptions(options *CallOptions) error {
	switch {
	case options == nil:
		return fmt.Errorf("aikido/voice: nil CallOptions: %w", llm.ErrInvalidRequest)
	case options.Transcriber == nil, options.Speaker == nil, options.Runner == nil:
		return fmt.Errorf("aikido/voice: CallOptions needs Transcriber, Speaker and Runner: %w", llm.ErrInvalidRequest)
	case options.InterruptWords < 0, options.ResumeAfter < 0, options.MaximumTurnWait < 0:
		return fmt.Errorf("aikido/voice: negative InterruptWords, ResumeAfter or MaximumTurnWait: %w", llm.ErrInvalidRequest)
	}
	return nil
}

func withCallDefaults(options CallOptions) CallOptions {
	if options.InterruptWords == 0 {
		options.InterruptWords = DefaultInterruptWords
	}
	if options.ResumeAfter == 0 {
		options.ResumeAfter = DefaultResumeAfter
	}
	if options.Backchannels == nil {
		options.Backchannels = DefaultBackchannels
	}
	if options.TurnJudge == nil {
		options.TurnJudge = TextTurnJudge
	}
	if options.MaximumTurnWait == 0 {
		options.MaximumTurnWait = DefaultMaximumTurnWait
	}
	if options.CheckInBelow == 0 {
		options.CheckInBelow = DefaultCheckInBelow
	}
	if options.CheckInPrompt == "" {
		options.CheckInPrompt = DefaultCheckInPrompt
	}
	if options.GoAheadPrompt == "" {
		options.GoAheadPrompt = DefaultGoAheadPrompt
	}
	return options
}

func stoppedTimer() *time.Timer {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	return timer
}

// Write sends the caller's audio, 16-bit little-endian mono PCM at
// CallOptions.Transcription's sample rate.
func (c *Call) Write(audio []byte) error {
	if c.activity.Speech(audio) {
		select {
		case c.voiced <- struct{}{}:
		default: // the loop has not taken the last one yet
		}
	}
	return c.transcription.Write(audio)
}

// Commit ends the caller's stretch of speech now; needed only with
// CommitManual.
func (c *Call) Commit() error {
	return c.transcription.Commit()
}

// Events delivers what happens in the call. The consumer must drain it; it
// closes when the call ended.
func (c *Call) Events() <-chan CallEvent { return c.events }

// History is a copy of the conversation so far: the answered turns whole,
// tool calls included, and interrupted replies up to where they were heard.
// Check-in prompts are not part of it.
func (c *Call) History() []llm.Message {
	c.historyMutex.Lock()
	defer c.historyMutex.Unlock()
	return slices.Clone(c.history)
}

// Close ends the call and waits until its goroutines are gone. It is safe to
// call more than once.
func (c *Call) Close() error {
	c.cancel()
	<-c.finished
	return nil
}

// loop is the call's one goroutine for its state; turns and judgements run
// beside it and report back.
func (c *Call) loop(ctx context.Context) {
	defer c.shutDown()
	if c.options.Greeting != "" {
		c.startSpokenTurn(ctx, c.options.Greeting, true)
	}
	transcripts := c.transcription.Transcripts()
	for {
		select {
		case <-ctx.Done():
			return
		case transcript, ok := <-transcripts:
			if !ok {
				if err := c.transcription.Err(); err != nil {
					c.emit(ctx, CallEvent{Kind: EventCallError, Err: err})
				}
				return
			}
			c.hear(ctx, transcript)
		case result := <-c.turnsDone:
			c.finishTurn(ctx, result)
		case verdict := <-c.judged:
			c.decide(ctx, verdict)
		case <-c.voiced:
			if c.held() != nil {
				c.holdTimer.Reset(c.options.MaximumTurnWait) // the caller speaks again: wait for the words
			}
		case <-c.holdTimer.C:
			c.endHold(ctx)
		case <-c.resumeTimer.C:
			c.resume(ctx)
		}
	}
}

func (c *Call) shutDown() {
	c.cancel()
	if c.current != nil {
		c.current.cancel()
	}
	c.turns.Wait()
	if c.audible != nil {
		c.bookAudible()
	}
	_ = c.transcription.Close()
	c.resumeTimer.Stop()
	c.holdTimer.Stop()
	close(c.events)
	close(c.finished)
}

// hear handles one transcript of the caller.
func (c *Call) hear(ctx context.Context, transcript llm.LiveTranscript) {
	switch transcript.Kind {
	case llm.LiveTranscriptPartial:
		c.turnProbability = transcript.TurnProbability
		c.emit(ctx, CallEvent{Kind: EventPartial, Text: joinUtterances(c.openUtterance(), transcript.Text)})
		if c.held() != nil {
			// the caller goes on: hold the reply until the words are committed
			c.holdTimer.Reset(c.options.MaximumTurnWait)
			return
		}
		c.hearOverReply(ctx, transcript.Text)
	case llm.LiveTranscriptCommitted:
		c.hearStretch(ctx, transcript.Text)
		c.turnProbability = 0
	default:
	}
}

// openUtterance is what the caller said in this turn before the stretch
// being transcribed now.
func (c *Call) openUtterance() string {
	if turn := c.held(); turn != nil {
		return turn.utterance
	}
	return c.pendingUtterance
}

// held is the reply that waits for the end of the caller's turn, if any.
func (c *Call) held() *callTurn {
	if c.current != nil && c.current.isHeld() {
		return c.current
	}
	return nil
}

// hearStretch handles a committed stretch of the caller's speech: the answer
// to a check-in, more words of a held turn, words over a reply they hear, or
// the start of a turn.
func (c *Call) hearStretch(ctx context.Context, text string) {
	if countAllWords(text) == 0 {
		return
	}
	if c.checkingIn {
		c.answerCheckIn(ctx, text)
		return
	}
	now := time.Now()
	if turn := c.held(); turn != nil {
		c.dropHeld()
		c.pendingUtterance = turn.utterance
	} else if c.replyInEar(now) != nil {
		if countWords(text, c.backchannels) == 0 {
			c.resume(ctx)
			return
		}
		c.interrupt(ctx, now)
	}
	utterance := joinUtterances(c.pendingUtterance, text)
	c.pendingUtterance = ""
	c.startHeldTurn(ctx, utterance)
}

// answerCheckIn reads the caller's answer to CheckInPrompt.
func (c *Call) answerCheckIn(ctx context.Context, text string) {
	c.checkingIn = false
	if turn := c.current; turn != nil {
		c.stopQuietly(turn) // the prompt need not finish
	}
	c.audible = nil
	switch classifyCheckInAnswer(text) {
	case checkInDone:
		utterance := c.pendingUtterance
		c.pendingUtterance = ""
		c.startTurn(ctx, utterance, false)
	case checkInMore:
		c.startSpokenTurn(ctx, c.options.GoAheadPrompt, false)
	case checkInOther:
		utterance := joinUtterances(c.pendingUtterance, text)
		c.pendingUtterance = ""
		c.startHeldTurn(ctx, utterance)
	}
}

// startHeldTurn starts the reply to utterance held, and asks the TurnJudge
// how long to hold it.
func (c *Call) startHeldTurn(ctx context.Context, utterance string) {
	turn := c.startTurn(ctx, utterance, true)
	lastReply := c.lastReply()
	prosody := c.turnProbability
	judge := c.options.TurnJudge
	c.turns.Go(func() {
		judgeContext, cancel := context.WithTimeout(ctx, turnJudgeTimeout)
		defer cancel()
		finished, err := judge.Finished(judgeContext, utterance, lastReply)
		if err != nil {
			finished, _ = TextTurnJudge.Finished(ctx, utterance, lastReply)
		}
		select {
		case c.judged <- judgement{turn: turn, finished: finished, prosody: prosody}:
		case <-ctx.Done():
		}
	})
}

// decide sets the hold of a judged turn: from the end of the stretch, the
// longer the less likely the turn is over.
func (c *Call) decide(ctx context.Context, verdict judgement) {
	if c.held() != verdict.turn {
		return // dropped or released meanwhile
	}
	finished := verdict.finished
	if c.options.Transcription.Commit == llm.CommitTurnPrediction {
		finished = withProsody(finished, verdict.prosody)
	}
	verdict.turn.finishedEstimate = finished
	verdict.turn.estimated = true
	wait := turnWait(finished, c.options.MaximumTurnWait)
	verdict.turn.wait = wait
	c.emit(ctx, CallEvent{
		Kind: EventTurnDecision, Turn: verdict.turn.number, Text: verdict.turn.utterance,
		Confidence: finished, Words: verdict.finished, Prosody: verdict.prosody, Wait: wait,
	})
	c.holdTimer.Reset(max(0, wait-time.Since(verdict.turn.started)))
}

// endHold ends the hold of the held turn after silence: it is answered, or,
// when the judge was unsure it is over, the caller is asked.
func (c *Call) endHold(ctx context.Context) {
	turn := c.held()
	if turn == nil {
		return
	}
	if !turn.judged() {
		c.holdTimer.Reset(c.options.MaximumTurnWait) // no estimate yet; decide resets the hold
		return
	}
	if c.options.CheckInBelow > 0 && turn.finishedEstimate < c.options.CheckInBelow {
		c.dropHeld()
		c.pendingUtterance = turn.utterance
		c.checkingIn = true
		c.startSpokenTurn(ctx, c.options.CheckInPrompt, false)
		return
	}
	c.emit(ctx, CallEvent{Kind: EventUtterance, Turn: turn.number, Text: turn.utterance})
	turn.release(ctx)
	if c.heldResult != nil && c.heldResult.turn == turn {
		result := *c.heldResult
		c.heldResult = nil
		c.finishTurn(ctx, result)
	}
}

// dropHeld stops the held reply unheard.
func (c *Call) dropHeld() {
	c.holdTimer.Stop()
	c.heldResult = nil
	c.stopQuietly(c.current)
}

// stopQuietly stops turn without an event: nothing of it was heard, or it
// was a prompt.
func (c *Call) stopQuietly(turn *callTurn) {
	turn.cancel()
	if c.current == turn {
		c.current = nil
	}
	c.paused = false
	c.resumeTimer.Stop()
}

func (c *Call) lastReply() string {
	c.historyMutex.Lock()
	defer c.historyMutex.Unlock()
	for index := len(c.history) - 1; index >= 0; index-- {
		if c.history[index].Role == llm.RoleAssistant && c.history[index].Content != "" {
			return c.history[index].Content
		}
	}
	return ""
}

// replyInEar is the reply the caller can talk over: the running one they
// hear, or a sent one whose sound still plays. A sent reply whose sound ran
// out is booked here.
func (c *Call) replyInEar(now time.Time) *callTurn {
	if c.current != nil {
		return c.current
	}
	if c.audible == nil {
		return nil
	}
	if !c.paused && now.After(c.audible.turn.playbackEnd(c.sampleRate())) {
		c.bookAudible()
		return nil
	}
	return c.audible.turn
}

func (c *Call) bookAudible() {
	if c.audible.turn.booked {
		c.appendHistory(c.audible.turn.utterance, c.audible.messages)
	}
	c.audible = nil
}

func (c *Call) sampleRate() int {
	if c.options.Speech.SampleRate > 0 {
		return c.options.Speech.SampleRate
	}
	return DefaultSpeechSampleRate
}

// hearOverReply pauses a reply the caller talks over and stops it once the
// caller says more than backchannels.
func (c *Call) hearOverReply(ctx context.Context, text string) {
	now := time.Now()
	turn := c.replyInEar(now)
	if turn == nil {
		return
	}
	if turn.speaking.Load() {
		if !c.paused {
			c.paused = true
			c.pausedAt = now
			c.emit(ctx, CallEvent{Kind: EventPause, Turn: turn.number})
		}
		c.resumeTimer.Reset(c.options.ResumeAfter)
	}
	if countWords(text, c.backchannels) >= c.options.InterruptWords {
		c.interrupt(ctx, now)
	}
}

// resume lets a paused reply go on.
func (c *Call) resume(ctx context.Context) {
	c.resumeTimer.Stop()
	if !c.paused {
		return
	}
	c.paused = false
	turn := c.current
	if turn == nil && c.audible != nil {
		turn = c.audible.turn
	}
	if turn != nil {
		turn.pausedFor += time.Since(c.pausedAt)
		c.emit(ctx, CallEvent{Kind: EventResume, Turn: turn.number})
	}
}

// interrupt stops the reply in the caller's ear. A reply that said something
// stays in the history up to there; the words of a turn that got no answer
// yet open the next one.
func (c *Call) interrupt(ctx context.Context, now time.Time) {
	if c.paused {
		now = c.pausedAt // nothing played since the pause
	}
	c.paused = false
	c.resumeTimer.Stop()
	if c.current == nil {
		audible := c.audible
		c.audible = nil
		c.emit(ctx, CallEvent{Kind: EventInterrupted, Turn: audible.turn.number})
		if audible.turn.booked {
			heard := audible.turn.heardText(now, c.sampleRate())
			c.appendHistory(audible.turn.utterance, []llm.Message{{Role: llm.RoleAssistant, Content: heard + interruptedMarker}})
		}
		return
	}
	turn := c.current
	c.current = nil
	turn.cancel()
	c.emit(ctx, CallEvent{Kind: EventInterrupted, Turn: turn.number})
	spoken := turn.spokenText()
	switch {
	case !turn.booked:
	case spoken == "":
		c.pendingUtterance = joinUtterances(c.pendingUtterance, turn.utterance)
	default:
		c.appendHistory(turn.utterance, []llm.Message{{Role: llm.RoleAssistant, Content: spoken + interruptedMarker}})
	}
}

// startTurn answers utterance; held, nothing of it reaches Events before
// release.
func (c *Call) startTurn(ctx context.Context, utterance string, held bool) *callTurn {
	turn, turnContext := c.newTurn(ctx, held)
	turn.utterance = utterance
	turn.booked = true
	if !held {
		c.emit(ctx, CallEvent{Kind: EventUtterance, Turn: turn.number, Text: utterance})
	}
	messages := append(c.History(), llm.Message{Role: llm.RoleUser, Content: utterance})
	c.run(ctx, turnContext, turn, func(runContext context.Context) turnResult { return turn.answer(runContext, messages) })
	return turn
}

// startSpokenTurn says text: the greeting (booked in the history) or a
// prompt (not booked).
func (c *Call) startSpokenTurn(ctx context.Context, text string, booked bool) {
	turn, turnContext := c.newTurn(ctx, false)
	turn.booked = booked
	c.run(ctx, turnContext, turn, func(runContext context.Context) turnResult { return turn.sayOnly(runContext, text) })
}

// newTurn makes the next turn current; its context ends with the turn.
func (c *Call) newTurn(ctx context.Context, held bool) (*callTurn, context.Context) {
	c.lastTurn++
	turnContext, cancel := context.WithCancel(ctx)
	turn := &callTurn{call: c, number: c.lastTurn, started: time.Now(), cancel: cancel, held: held}
	c.current = turn
	return turn, turnContext
}

// run runs a turn's work beside the loop and reports its end.
func (c *Call) run(ctx, turnContext context.Context, turn *callTurn, work func(context.Context) turnResult) {
	c.turns.Go(func() {
		result := turn.run(turnContext, work)
		select {
		case c.turnsDone <- result:
		case <-ctx.Done():
		}
	})
}

// finishTurn books a turn that ran to its end; an interrupted one was booked
// by interrupt, a dropped one is not booked. A held turn ends after its
// release.
func (c *Call) finishTurn(ctx context.Context, result turnResult) {
	if c.current != result.turn {
		result.turn.cancel()
		return
	}
	if result.turn.isHeld() {
		c.heldResult = &result
		return
	}
	result.turn.cancel()
	c.current = nil
	switch {
	case result.err == nil && result.turn.speaking.Load() && (c.paused || time.Now().Before(result.turn.playbackEnd(c.sampleRate()))):
		c.audible = &audibleReply{turn: result.turn, messages: result.messages} // a pause stays on
	case result.err == nil:
		c.paused = false
		c.resumeTimer.Stop()
		if result.turn.booked {
			c.appendHistory(result.turn.utterance, result.messages)
		}
	default:
		c.paused = false
		c.resumeTimer.Stop()
		c.emit(ctx, CallEvent{Kind: EventCallError, Turn: result.turn.number, Err: result.err})
	}
	result.turn.finished.Store(int64(time.Since(result.turn.started))) // a held turn ends at its release, not its work
	timing := result.turn.timing()
	c.emit(ctx, CallEvent{Kind: EventTurnEnd, Turn: result.turn.number, EndReason: result.reason, Timing: &timing})
}

func (c *Call) appendHistory(utterance string, reply []llm.Message) {
	c.historyMutex.Lock()
	defer c.historyMutex.Unlock()
	if utterance != "" {
		c.history = append(c.history, llm.Message{Role: llm.RoleUser, Content: utterance})
	}
	c.history = append(c.history, reply...)
}

// emit hands an event to the consumer unless ctx is over.
func (c *Call) emit(ctx context.Context, event CallEvent) {
	if ctx.Err() != nil {
		return
	}
	select {
	case c.events <- event:
	case <-ctx.Done():
	}
}

// joinUtterances joins two stretches of the caller's speech. The full stop or
// ellipsis a transcriber put at the pause between them goes, and the capital
// it started the next stretch with: "dass du mir..." and "Nicht die Zeit."
// are "dass du mir nicht die Zeit." A decision model judges the joined
// words as one sentence only then (Jev 1.16: 0.11 with the marks, 0.78
// without). A question or exclamation mark stays.
func joinUtterances(first, second string) string {
	first, second = strings.TrimSpace(first), strings.TrimSpace(second)
	switch {
	case first == "":
		return second
	case second == "":
		return first
	case strings.HasSuffix(first, "?"), strings.HasSuffix(first, "!"):
		return first + " " + second
	}
	first = strings.TrimSpace(strings.TrimRight(first, ".…"))
	initial, size := utf8.DecodeRuneInString(second)
	return first + " " + string(unicode.ToLower(initial)) + second[size:]
}

var errNoAnswer = errors.New("aikido/voice: the model answered nothing")
