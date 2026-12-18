package voice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/govengers/aikido/agent"
	"github.com/govengers/aikido/agent/history/memory"
	"github.com/govengers/aikido/llm"
	"github.com/govengers/aikido/llm/llmtest"
)

const callWait = 5 * time.Second

// fakeTranscription is a live transcription the test speaks into by sending
// on transcripts.
type fakeTranscription struct {
	transcripts chan llm.LiveTranscript
	mutex       sync.Mutex
	written     int
	commits     int
	closed      bool
}

func (f *fakeTranscription) Write(audio []byte) error {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.written += len(audio)
	return nil
}

func (f *fakeTranscription) Commit() error {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.commits++
	return nil
}

func (f *fakeTranscription) Transcripts() <-chan llm.LiveTranscript { return f.transcripts }
func (f *fakeTranscription) Err() error                             { return nil }

func (f *fakeTranscription) Close() error {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.closed = true
	return nil
}

func (f *fakeTranscription) partial(text string) {
	f.transcripts <- llm.LiveTranscript{Kind: llm.LiveTranscriptPartial, Text: text}
}

func (f *fakeTranscription) commit(text string) {
	f.transcripts <- llm.LiveTranscript{Kind: llm.LiveTranscriptCommitted, Text: text}
}

type fakeTranscriber struct {
	transcription *fakeTranscription
	err           error
}

func (f *fakeTranscriber) TranscribeLive(context.Context, llm.LiveTranscriptionRequest) (llm.LiveTranscription, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.transcription, nil
}

// fakeLiveSpeech answers every Say with the chunk "pcm:<text>". With hold set
// its audio ends only after hold closed, so the reply stays audible.
type fakeLiveSpeech struct {
	audio     chan []byte
	hold      <-chan struct{}
	mutex     sync.Mutex
	said      []string
	closeOnce sync.Once
	closed    chan struct{}
}

func (f *fakeLiveSpeech) Say(text string) error {
	f.mutex.Lock()
	f.said = append(f.said, text)
	f.mutex.Unlock()
	select {
	case f.audio <- []byte("pcm:" + text):
	case <-f.closed:
	}
	return nil
}

func (f *fakeLiveSpeech) Finish() error {
	go func() {
		if f.hold != nil {
			select {
			case <-f.hold:
			case <-f.closed:
			}
		}
		_ = f.Close()
	}()
	return nil
}

func (f *fakeLiveSpeech) Audio() <-chan []byte { return f.audio }
func (f *fakeLiveSpeech) Err() error           { return nil }

func (f *fakeLiveSpeech) Close() error {
	f.closeOnce.Do(func() {
		close(f.closed)
		close(f.audio)
	})
	return nil
}

type fakeLiveSpeaker struct {
	hold     chan struct{}
	err      error
	mutex    sync.Mutex
	speeches []*fakeLiveSpeech
}

func (f *fakeLiveSpeaker) SpeakLive(context.Context, llm.LiveSpeechRequest) (llm.LiveSpeech, error) {
	if f.err != nil {
		return nil, f.err
	}
	speech := &fakeLiveSpeech{audio: make(chan []byte, 64), hold: f.hold, closed: make(chan struct{})}
	f.mutex.Lock()
	f.speeches = append(f.speeches, speech)
	f.mutex.Unlock()
	return speech, nil
}

// fakeJudge knows the estimate of some utterances; any other is 0.99.
type fakeJudge map[string]float64

func (f fakeJudge) Finished(_ context.Context, utterance, _ string) (float64, error) {
	if finished, ok := f[utterance]; ok {
		return finished, nil
	}
	return 0.99, nil
}

// callFixture is a call on fakes; the model plays turns.
type callFixture struct {
	t             *testing.T
	call          *Call
	transcription *fakeTranscription
	speaker       *fakeLiveSpeaker
	model         *llmtest.StubClient
}

func startCall(t *testing.T, speaker *fakeLiveSpeaker, configure func(*CallOptions), turns ...llmtest.TurnScript) *callFixture {
	t.Helper()
	model := llmtest.NewStubClient(turns...)
	session, err := agent.NewSession(&agent.SessionOptions{
		ID: "call-test", Client: model, History: memory.New(), Locker: agent.NewLocalLocker(),
		Model: "test/model", SystemPrompt: DefaultSpokenStyle,
	})
	if err != nil {
		t.Fatal(err)
	}
	transcription := &fakeTranscription{transcripts: make(chan llm.LiveTranscript, 16)}
	options := &CallOptions{
		Transcriber:     &fakeTranscriber{transcription: transcription},
		Speaker:         speaker,
		Speech:          llm.LiveSpeechRequest{Voice: "voice"},
		Runner:          session,
		TurnJudge:       fakeJudge{},
		MaximumTurnWait: 300 * time.Millisecond,
	}
	if configure != nil {
		configure(options)
	}
	call, err := StartCall(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = call.Close() })
	return &callFixture{t: t, call: call, transcription: transcription, speaker: speaker, model: model}
}

