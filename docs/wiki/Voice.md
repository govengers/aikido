# Voice

`voice.Pipeline` wraps one agent turn with speech: text or recorded audio in, text or text plus speech out, all four combinations through one `Run` and one event stream. Audio input is transcribed with `llm.TranscribeDetailed`; speech output is synthesized sentence by sentence while the model is still writing, so playback starts before the answer is complete. The package has no web framework dependency.

## Pipeline

From [voice/example_test.go](../../voice/example_test.go) (`ExamplePipeline_Run`; a stub model and an echoing speech generator stand in for OpenRouter):

```go
	session, err := agent.NewSession(&agent.SessionOptions{
		ID: "kitchen-42", Client: model, History: memory.New(), Locker: agent.NewLocalLocker(), Model: "any/model",
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	pipeline, err := voice.New(&voice.Options{Speech: echoSpeech{}, SpokenStyle: voice.DefaultSpokenStyle})
	if err != nil {
		fmt.Println(err)
		return
	}
	events, err := pipeline.Run(context.Background(), session, voice.Input{Text: "Where does the shower go?", Output: voice.OutputSpeech})
	if err != nil {
		fmt.Println(err)
		return
	}
	for event := range events {
		switch event.Kind {
		case voice.EventSpeech:
			fmt.Printf("chunk %d: %s\n", event.Speech.Sequence, event.Speech.Text)
		case voice.EventDone:
			fmt.Println("done:", event.EndReason)
		default:
			// text deltas, transcript, tool and error events
		}
	}
```

`voice.Options`:

