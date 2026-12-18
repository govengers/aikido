package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/govengers/aikido/llm"
	"github.com/govengers/aikido/llm/llmtest"
)

func TestCall_APauseInASentenceHoldsTheReplyAndJoinsTheWords(t *testing.T) {
	judge := fakeJudge{"Das Problem ist, dass du mir": 0.05}
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) { options.TurnJudge = judge; options.CheckInBelow = -1 },
		replyTurn(0, "That reply is never heard."), replyTurn(0, "Verstanden, ich warte."))

	fixture.transcription.commit("Das Problem ist, dass du mir")
	decision, _ := fixture.await(EventTurnDecision, 1)
	if decision.Confidence != 0.05 || decision.Wait < 200*time.Millisecond || decision.Text != "Das Problem ist, dass du mir" {
		t.Fatalf("decision %+v", decision)
	}
	fixture.awaitModelCalls(1) // the held reply took the first script
	fixture.transcription.partial("nicht die Zeit")
	partial, _ := fixture.await(EventPartial, 0)
	if partial.Text != "Das Problem ist, dass du mir nicht die Zeit" {
		t.Fatalf("partial %q", partial.Text)
	}
	fixture.transcription.commit("nicht die Zeit gibst.")
	utterance, skipped := fixture.await(EventUtterance, 2)
	if utterance.Text != "Das Problem ist, dass du mir nicht die Zeit gibst." {
		t.Fatalf("utterance %q", utterance.Text)
	}
	for _, event := range skipped {
		if event.Turn == 1 && event.Kind != EventTurnDecision {
			t.Fatalf("the held reply leaked: %v", callKinds(skipped))
		}
	}
	end, events := fixture.await(EventTurnEnd, 2)
	if !hasAudio(events, 2, "pcm:Verstanden, ich warte.") || end.Timing.Wait > 50*time.Millisecond {
		t.Fatalf("end %+v events %v", end.Timing, callKinds(events))
	}
	_ = fixture.call.Close()
	history := fixture.call.History()
	if len(history) != 2 || history[0].Content != "Das Problem ist, dass du mir nicht die Zeit gibst." {
		t.Fatalf("history %+v", history)
	}
}

func TestCall_AnUnsureEndIsAskedAndAYesGetsTheAnswer(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) {
		options.TurnJudge = fakeJudge{"Und dann": 0.1}
		options.CheckInPrompt = "Bist du fertig?"
	}, replyTurn(0, "Held and dropped."), replyTurn(0, "Dann machen wir das so."))

	fixture.transcription.commit("Und dann")
	fixture.awaitModelCalls(1)
	_, events := fixture.await(EventTurnEnd, 2)
	if !hasAudio(events, 2, "pcm:Bist du fertig?") {
		t.Fatalf("no check-in: %v", callKinds(events))
	}
	fixture.transcription.commit("Ja, ich bin fertig.")
	utterance, _ := fixture.await(EventUtterance, 3)
	if utterance.Text != "Und dann" {
		t.Fatalf("utterance %q", utterance.Text)
	}
	fixture.await(EventTurnEnd, 3)
	_ = fixture.call.Close()
	history := fixture.call.History()
	if len(history) != 2 || history[0].Content != "Und dann" || strings.Contains(history[1].Content, "fertig?") {
		t.Fatalf("history %+v", history) // the prompt is not part of it
	}
}

func TestCall_ANoToTheCheckInLetsTheCallerGoOn(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) {
		options.TurnJudge = fakeJudge{"Ich wollte noch": 0.1}
		options.GoAheadPrompt = "Okay, schieß los."
	}, replyTurn(0, "Held and dropped."), replyTurn(0, "Gute Idee."))

	fixture.transcription.commit("Ich wollte noch")
	fixture.awaitModelCalls(1)
	fixture.await(EventTurnEnd, 2) // the check-in
	fixture.transcription.commit("Nein, warte.")
	_, events := fixture.await(EventTurnEnd, 3)
	if !hasAudio(events, 3, "pcm:Okay, schieß los.") {
		t.Fatalf("no go-ahead: %v", callKinds(events))
	}
	time.Sleep(playbackSlack + 50*time.Millisecond)
	fixture.transcription.commit("einen Kuchen backen.")
	utterance, _ := fixture.await(EventUtterance, 4)
	if utterance.Text != "Ich wollte noch einen Kuchen backen." {
		t.Fatalf("utterance %q", utterance.Text)
	}
}

