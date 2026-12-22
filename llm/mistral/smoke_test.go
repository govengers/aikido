//go:build smoke

package mistral

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/govengers/aikido/llm"
	"github.com/govengers/aikido/llm/openrouter"
)

// TestSmoke_SpeakLive speaks two German sentences live, and one with Speak,
// on each server that is configured: Mistral's API with MISTRAL_API_KEY, a local
// OpenAI-compatible server with AIKIDO_VOXTRAL_URL (its root up to /v1) and
// AIKIDO_VOXTRAL_MODEL. With OPENROUTER_API_KEY the sound is transcribed
// back, so a listener (here a model) must understand it.
func TestSmoke_SpeakLive(t *testing.T) {
	if os.Getenv("AIKIDO_LIVE_SMOKE") != "1" {
		t.Skip("set AIKIDO_LIVE_SMOKE=1 to run the live smoke test")
	}
	targets := map[string]struct {
		options *Options
		request llm.LiveSpeechRequest
	}{}
	if key := os.Getenv("MISTRAL_API_KEY"); key != "" {
		targets["mistral"] = struct {
			options *Options
			request llm.LiveSpeechRequest
		}{&Options{APIKey: key}, llm.LiveSpeechRequest{Voice: VoiceHeidi}}
	}
	if baseURL := os.Getenv("AIKIDO_VOXTRAL_URL"); baseURL != "" {
		targets["local"] = struct {
			options *Options
			request llm.LiveSpeechRequest
		}{&Options{BaseURL: baseURL, Dialect: DialectOpenAI}, llm.LiveSpeechRequest{Model: os.Getenv("AIKIDO_VOXTRAL_MODEL"), Voice: VoiceGermanFemale}}
	}
	if len(targets) == 0 {
		t.Skip("neither MISTRAL_API_KEY nor AIKIDO_VOXTRAL_URL is set")
	}
	for name, target := range targets {
		t.Run(name, func(t *testing.T) {
			httpClient := &http.Client{}
			defer httpClient.CloseIdleConnections() // goleak: no keep-alive connection outlives the test
			target.options.HTTPClient = httpClient
			client, err := NewClient(target.options)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			sound := speakLive(ctx, t, client, target.request, "Die Dusche kommt an die Fensterwand.", "Das Waschbecken kommt gleich daneben.")
			if seconds := float64(len(sound)) / 2 / SampleRate; seconds < 1.5 {
				t.Fatalf("%.2f s of sound, want two sentences", seconds)
			}
			transcribeBack(ctx, t, sound, "dusche")

			start := time.Now()
			clip, err := client.Speak(ctx, llm.SpeechRequest{Model: target.request.Model, Voice: target.request.Voice, Input: "Der Spiegel hängt über dem Waschbecken.", Format: formatPCM})
			if err != nil {
				t.Fatalf("Speak: %v", err)
			}
			t.Logf("Speak: %.2f s of sound in %v", float64(len(clip.Audio))/2/SampleRate, time.Since(start).Round(time.Millisecond))
			transcribeBack(ctx, t, clip.Audio, "spiegel")
		})
	}
}

// speakLive says the first sentence, the others once its first sound came,
// as a reply that is still being written, and returns the sound. It logs
// when the first sound came.
func speakLive(ctx context.Context, t *testing.T, client *Client, request llm.LiveSpeechRequest, sentences ...string) []byte {
	t.Helper()
	start := time.Now()
	speech, err := client.SpeakLive(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer speech.Close()
	if err := speech.Say(sentences[0]); err != nil {
		t.Fatal(err)
	}
	sound, open := <-speech.Audio()
	firstAudio := time.Since(start)
	for _, sentence := range sentences[1:] {
		if err := speech.Say(sentence); err != nil {
			t.Fatal(err)
		}
	}
	if err := speech.Finish(); err != nil {
		t.Fatal(err)
	}
	chunks := 1
	for chunk := range speech.Audio() {
		chunks++
		sound = append(sound, chunk...)
	}
	if !open {
		chunks = 0
	}
	if err := speech.Err(); err != nil {
		t.Fatalf("speech: %v", err)
	}
	total := time.Since(start)
	seconds := float64(len(sound)) / 2 / SampleRate
	t.Logf("first sound after %v, %d chunks, %.2f s of sound in %v (%.2fx real time)", firstAudio.Round(time.Millisecond), chunks, seconds, total.Round(time.Millisecond), total.Seconds()/seconds)
	return sound
}

// transcribeBack transcribes the sound through OpenRouter and wants word in
// it; without OPENROUTER_API_KEY it only logs that it did not.
func transcribeBack(ctx context.Context, t *testing.T, sound []byte, word string) {
	t.Helper()
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		t.Log("OPENROUTER_API_KEY is not set: the sound is not transcribed back")
		return
	}
	httpClient := &http.Client{}
	defer httpClient.CloseIdleConnections() // goleak: no keep-alive connection outlives the test
	transcriber, err := openrouter.NewClient(&openrouter.Options{APIKey: key, XTitle: "aikido-smoke", HTTPClient: httpClient})
	if err != nil {
		t.Fatal(err)
	}
	text, _, err := llm.Transcribe(ctx, transcriber, llm.TranscribeRequest{Audio: wavFile(sound), Format: "wav", Hint: "The speaker speaks German."})
	if err != nil || !strings.Contains(strings.ToLower(text), word) {
		t.Errorf("transcript %q, %v; want %q in it", text, err, word)
	}
	t.Logf("transcript %q", text)
}

// wavFile wraps 16-bit mono PCM at SampleRate in a WAV header.
func wavFile(sound []byte) []byte {
	var file bytes.Buffer
	write := func(value any) { _ = binary.Write(&file, binary.LittleEndian, value) }
	file.WriteString("RIFF")
	write(uint32(36 + len(sound))) //nolint:gosec // G115: a smoke clip is seconds long
	file.WriteString("WAVEfmt ")
	write(uint32(16))
	write(uint16(wavIntegerPCM))
	write(uint16(1))
	write(uint32(SampleRate))
	write(uint32(2 * SampleRate))
	write(uint16(2))
	write(uint16(16))
	file.WriteString("data")
	write(uint32(len(sound))) //nolint:gosec // G115: a smoke clip is seconds long
	file.Write(sound)
	return file.Bytes()
}