| Field | Default | Meaning |
|---|---|---|
| `Transcriber` | none | the `llm.Client` for audio input; without it audio input is `llm.ErrInvalidRequest` |
| `TranscribeModel` | `llm.DefaultTranscribeModel` | |
| `Vocabulary` | none | biases and corrects every transcript ([Media](Media.md#transcription-and-vocabulary)) |
| `Speech` | none | an `llm.SpeechGenerator`; without it speech output is `llm.ErrInvalidRequest` |
| `SpeechModel`, `Voice`, `Format` | `voice.DefaultSpeechModel` (`elevenlabs/eleven-v4-turbo`), `voice.DefaultVoice` (`sarah`), `mp3` | |
| `Speed` | provider default | `*float32` |
| `SpeechUSDPerCharacter` | 0 | price per synthesized character, the only way to a speech cost (eleven-v4-turbo lists 0.00002) |
| `SpeechConcurrency` | 2 | parallel synthesis calls; chunks still arrive in order |
| `SpokenStyle` | none | appended to the system prompt for speech turns; `voice.DefaultSpokenStyle` asks for short plain sentences |

`New` needs at least a `Transcriber` or a `Speech` generator. It copies the options, `Speed` and `Vocabulary` included, so changing them afterwards does not reach the Pipeline. `Run(ctx, runner, input)` takes any `voice.Runner` (`*agent.Session` is one) and a `voice.Input{Text | Audio + ContentType, Language, Output}`; invalid input is refused up front with `llm.ErrInvalidRequest`. `voice.Speakable(markdown)` is what turns a reply into speakable text: code, URLs and markup dropped.

## Events

| Kind | Fields |
|---|---|
| `EventTranscript` | `Text` (corrected), `Raw`; once, first. `Text` `""` is followed by `EventDone` with `voice.EndReasonNoSpeech` and the agent does not run |
| `EventText` | reply delta |
| `EventToolCall`, `EventToolResult` | passed through from the agent |
| `EventSpeech` | `Speech` (`voice.SpeechChunk{Sequence, Text, Audio, ContentType, GenerationID}`), in `Sequence` order |
| `EventError` | `Err`; with `Speech` set only that chunk failed and the turn goes on, otherwise `EventDone` follows |
| `EventDone` | `EndReason` (an `agent.EndReason` or `EndReasonNoSpeech`) and `Usage`; always last, exactly once |

Every `Run` ends with one `EventDone`, also once `ctx` is over (`EndReason` `cancelled` or `timeout`), so a timed-out turn still reports its cost. A consumer that stopped reading does not block the turn forever. Panics of the runner, the transcriber or the speech generator end the turn with `EventError` and `EventDone`.

## Usage

`voice.Usage` sums one turn: `Transcription` (`*llm.Usage`), `LLM` (sum over the agent's model calls), `LLMCalls` (one `llm.Usage` per call with provider, latency and throughput), `SpeechCharacters`, `SpeechCostUSD` (characters times `SpeechUSDPerCharacter`) and `CostUSD` over all three.

## HTTP handler

`voice.NewHandler(&voice.HandlerOptions{Pipeline, Session})` serves one turn per POST as NDJSON (`application/x-ndjson`, one JSON object per line, flushed per event). It mounts on anything that takes an `http.Handler` (`gin.WrapH` on gin).

- Request: `application/json` `{"text","output","language"}`, `multipart/form-data` with an `audio` file part (or a `text` field) plus `output` and `language`, or a raw `audio/*` body with `?output=` and `?language=`.
- Lines: `{"type":"transcript",...}`, `text`, `tool_call`, `tool_result`, `speech` (`seq`, `text`, `content_type`, base64 `audio`), `error`, and the final `done` with `end_reason` and `usage` (incl. `llm_calls`).
- `Session(request)` resolves the `voice.Runner` per request (auth, tenant, conversation); an error answers 400. Check authentication in a middleware in front for a 401. The handler restores a JSON body, so `Session` can decode extra fields from it again.
- `ToolResult` picks what of a tool result reaches the client; the default sends no content.
- `MaximumAudioBytes` (default 8 MiB, larger is 413) and `Timeout` (default 5 minutes). The turn runs detached from the request context, so a closed tab does not lose it.
- `WriteTimeout` (default 30 s) caps writing and flushing one line. A client that does not take a line within it counts as gone: the handler stops writing and drains the turn to its end. It needs a `ResponseWriter` that supports `http.ResponseController.SetWriteDeadline` (net/http's does); without one lines are written without a cap. The deadline is cleared after each line, so a turn may wait longer than `WriteTimeout` for its next event (a long tool call) without the stream being reset. A wrapper without `Flush` (logging or gzip middleware without `Unwrap`) still gets every line, unflushed.
- Input errors answer 4xx with `{"error": "..."}` before any line.

Complete program: [examples/voicebot](../../examples/voicebot/main.go), a push-to-talk page over an embedded corpus.

## Live calls

`voice.Pipeline` answers one recorded clip. A hands-free conversation that answers within a second runs on `voice.Call` instead: the caller's audio streams in while they speak, the reply is spoken while the model writes it.

```go
speech, err := elevenlabs.NewClient(&elevenlabs.Options{APIKey: key})
call, err := voice.StartCall(ctx, &voice.CallOptions{
	Transcriber:   speech,
	Transcription: llm.LiveTranscriptionRequest{Commit: llm.CommitTurnPrediction, SilenceThreshold: 700 * time.Millisecond},
	Speaker:       speech,
	Speech:        llm.LiveSpeechRequest{Voice: voiceID},
	Runner:        session, // *agent.Session, its system prompt asks for spoken style
	TurnJudge:     voice.NewDecisionTurnJudge(openRouterClient, ""), // Jev: has the caller finished?
	Greeting:      "Hi, what can I do for you?",
})
go func() { for audio := range microphone { _ = call.Write(audio) } }() // 16-bit mono PCM, 16 kHz
for event := range call.Events() { /* to the client */ }
```

- **Streaming providers.** `llm.LiveTranscriber` (PCM in, partial and committed transcripts out) and `llm.LiveSpeaker` (text in as it is written, PCM out) are optional capabilities like `SpeechGenerator`. `llm/elevenlabs` implements both: Scribe realtime (`scribe_v3_live`, commit strategies manual, `vad` and `turn_prediction`) and the text-to-dialogue stream-input socket (`eleven_v4_turbo`; the only streaming input of the v3 and v4 models). The first text of a speech is flushed, later text is held by the API for intonation.
- **Turns.** The transcriber's commit ends a stretch of speech, not yet the turn. The call estimates whether the caller finished: `CallOptions.TurnJudge` reads the words (`NewDecisionTurnJudge(openRouterClient, "")` asks the decision model `typesafe/jev-1.16`, about 0.2 s; the default `TextTurnJudge` reads the last word and the punctuation), and with `CommitTurnPrediction` the transcriber's estimate from the sound weighs in (estimate = words × (0.5 + 0.5 × sound)). The reply starts at once but is held for `MaximumTurnWait` (3 s) × (1 - estimate); nothing of it reaches `Events` before that (`EventTurnDecision` reports both estimates and the hold). Words or speech energy before the hold ran out keep it back; the next stretch joins the turn (the transcriber's full stop at the pause and the capital after it are dropped) and the held reply is dropped unheard. After the hold, `EventUtterance` follows and the reply plays, often at once since it was prepared in the hold. An estimate under `CheckInBelow` (0.25) asks `CheckInPrompt` once the hold passed in silence: a yes answers the turn, a no says `GoAheadPrompt` and keeps it open, more words continue it. The agent's text is cut into sentences (`Speakable`) and spoken while it streams (`EventReplyText`, `EventReplyAudio`); what the model says before a tool call is spoken while the tool runs. The speech socket opens beside the first model call.
- **Barge-in.** A reply counts as audible until its sound should have played out at the client (the PCM handed out, pauses and a 300 ms slack), also after `EventTurnEnd`: synthesis runs faster than playback. A partial transcript while a reply is audible sends `EventPause` (hold playback). `CallOptions.InterruptWords` (3) words that are not `Backchannels` stop the reply (`EventInterrupted`, drop unplayed audio). A committed backchannel ("mhm", "okay", "genau") or `ResumeAfter` (1.2 s) of silence sends `EventResume`. Echo cancellation belongs to the client (`getUserMedia` with `echoCancellation`), or the agent interrupts itself.
- **History of an interrupted reply.** What the caller heard stays, marked ` [interrupted by the user]`: the share of the sound played is taken as the share of the text, cut at a word; for a reply still being written, the text handed to the speech; tool calls of the cut reply are dropped. Words of a turn that was interrupted before it said anything open the next turn.
- **Timing.** `EventTurnEnd` carries `TurnTiming`: first text, first audio and total, measured from the commit.
- **Events of a turn carry its number.** A client drops the audio of an interrupted turn, also a chunk that arrives after `EventInterrupted`.