func TestCall_MoreWordsAnswerTheCheckInAsPartOfTheTurn(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) { options.TurnJudge = fakeJudge{"Weil": 0.1} },
		replyTurn(0, "Held and dropped."), replyTurn(0, "Klar."))

	fixture.transcription.commit("Weil")
	fixture.awaitModelCalls(1)
	fixture.await(EventReplyAudio, 2) // the check-in plays
	fixture.transcription.commit("es regnet.")
	utterance, _ := fixture.await(EventUtterance, 3)
	if utterance.Text != "Weil es regnet." {
		t.Fatalf("utterance %q", utterance.Text)
	}
}

func TestCall_SpeechInTheHoldKeepsTheReplyBack(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) {
		options.TurnJudge = fakeJudge{"und dann": 0.5}
		options.MaximumTurnWait = 400 * time.Millisecond // a hold of 100 ms at 0.5
	}, replyTurn(0, "Never heard."), replyTurn(0, "Gut."))

	fixture.transcription.commit("und dann")
	fixture.await(EventTurnDecision, 1)
	fixture.awaitModelCalls(1)
	loud := pcmFrame(1600, 16384) // -6 dBFS: speech
	quiet := make([]byte, 3200)
	_ = fixture.call.Write(quiet)
	_ = fixture.call.Write(loud)
	time.Sleep(250 * time.Millisecond) // past the 100 ms hold: speech extended it
	fixture.transcription.commit("ging es weiter.")
	utterance, skipped := fixture.await(EventUtterance, 2)
	if utterance.Text != "und dann ging es weiter." {
		t.Fatalf("utterance %q, before: %v", utterance.Text, callKinds(skipped))
	}
}

func TestVoiceActivity(t *testing.T) {
	activity := &voiceActivity{}
	quiet, loud := pcmFrame(160, 64), pcmFrame(160, 8192) // -54 and -12 dBFS
	if activity.speech(quiet) || !activity.speech(loud) || activity.speech(nil) {
		t.Fatal("quiet is speech or loud is not")
	}
}

// pcmFrame is samples of 16-bit PCM alternating between +level and -level.
func pcmFrame(samples int, level int16) []byte {
	frame := make([]byte, 0, 2*samples)
	for index := range samples {
		sample := level
		if index%2 == 1 {
			sample = -level
		}
		frame = binary.LittleEndian.AppendUint16(frame, uint16(sample)) //nolint:gosec // the bits of a signed sample
	}
	return frame
}

func TestDecisionTurnJudge(t *testing.T) {
	stub := llmtest.NewStubClient()
	stub.ScriptDecisions(
		llmtest.DecisionScript{Response: llm.DecisionResponse{Answers: map[string]llm.DecisionAnswer{"finished": {Kind: llm.DecisionNoul, Noul: 0.83}}}},
		llmtest.DecisionScript{Err: llm.ErrServerError},
	)
	judge := NewDecisionTurnJudge(stub, "")
	finished, err := judge.Finished(t.Context(), "dass du mir.", "Hallo.")
	if err != nil || finished != 0.83 {
		t.Fatalf("finished %v err %v", finished, err)
	}
	request := stub.DecisionRequests()[0]
	state, _ := request.State.(map[string]any)
	if request.Model != DefaultTurnJudgeModel || state["utterance"] != "dass du mir" || state["assistant_said_before"] != "Hallo." ||
		request.Questions["finished"].Kind != llm.DecisionNoul {
		t.Fatalf("request %+v", request)
	}
	if _, err := judge.Finished(t.Context(), "x", ""); !errors.Is(err, llm.ErrServerError) {
		t.Fatalf("failure %v", err)
	}
}

// failingJudge always fails: the call falls back to TextTurnJudge.
type failingJudge struct{}

func (failingJudge) Finished(context.Context, string, string) (float64, error) {
	return 0, errors.New("judge down")
}

func TestCall_AFailedJudgeFallsBackToTheText(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) { options.TurnJudge = failingJudge{} }, replyTurn(0, "Noon."))
	fixture.transcription.commit("What time is it?")
	decision, _ := fixture.await(EventTurnDecision, 1)
	if decision.Confidence != 0.9 {
		t.Fatalf("decision %+v", decision)
	}
	fixture.await(EventTurnEnd, 1)
}

