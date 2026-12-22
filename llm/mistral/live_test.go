package mistral

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/govengers/aikido/llm"
)

func TestSpeakLive(t *testing.T) {
	t.Parallel()
	floatWAV := append(streamedWAVHeader(wavFloat, 1, SampleRate, 32), floatSamples(0.5, -0.5, 0.25)...)
	integerAudio := integerSamples(7, -7, 300)
	testCases := []struct {
		name     string
		dialect  Dialect
		key      string
		request  llm.LiveSpeechRequest
		answer   func(http.ResponseWriter, *http.Request, speechBody)
		want     []byte
		wantBody speechBody
	}{
		{
			name: "Mistral streams float WAV", dialect: DialectMistral, key: testKey,
			request: llm.LiveSpeechRequest{Voice: VoiceJonas},
			answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
				writeEvents(writer, true, mistralDeltas(split(floatWAV, 7)...)...)
			},
			want:     integerSamples(16384, -16384, 8192),
			wantBody: speechBody{Model: ModelVoxtralMiniTTS31, Input: "Hallo.", VoiceID: VoiceJonas, ResponseFormat: formatWAV, Stream: true},
		},
		{
			name: "local server streams 16-bit PCM", dialect: DialectOpenAI,
			request: llm.LiveSpeechRequest{Model: "voxtral-4b-tts", Voice: VoiceGermanMale, SampleRate: SampleRate},
			answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
				writeEvents(writer, false, localDeltas(split(integerAudio, 3)...)...)
			},
			want:     integerAudio,
			wantBody: speechBody{Model: "voxtral-4b-tts", Input: "Hallo.", Voice: VoiceGermanMale, ResponseFormat: formatPCM, Stream: true},
		},
		{
			name: "local server sends chunked PCM", dialect: DialectOpenAI,
			request: llm.LiveSpeechRequest{Model: "mlx-community/Voxtral-4B-TTS-2603-mlx-bf16", Voice: VoiceGermanFemale},
			answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
				writeChunks(writer, "audio/pcm", split(integerAudio, 3)...)
			},
			want:     integerAudio,
			wantBody: speechBody{Model: "mlx-community/Voxtral-4B-TTS-2603-mlx-bf16", Input: "Hallo.", Voice: VoiceGermanFemale, ResponseFormat: formatPCM, Stream: true},
		},
		{
			name: "local server sends chunked WAV", dialect: DialectOpenAI,
			request: llm.LiveSpeechRequest{Model: "any"},
			answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
				writeChunks(writer, "audio/wav", split(append(streamedWAVHeader(wavIntegerPCM, 1, SampleRate, 16), integerAudio...), 5)...)
			},
			want:     integerAudio,
			wantBody: speechBody{Model: "any", Input: "Hallo.", ResponseFormat: formatPCM, Stream: true},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			server := newFakeServer(t, testCase.answer)
			speech, err := server.client(t, testCase.dialect, testCase.key).SpeakLive(t.Context(), testCase.request)
			if err != nil {
				t.Fatalf("SpeakLive: %v", err)
			}
			defer speech.Close()
			if err := speech.Say("Hallo."); err != nil {
				t.Fatal(err)
			}
			if err := speech.Finish(); err != nil {
				t.Fatal(err)
			}
			if sound := collect(t, speech); !bytes.Equal(sound, testCase.want) {
				t.Errorf("sound %v, want %v", sound, testCase.want)
			}
			if err := speech.Err(); err != nil {
				t.Errorf("Err = %v", err)
			}
			if request := server.request(t); request.body != testCase.wantBody {
				t.Errorf("body %+v, want %+v", request.body, testCase.wantBody)
			}
		})
	}
}