// awaitModelCalls waits until the model was asked count times.
func (f *callFixture) awaitModelCalls(count int) {
	f.t.Helper()
	deadline := time.Now().Add(callWait)
	for len(f.model.Requests()) < count {
		if time.Now().After(deadline) {
			f.t.Fatalf("the model was asked %d times, want %d", len(f.model.Requests()), count)
		}
		time.Sleep(time.Millisecond)
	}
}

// await reads events until one of kind for turn arrives and returns it with
// the events before it.
func (f *callFixture) await(kind CallEventKind, turn int) (CallEvent, []CallEvent) {
	f.t.Helper()
	var before []CallEvent
	timeout := time.After(callWait)
	for {
		select {
		case event, ok := <-f.call.Events():
			if !ok {
				f.t.Fatalf("events closed while waiting for %s of turn %d; got %v", kind, turn, callKinds(before))
			}
			if event.Kind == kind && event.Turn == turn {
				return event, before
			}
			before = append(before, event)
		case <-timeout:
			f.t.Fatalf("no %s of turn %d; got %v", kind, turn, callKinds(before))
		}
	}
}

func callKinds(events []CallEvent) []string {
	var names []string
	for _, event := range events {
		names = append(names, string(event.Kind))
	}
	return names
}

func TestCall_GreetsThenAnswersWithTextAndSound(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) { options.Greeting = "Hello, how can I help?" },
		replyTurn(0, "It is noon in Berlin. ", "Anything else?"))

	greetingEnd, greeting := fixture.await(EventTurnEnd, 1)
	if greetingEnd.EndReason != agent.EndReasonStop || !hasAudio(greeting, 1, "pcm:Hello, how can I help?") ||
		greeting[0].Kind != EventReplyText || greeting[0].Text != "Hello, how can I help?" {
		t.Fatalf("greeting: %+v %v", greetingEnd, callKinds(greeting))
	}
	if err := fixture.call.Write([]byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(playbackSlack + 50*time.Millisecond) // the greeting played out
	fixture.transcription.commit("What time is it in Berlin?")
	utterance, _ := fixture.await(EventUtterance, 2)
	if utterance.Text != "What time is it in Berlin?" {
		t.Fatalf("utterance %q", utterance.Text)
	}
	end, reply := fixture.await(EventTurnEnd, 2)
	_ = fixture.call.Close() // books the reply that may still play
	if !hasAudio(reply, 2, "pcm:It is noon in Berlin.") || !hasAudio(reply, 2, "pcm:Anything else?") {
		t.Fatalf("reply audio missing: %v", callKinds(reply))
	}
	if end.Timing == nil || end.Timing.FirstText <= 0 || end.Timing.FirstAudio <= 0 || end.Timing.Total < end.Timing.FirstAudio {
		t.Fatalf("timing %+v", end.Timing)
	}
	history := fixture.call.History()
	if len(history) != 3 || history[0].Content != "Hello, how can I help?" || history[1].Content != "What time is it in Berlin?" ||
		!strings.Contains(history[2].Content, "Anything else?") {
		t.Fatalf("history %+v", history)
	}
}

func hasAudio(events []CallEvent, turn int, audio string) bool {
	for _, event := range events {
		if event.Kind == EventReplyAudio && event.Turn == turn && string(event.Audio) == audio {
			return true
		}
	}
	return false
}

func TestCall_RealWordsOverAReplyStopIt(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	fixture := startCall(t, &fakeLiveSpeaker{hold: hold}, nil,
		replyTurn(0, "The weather today is sunny and warm. ", "Tomorrow it will rain."),
		replyTurn(0, "Sure, I stop."))

	fixture.transcription.commit("Tell me the weather.")
	fixture.await(EventReplyAudio, 1)
	fixture.transcription.partial("mhm")
	fixture.await(EventPause, 1)
	fixture.transcription.partial("mhm wait stop now")
	fixture.await(EventInterrupted, 1)
	fixture.transcription.commit("mhm wait stop now.")
	utterance, _ := fixture.await(EventUtterance, 2)
	if utterance.Text != "mhm wait stop now." {
		t.Fatalf("utterance %q", utterance.Text)
	}
	fixture.await(EventReplyAudio, 2)
	history := fixture.call.History()
	if len(history) < 2 || history[0].Content != "Tell me the weather." || !strings.HasSuffix(history[1].Content, interruptedMarker) {
		t.Fatalf("history %+v", history)
	}
}