func TestTextTurnJudge(t *testing.T) {
	for utterance, want := range map[string]float64{
		"":                        0,
		"dass du mir":             0.1,
		"Dass du mir nicht,":      0.1,
		"and the":                 0.1,
		"I was thinking -":        0.1,
		"Wie spät ist es?":        0.9,
		"Mach das Licht an!":      0.9,
		"Das ist alles.":          0.6,
		"Erzähl mir einen Witz":   0.5,
		"Ähm, also ich wollte äh": 0.1,
	} {
		if got, _ := TextTurnJudge.Finished(t.Context(), utterance, ""); got != want {
			t.Errorf("%q: %v, want %v", utterance, got, want)
		}
	}
}

func TestWithoutGuessedStop(t *testing.T) {
	for utterance, want := range map[string]string{"zu schnell.": "zu schnell", "Wirklich?": "Wirklich?", "und dann...": "und dann...", " Ja. ": "Ja"} {
		if got := withoutGuessedStop(utterance); got != want {
			t.Errorf("%q: %q, want %q", utterance, got, want)
		}
	}
}

func TestJoinUtterances(t *testing.T) {
	for _, example := range []struct{ first, second, want string }{
		{"", "Hallo.", "Hallo."},
		{"Hallo.", "", "Hallo."},
		{"dass du mir ...", "Nicht die Zeit gibst.", "dass du mir nicht die Zeit gibst."},
		{"zu schnell.", "Die Antwort präsentierst.", "zu schnell die Antwort präsentierst."},
		{"und dann…", "Über Nacht", "und dann über Nacht"},
		{"Wirklich?", "Ja, wirklich.", "Wirklich? Ja, wirklich."},
		{"Book a table", "for two people", "Book a table for two people"},
	} {
		if got := joinUtterances(example.first, example.second); got != example.want {
			t.Errorf("join(%q, %q) = %q, want %q", example.first, example.second, got, example.want)
		}
	}
}

func TestWithProsody(t *testing.T) {
	for _, example := range []struct{ words, prosody, want float64 }{
		{0.77, 0.39, 0.53515}, {0.9, 0.8, 0.81}, {1, 0, 0.5}, {0.5, 2, 0.5}, {0.5, -1, 0.25},
	} {
		if got := withProsody(example.words, example.prosody); math.Abs(got-example.want) > 1e-9 {
			t.Errorf("withProsody(%v, %v) = %v, want %v", example.words, example.prosody, got, example.want)
		}
	}
}

func TestCall_TheSoundWeighsInWithTurnPrediction(t *testing.T) {
	fixture := startCall(t, &fakeLiveSpeaker{}, func(options *CallOptions) {
		options.TurnJudge = fakeJudge{"Dass du mir nicht die Zeit gibst.": 0.8}
		options.Transcription.Commit = llm.CommitTurnPrediction
		options.CheckInBelow = -1
	}, replyTurn(0, "Ok."))
	fixture.transcription.transcripts <- llm.LiveTranscript{Kind: llm.LiveTranscriptPartial, Text: "Dass du mir nicht die Zeit gibst", TurnProbability: 0.2}
	fixture.transcription.commit("Dass du mir nicht die Zeit gibst.")
	decision, _ := fixture.await(EventTurnDecision, 1)
	if decision.Words != 0.8 || decision.Prosody != 0.2 || math.Abs(decision.Confidence-0.48) > 1e-9 {
		t.Fatalf("decision %+v", decision)
	}
}

func TestTurnWait(t *testing.T) {
	for finished, want := range map[float64]time.Duration{0: 2 * time.Second, 0.5: time.Second, 0.75: 500 * time.Millisecond, 1: 0, -1: 2 * time.Second, 2: 0} {
		if got := turnWait(finished, 2*time.Second); got != want {
			t.Errorf("turnWait(%v) = %v, want %v", finished, got, want)
		}
	}
}

func TestClassifyCheckInAnswer(t *testing.T) {
	for text, want := range map[string]checkInAnswer{
		"Ja.":                     checkInDone,
		"Ja, ich bin fertig.":     checkInDone,
		"Yes, that's it.":         checkInDone,
		"Genau, das war's.":       checkInDone,
		"Nein.":                   checkInMore,
		"Nein, warte kurz.":       checkInMore,
		"Not yet.":                checkInMore,
		"Moment.":                 checkInMore,
		"Ja, und dann noch Brot.": checkInOther,
		"es regnet":               checkInOther,
		"...":                     checkInOther,
	} {
		if got := classifyCheckInAnswer(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}