// TestSpeakLiveJoinsQueuedTexts: the texts said while a generation streams
// go out as one, in order, after it.
func TestSpeakLiveJoinsQueuedTexts(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := newFakeServer(t, func(writer http.ResponseWriter, _ *http.Request, body speechBody) {
		if body.Input == "Eins." {
			<-release
		}
		writeEvents(writer, false, localDeltas([]byte(body.Input[:2]))...)
	})
	speech, err := server.client(t, DialectOpenAI, "").SpeakLive(t.Context(), llm.LiveSpeechRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer speech.Close()
	for _, text := range []string{"Eins.", " Zwei. ", "", "Drei."} {
		if err := speech.Say(text); err != nil {
			t.Fatal(err)
		}
		if text == "Eins." {
			server.request(t) // the first generation is under way
		}
	}
	close(release)
	if err := speech.Finish(); err != nil {
		t.Fatal(err)
	}
	if sound := collect(t, speech); string(sound) != "EiZw" {
		t.Errorf("sound %q, want the first two bytes of each generation", sound)
	}
	if request := server.request(t); request.body.Input != "Zwei. Drei." {
		t.Errorf("second generation %q, want both queued texts", request.body.Input)
	}
	if len(server.requests) != 0 {
		t.Errorf("%d more requests", len(server.requests))
	}
}

func TestSpeakLiveFailures(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		answer func(http.ResponseWriter, *http.Request, speechBody)
		want   error
	}{
		{name: "refused", want: llm.ErrAuthentication, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writer.WriteHeader(http.StatusUnauthorized)
		}},
		{name: "error event", want: llm.ErrServerError, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeEvents(writer, false, map[string]any{"type": "error", "error": map[string]string{"message": "model lock"}})
		}},
		{name: "cut off", want: llm.ErrServerError, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeEvents(writer, true, mistralDeltas(integerSamples(1))[:1]...)
		}},
		{name: "audio no base64", want: llm.ErrInvalidResponse, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeEvents(writer, false, map[string]any{"type": "speech.audio.delta", "audio": "%%%"})
		}},
		{name: "event no JSON", want: llm.ErrInvalidResponse, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writer.Header().Set("Content-Type", "text/event-stream")
			_, _ = writer.Write([]byte("data: {nope\n\n"))
		}},
		{name: "stereo WAV", want: llm.ErrInvalidResponse, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeEvents(writer, true, mistralDeltas(streamedWAVHeader(wavIntegerPCM, 2, SampleRate, 16))...)
		}},
		{name: "ends inside the WAV header", want: llm.ErrInvalidResponse, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeEvents(writer, true, mistralDeltas([]byte("RIFF"))...)
		}},
		{name: "chunks broken off", want: llm.ErrServerError, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeChunks(writer, "audio/pcm", integerSamples(1, 2))
			panic(http.ErrAbortHandler) // drops the connection mid-body
		}},
		{name: "chunked stereo WAV", want: llm.ErrInvalidResponse, answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writeChunks(writer, "audio/wav", streamedWAVHeader(wavIntegerPCM, 2, SampleRate, 16))
		}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			server := newFakeServer(t, testCase.answer)
			speech, err := server.client(t, DialectMistral, testKey).SpeakLive(t.Context(), llm.LiveSpeechRequest{})
			if err != nil {
				t.Fatal(err)
			}
			defer speech.Close()
			if err := speech.Say("Hallo."); err != nil {
				t.Fatal(err)
			}
			collect(t, speech)
			if err := speech.Err(); !errors.Is(err, testCase.want) {
				t.Errorf("Err = %v, want %v", err, testCase.want)
			}
			if err := speech.Say("Noch was."); !errors.Is(err, testCase.want) || !errors.Is(err, errSpeechOver) {
				t.Errorf("Say after the failure = %v", err)
			}
		})
	}
}

func TestSpeakLiveDoneMarkerAndUnknownEvents(t *testing.T) {
	t.Parallel()
	server := newFakeServer(t, func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
		writeEvents(writer, false, map[string]any{"type": "speech.session"}, map[string]any{"audio": "AQI="})
		_, _ = writer.Write([]byte(": keepalive\n\ndata: [DONE]\n\n"))
	})
	speech, err := server.client(t, DialectOpenAI, "").SpeakLive(t.Context(), llm.LiveSpeechRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer speech.Close()
	if err := speech.Say("Hallo."); err != nil {
		t.Fatal(err)
	}
	if err := speech.Finish(); err != nil {
		t.Fatal(err)
	}
	if sound := collect(t, speech); !bytes.Equal(sound, []byte{1, 2}) || speech.Err() != nil {
		t.Errorf("sound %v, Err %v", sound, speech.Err())
	}
}