func TestCall_TalkingOverASentReplyStopsWhatStillPlays(t *testing.T) {
	// 32 kHz PCM is 64 bytes a millisecond: "pcm:" plus the sentence plays for about a second
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) { options.Speech.SampleRate = 32 },
		replyTurn(0, "The sea is wide and deep and full of stories. "), replyTurn(0, "Sure."))

	fixture.transcription.commit("Tell me about the sea")
	fixture.await(EventTurnEnd, 1) // all sound sent, the client still plays it
	fixture.transcription.partial("stop that please")
	fixture.await(EventPause, 1)
	fixture.await(EventInterrupted, 1)
	fixture.transcription.commit("stop that please")
	fixture.await(EventTurnEnd, 2)
	_ = fixture.call.Close()
	history := fixture.call.History()
	if len(history) != 4 || !strings.HasSuffix(history[1].Content, interruptedMarker) ||
		strings.Contains(history[1].Content, "stories") || history[2].Content != "stop that please" {
		t.Fatalf("history %+v", history)
	}
}

func TestCallTurn_HeardText(t *testing.T) {
	turn := &callTurn{started: time.Unix(100, 0)}
	turn.spoken.WriteString("one two three four")
	turn.firstAudio.Store(int64(time.Second))
	turn.audioBytes.Store(4 * 2 * 10) // 4 s at 10 Hz
	for offset, want := range map[time.Duration]string{
		500 * time.Millisecond:  "one", // a word begun is a word heard
		2 * time.Second:         "one two three",
		3500 * time.Millisecond: "one two three four",
		10 * time.Second:        "one two three four",
	} {
		if got := turn.heardText(time.Unix(101, 0).Add(offset), 10); got != want {
			t.Errorf("after %v: %q, want %q", offset, got, want)
		}
	}
	if got := turn.heardText(time.Unix(100, 0), 10); got != "" {
		t.Errorf("before the sound: %q", got)
	}
}

func TestCall_BackchannelLetsTheReplyGoOn(t *testing.T) {
	hold := make(chan struct{})
	fixture := startCall(t, &fakeLiveSpeaker{hold: hold}, nil, replyTurn(0, "Here is a long story about the sea."))

	fixture.transcription.commit("Tell me a story")
	fixture.await(EventReplyAudio, 1)
	fixture.transcription.partial("Mm-hmm,")
	fixture.await(EventPause, 1)
	fixture.transcription.commit("Mm-hmm, okay.")
	fixture.await(EventResume, 1)
	close(hold)
	end, events := fixture.await(EventTurnEnd, 1)
	for _, event := range events {
		if event.Kind == EventInterrupted || event.Kind == EventUtterance && event.Turn == 2 {
			t.Fatalf("a backchannel stopped the reply: %v", callKinds(events))
		}
	}
	if end.EndReason != agent.EndReasonStop {
		t.Fatalf("end %+v", end)
	}
}

func TestCall_ReplyResumesWhenTheCallerFallsSilent(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	fixture := startCall(t, &fakeLiveSpeaker{hold: hold}, func(options *CallOptions) { options.ResumeAfter = 20 * time.Millisecond },
		replyTurn(0, "A reply that keeps going on."))

	fixture.transcription.commit("Go on")
	fixture.await(EventReplyAudio, 1)
	fixture.transcription.partial("uh")
	fixture.await(EventPause, 1)
	fixture.await(EventResume, 1)
}

func TestCall_WordsBeforeTheReplyJoinTheNextTurn(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	fixture := startCall(t, &fakeLiveSpeaker{}, nil,
		llmtest.TurnScript{Block: block},
		replyTurn(0, "A table for two is booked."))

	fixture.transcription.commit("Book a table")
	fixture.await(EventUtterance, 1)
	fixture.awaitModelCalls(1)
	fixture.transcription.partial("for two people")
	fixture.await(EventInterrupted, 1)
	fixture.transcription.commit("for two people")
	utterance, _ := fixture.await(EventUtterance, 2)
	if utterance.Text != "Book a table for two people" {
		t.Fatalf("utterance %q", utterance.Text)
	}
	fixture.await(EventTurnEnd, 2)
	_ = fixture.call.Close()
	history := fixture.call.History()
	if len(history) != 2 || history[0].Content != "Book a table for two people" {
		t.Fatalf("history %+v", history)
	}
}

