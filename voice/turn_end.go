package voice

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/govengers/aikido/llm"
)

// DefaultTurnJudgeModel is the decision model NewDecisionTurnJudge asks when
// it names none: about 0.2 s a question on OpenRouter (12.2026).
const DefaultTurnJudgeModel = "typesafe/jev-1.16"

// turnJudgeTimeout bounds one judgement; a slower or failed one falls back to
// the text heuristic.
const turnJudgeTimeout = 1500 * time.Millisecond

// turnQuestion is what a decision model is asked about the caller's words.
const turnQuestion = "The speaker talks to a voice assistant and just paused. Has the speaker finished their turn, " +
	"so the assistant should answer now? Answer no if the words are grammatically or semantically unfinished, trail off, " +
	"or end on a conjunction, article, preposition, comma or filler. The assistant's last words are context."

// TurnJudge estimates whether the caller finished their turn when they
// paused. A Call waits the longer the lower the estimate, and asks when it
// stays low (CallOptions.CheckInBelow).
type TurnJudge interface {
	// Finished is the probability, 0 to 1, that utterance is a whole turn.
	// lastReply is what the assistant said before it, possibly empty.
	Finished(ctx context.Context, utterance, lastReply string) (float64, error)
}

// NewDecisionTurnJudge judges with a decision model through decider (an
// OpenRouter client): one yes/no question per pause. Empty model is
// DefaultTurnJudgeModel.
func NewDecisionTurnJudge(decider llm.Decider, model string) TurnJudge {
	if model == "" {
		model = DefaultTurnJudgeModel
	}
	return &decisionTurnJudge{decider: decider, model: model}
}

type decisionTurnJudge struct {
	decider llm.Decider
	model   string
}

func (j *decisionTurnJudge) Finished(ctx context.Context, utterance, lastReply string) (float64, error) {
	state := map[string]any{"utterance": withoutGuessedStop(utterance)}
	if lastReply != "" {
		state["assistant_said_before"] = lastReply
	}
	response, err := j.decider.Decide(ctx, llm.DecisionRequest{
		Model:     j.model,
		State:     state,
		Questions: map[string]llm.DecisionQuestion{"finished": llm.NoulQuestion(turnQuestion)},
	})
	if err != nil {
		return 0, fmt.Errorf("aikido/voice: turn judge: %w", err)
	}
	return response.Answers["finished"].Noul, nil
}

// withoutGuessedStop drops the full stop a transcriber puts at the end of
// every committed stretch: it says nothing about whether the speaker is done,
// and a decision model takes it for the end of a sentence (Jev 1.16 on an
// unfinished German clause: 0.54 with it, 0.04 without). An ellipsis, a
// question or an exclamation mark stay.
func withoutGuessedStop(utterance string) string {
	text := strings.TrimSpace(utterance)
	if strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "..") {
		return strings.TrimSuffix(text, ".")
	}
	return text
}

// TextTurnJudge judges by the words alone: a turn that ends on a comma, a
// dash, a filler or a word that needs a continuation ("und", "dass", "the")
// is unfinished, one that ends on . ? or ! is finished. It is the default and
// the fallback when a TurnJudge fails.
var TextTurnJudge TurnJudge = textTurnJudge{}

type textTurnJudge struct{}

// continuationWords end no German or English turn.
var continuationWords = map[string]bool{
	"und": true, "oder": true, "aber": true, "sondern": true, "dass": true, "weil": true, "wenn": true, "ob": true, "denn": true,
	"der": true, "die": true, "das": true, "den": true, "dem": true, "des": true, "ein": true, "eine": true, "einen": true, "einem": true,
	"zu": true, "mit": true, "für": true, "von": true, "in": true, "auf": true, "bei": true, "nach": true, "also": true,
	"mir": true, "dir": true, "ich": true, "du": true, "wir": true, "äh": true, "ähm": true, "öhm": true, "hm": true,
	"and": true, "or": true, "but": true, "that": true, "because": true, "if": true, "the": true, "a": true, "an": true, "to": true,
	"with": true, "for": true, "of": true, "so": true, "uh": true, "um": true, "like": true, "my": true, "your": true,
}