// TestSpeakLiveClose: Close stops a speech mid-stream, without an error.
func TestSpeakLiveClose(t *testing.T) {
	t.Parallel()
	server := newFakeServer(t, func(writer http.ResponseWriter, request *http.Request, _ speechBody) {
		writeEvents(writer, false, localDeltas(integerSamples(5))[:1]...)
		<-request.Context().Done()
	})
	speech, err := server.client(t, DialectOpenAI, "").SpeakLive(t.Context(), llm.LiveSpeechRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := speech.Say("Eine lange Geschichte."); err != nil {
		t.Fatal(err)
	}
	if chunk := <-speech.Audio(); !bytes.Equal(chunk, integerSamples(5)) {
		t.Errorf("first chunk %v", chunk)
	}
	if err := speech.Close(); err != nil {
		t.Fatal(err)
	}
	collect(t, speech)
	if err := speech.Err(); err != nil {
		t.Errorf("Err after Close = %v", err)
	}
	if err := speech.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
}

// TestSpeakLiveContextEnd: a speech whose context ends reports it.
func TestSpeakLiveContextEnd(t *testing.T) {
	t.Parallel()
	server := newFakeServer(t, func(writer http.ResponseWriter, request *http.Request, _ speechBody) {
		writeEvents(writer, false, localDeltas(integerSamples(5))[:1]...)
		<-request.Context().Done()
	})
	ctx, cancel := context.WithCancel(t.Context())
	speech, err := server.client(t, DialectOpenAI, "").SpeakLive(ctx, llm.LiveSpeechRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer speech.Close()
	if err := speech.Say("Eine lange Geschichte."); err != nil {
		t.Fatal(err)
	}
	<-speech.Audio()
	cancel()
	collect(t, speech)
	if err := speech.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("Err = %v, want context.Canceled", err)
	}
}

func TestSpeakLiveWithoutText(t *testing.T) {
	t.Parallel()
	server := newFakeServer(t, func(http.ResponseWriter, *http.Request, speechBody) {})
	client := server.client(t, DialectOpenAI, "")
	if _, err := client.SpeakLive(t.Context(), llm.LiveSpeechRequest{SampleRate: 16000}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Errorf("16 kHz: %v, want ErrInvalidRequest", err)
	}
	speech, err := client.SpeakLive(t.Context(), llm.LiveSpeechRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer speech.Close()
	if err := speech.Say("  "); err != nil {
		t.Errorf("blank Say = %v", err)
	}
	if err := errors.Join(speech.Finish(), speech.Finish()); err != nil {
		t.Errorf("Finish twice = %v", err)
	}
	if err := speech.Say("Zu spät."); !errors.Is(err, llm.ErrInvalidRequest) || !strings.Contains(err.Error(), "after Finish") {
		t.Errorf("Say after Finish = %v", err)
	}
	if sound := collect(t, speech); len(sound) != 0 || speech.Err() != nil {
		t.Errorf("sound %v, Err %v", sound, speech.Err())
	}
	if len(server.requests) != 0 {
		t.Errorf("%d requests for no text", len(server.requests))
	}
}

func TestEventErrorMessage(t *testing.T) {
	t.Parallel()
	testCases := map[string]struct {
		event streamEvent
		want  string
	}{
		"nested":  {event: streamEvent{Error: []byte(`{"message":"model lock"}`)}, want: "model lock"},
		"string":  {event: streamEvent{Error: []byte(`"generation failed"`)}, want: "generation failed"},
		"object":  {event: streamEvent{Error: []byte(`{"code":3}`)}, want: `{"code":3}`},
		"message": {event: streamEvent{Message: "too long"}, want: "too long"},
		"nothing": {want: "error event without a message"},
	}
	for name, testCase := range testCases {
		if got := eventErrorMessage(testCase.event); got != testCase.want {
			t.Errorf("%s: %q, want %q", name, got, testCase.want)
		}
	}
}