func TestCall_ToolCallsAreSpokenAroundAndReported(t *testing.T) {
	toolCall := llm.ToolCall{ID: "call-1", Name: "clock", Arguments: "{}"}
	fixture := startCall(t, &fakeLiveSpeaker{}, nil,
		llmtest.TurnScript{Events: []llm.Event{
			{Kind: llm.EventTextDelta, Text: "Let me check."},
			{Kind: llm.EventToolCall, Tool: &toolCall},
			{Kind: llm.EventEnd, FinishReason: "tool_calls"},
		}},
		replyTurn(0, "It failed."))

	fixture.transcription.commit("What time is it?")
	end, events := fixture.await(EventTurnEnd, 1)
	if end.EndReason != agent.EndReasonStop || !hasAudio(events, 1, "pcm:Let me check.") {
		t.Fatalf("end %+v events %v", end, callKinds(events))
	}
	var tool, result, joined bool
	for _, event := range events {
		tool = tool || event.Kind == EventReplyTool && event.ToolCall.Name == "clock"
		result = result || event.Kind == EventReplyResult && event.ToolResult != nil
		joined = joined || event.Kind == EventReplyText && event.Text == " It failed."
	}
	if !tool || !result || !joined {
		t.Fatalf("tool %v result %v joined %v: %v", tool, result, joined, callKinds(events))
	}
}

func TestCall_FailedSpeechFailsTheTurnNotTheCall(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{err: errors.New("tts down")}, nil, replyTurn(0, "Hello there friend."), replyTurn(0, "Again."))

	fixture.transcription.commit("Hi")
	failure, _ := fixture.await(EventCallError, 1)
	if failure.Err == nil || !strings.Contains(failure.Err.Error(), "tts down") {
		t.Fatalf("failure %+v", failure)
	}
	fixture.await(EventTurnEnd, 1)
	fixture.transcription.commit("Hi again")
	fixture.await(EventTurnEnd, 2)
}

func TestCall_EndsWhenTheTranscriptionEnds(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, nil)
	if err := fixture.call.Commit(); err != nil {
		t.Fatal(err)
	}
	close(fixture.transcription.transcripts)
	for range fixture.call.Events() {
	}
	if !fixture.transcription.closed || fixture.transcription.commits != 1 {
		t.Fatalf("closed %v commits %d", fixture.transcription.closed, fixture.transcription.commits)
	}
}

func TestStartCall_RejectsIncompleteOptions(t *testing.T) {
	speaker := &fakeLiveSpeaker{}
	transcriber := &fakeTranscriber{transcription: &fakeTranscription{}}
	runner, _ := newSession(t, llmtest.NewStubClient())
	for name, options := range map[string]*CallOptions{
		"nil":            nil,
		"no transcriber": {Speaker: speaker, Runner: runner},
		"no speaker":     {Transcriber: transcriber, Runner: runner},
		"no runner":      {Transcriber: transcriber, Speaker: speaker},
		"negative words": {Transcriber: transcriber, Speaker: speaker, Runner: runner, InterruptWords: -1},
	} {
		if _, err := StartCall(t.Context(), options); !errors.Is(err, llm.ErrInvalidRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	failing := &fakeTranscriber{err: llm.ErrAuthentication}
	if _, err := StartCall(t.Context(), &CallOptions{Transcriber: failing, Speaker: speaker, Runner: runner}); !errors.Is(err, llm.ErrAuthentication) {
		t.Errorf("transcriber failure: %v", err)
	}
}

func TestCountWords_SkipsBackchannels(t *testing.T) {
	backchannels := map[string]bool{}
	for _, word := range DefaultBackchannels {
		backchannels[normalizeWord(word)] = true
	}
	for text, want := range map[string]int{
		"Mm-hmm, okay.":        0,
		"ja genau":             0,
		"Ja, aber warte mal":   3,
		"stop":                 1,
		"  ...  ":              0,
		"Wait, what about it?": 4,
	} {
		if got := countWords(text, backchannels); got != want {
			t.Errorf("countWords(%q) = %d, want %d", text, got, want)
		}
	}
	if countAllWords("mhm okay") != 2 {
		t.Error("countAllWords skips words")
	}
}
