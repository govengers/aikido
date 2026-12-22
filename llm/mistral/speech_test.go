package mistral

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/govengers/aikido/llm"
)

// writeJSONClip answers like Mistral: the clip as base64 audio_data.
func writeJSONClip(clip []byte) func(http.ResponseWriter, *http.Request, speechBody) {
	return func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]string{"audio_data": base64.StdEncoding.EncodeToString(clip)})
	}
}

// writeRawClip answers like an OpenAI-compatible server: the clip itself.
func writeRawClip(contentType string, clip []byte) func(http.ResponseWriter, *http.Request, speechBody) {
	return func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
		writer.Header().Set("Content-Type", contentType)
		_, _ = writer.Write(clip)
	}
}

func TestSpeak(t *testing.T) {
	t.Parallel()
	floatWAV := append(streamedWAVHeader(wavFloat, 1, SampleRate, 32), floatSamples(0.5, -0.25)...)
	integerWAV := append(streamedWAVHeader(wavIntegerPCM, 1, SampleRate, 16), integerSamples(1000, -2000)...)
	testCases := []struct {
		name            string
		dialect         Dialect
		key             string
		request         llm.SpeechRequest
		answer          func(http.ResponseWriter, *http.Request, speechBody)
		wantAudio       []byte
		wantContentType string
		wantBody        speechBody
	}{
		{
			name: "Mistral mp3", dialect: DialectMistral, key: testKey,
			request:   llm.SpeechRequest{Input: "Hallo.", Voice: VoiceHeidi},
			answer:    writeJSONClip([]byte("ID3 mp3")),
			wantAudio: []byte("ID3 mp3"), wantContentType: "audio/mpeg",
			wantBody: speechBody{Model: ModelVoxtralMiniTTS31, Input: "Hallo.", VoiceID: VoiceHeidi, ResponseFormat: formatMP3},
		},
		{
			name: "Mistral pcm from float WAV", dialect: DialectMistral, key: testKey,
			request:   llm.SpeechRequest{Model: "voxtral-mini-tts-latest", Input: "Hallo.", Format: formatPCM},
			answer:    writeJSONClip(floatWAV),
			wantAudio: integerSamples(16384, -8192), wantContentType: "audio/pcm",
			wantBody: speechBody{Model: "voxtral-mini-tts-latest", Input: "Hallo.", ResponseFormat: formatWAV},
		},
		{
			name: "local server pcm", dialect: DialectOpenAI,
			request:   llm.SpeechRequest{Input: "Hallo.", Voice: VoiceGermanFemale, Format: formatPCM},
			answer:    writeRawClip("audio/pcm", integerSamples(1000, -2000)),
			wantAudio: integerSamples(1000, -2000), wantContentType: "audio/pcm",
			wantBody: speechBody{Model: ModelVoxtral4BTTS2603, Input: "Hallo.", Voice: VoiceGermanFemale, ResponseFormat: formatPCM},
		},
		{
			name: "local server wav as it comes", dialect: DialectOpenAI,
			request:   llm.SpeechRequest{Input: "Hallo.", Format: formatWAV, Speed: new(float32(1))},
			answer:    writeRawClip("audio/wav", integerWAV),
			wantAudio: integerWAV, wantContentType: "audio/wav",
			wantBody: speechBody{Model: ModelVoxtral4BTTS2603, Input: "Hallo.", ResponseFormat: formatWAV},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			server := newFakeServer(t, testCase.answer)
			response, err := server.client(t, testCase.dialect, testCase.key).Speak(t.Context(), testCase.request)
			if err != nil {
				t.Fatalf("Speak: %v", err)
			}
			if !bytes.Equal(response.Audio, testCase.wantAudio) || response.ContentType != testCase.wantContentType {
				t.Errorf("response %x %q, want %x %q", response.Audio, response.ContentType, testCase.wantAudio, testCase.wantContentType)
			}
			request := server.request(t)
			if request.body != testCase.wantBody {
				t.Errorf("body %+v, want %+v", request.body, testCase.wantBody)
			}
			if _, sent := request.raw["speed"]; sent {
				t.Error("speed sent")
			}
			wantAuthorization := ""
			if testCase.key != "" {
				wantAuthorization = "Bearer " + testCase.key
			}
			if request.authorization != wantAuthorization {
				t.Errorf("Authorization %q, want %q", request.authorization, wantAuthorization)
			}
		})
	}
}

func TestSpeakRejectsBeforeSending(t *testing.T) {
	t.Parallel()
	server := newFakeServer(t, writeJSONClip([]byte("mp3")))
	client := server.client(t, DialectMistral, testKey)
	for name, request := range map[string]llm.SpeechRequest{
		"no input": {Input: " "},
		"format":   {Input: "Hallo.", Format: "aac"},
		"speed":    {Input: "Hallo.", Speed: new(float32(1.5))},
	} {
		if _, err := client.Speak(t.Context(), request); !errors.Is(err, llm.ErrInvalidRequest) {
			t.Errorf("%s: %v, want ErrInvalidRequest", name, err)
		}
	}
	if len(server.requests) != 0 {
		t.Errorf("%d requests sent", len(server.requests))
	}
}

func TestSpeakInvalidAnswers(t *testing.T) {
	t.Parallel()
	stereo := append(streamedWAVHeader(wavIntegerPCM, 2, SampleRate, 16), integerSamples(1, 2)...)
	testCases := map[string]struct {
		format string
		answer func(http.ResponseWriter, *http.Request, speechBody)
	}{
		"JSON without audio": {answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"id":"x"}`))
		}},
		"JSON that does not decode": {answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writer.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = writer.Write([]byte(`{"audio_data":`))
		}},
		"audio_data no base64": {answer: func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"audio_data":"%%%"}`))
		}},
		"empty raw body":    {answer: writeRawClip("audio/mpeg", nil)},
		"stereo pcm":        {format: formatPCM, answer: writeRawClip("audio/wav", stereo)},
		"truncated WAV pcm": {format: formatPCM, answer: writeRawClip("audio/wav", []byte("RIFF\x00\x00"))},
	}
	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newFakeServer(t, testCase.answer)
			_, err := server.client(t, DialectOpenAI, "").Speak(t.Context(), llm.SpeechRequest{Input: "Hallo.", Format: testCase.format})
			if !errors.Is(err, llm.ErrInvalidResponse) {
				t.Errorf("Speak = %v, want ErrInvalidResponse", err)
			}
		})
	}
}