func (textTurnJudge) Finished(_ context.Context, utterance, _ string) (float64, error) {
	text := strings.TrimSpace(utterance)
	if text == "" {
		return 0, nil
	}
	fields := strings.Fields(text)
	last := fields[len(fields)-1]
	switch {
	case strings.HasSuffix(text, ","), strings.HasSuffix(text, "-"), strings.HasSuffix(text, "…"), strings.HasSuffix(text, "..."):
		return 0.1, nil
	case strings.HasSuffix(text, "?"), strings.HasSuffix(text, "!"):
		return 0.9, nil
	case continuationWords[normalizeWord(last)]: // also before a full stop the transcriber guessed
		return 0.1, nil
	case strings.HasSuffix(text, "."):
		return 0.6, nil // a transcriber's full stop is a weak sign
	default:
		return 0.5, nil
	}
}

// turnWait is how long a Call holds its reply after the caller paused with
// the probability finished that the turn is over: maximum at 0, nothing at
// 1, in proportion between. With the transcriber's own pause of about 0.5 s
// a sure end is answered after 0.5 s of silence, an estimate of 0.7 after
// 1.4 s, 0.3 after 2.6 s (MaximumTurnWait 3 s), close to the Claude app
// (about 1 s after a finished sentence, a 2.2 s pause in an unfinished one
// waited out, 18.12.2026).
func turnWait(finished float64, maximum time.Duration) time.Duration {
	open := 1 - math.Min(1, math.Max(0, finished))
	return time.Duration(open * float64(maximum))
}

// withProsody weighs the judge's estimate from the words with the
// transcriber's from the sound: a clause that is complete in writing but
// spoken with a voice that did not drop is not over. Measured on a live call
// (18.12.2026): unfinished stretches 0.00 to 0.07 from the sound, complete
// clauses the caller went on after 0.06 and 0.39 (the words: 0.64, 0.77),
// ends of turns 0.48 to 0.91. The sound halves the estimate at most, so a
// transcriber that misses a clear question delays it, never asks about it.
func withProsody(words, prosody float64) float64 {
	return words * (0.5 + 0.5*math.Min(1, math.Max(0, prosody)))
}

// checkInAnswer is what the caller's words after "are you done?" mean.
type checkInAnswer int

const (
	checkInOther checkInAnswer = iota // anything else: more words of the turn
	checkInDone                       // "ja", "fertig", "yes, that's it"
	checkInMore                       // "nein", "warte", "not yet"
)

var (
	doneWords = wordSet("ja", "jo", "jep", "jap", "genau", "fertig", "korrekt", "richtig", "stimmt", "passt",
		"yes", "yeah", "yep", "yup", "done", "finished", "correct", "right")
	// fillerWords may stand next to a yes without making it more: "ja, ich bin fertig", "yes, that's it".
	fillerWords = wordSet("ich", "bin", "bins", "das", "war", "wars", "es", "alles", "soweit", "danke", "i", "im", "am",
		"that", "thats", "s", "it", "all", "thanks", "okay", "ok")
	moreWords = wordSet("nein", "nee", "nö", "noch", "nicht", "warte", "moment", "sekunde", "kurz",
		"no", "nope", "not", "yet", "wait", "hold", "on", "second")
)

func wordSet(words ...string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, word := range words {
		set[word] = true
	}
	return set
}

// classifyCheckInAnswer reads the caller's answer to the check-in question.
// A short answer with a "no" or "wait" word is more, a yes alone (fillers
// allowed) is done, anything else continues the turn.
func classifyCheckInAnswer(text string) checkInAnswer {
	words := make([]string, 0, 8)
	for _, field := range strings.Fields(text) {
		if word := normalizeWord(field); word != "" {
			words = append(words, word)
		}
	}
	if len(words) == 0 {
		return checkInOther
	}
	var more, done, other int
	for _, word := range words {
		switch {
		case moreWords[word]:
			more++
		case doneWords[word]:
			done++
		case !fillerWords[word]:
			other++
		}
	}
	switch {
	case more > 0 && len(words) <= 4:
		return checkInMore
	case done > 0 && other == 0:
		return checkInDone
	default:
		return checkInOther
	}
}
