package elevenlabs

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"go.uber.org/goleak"

	"github.com/govengers/aikido/llm"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

const testWait = 5 * time.Second

// fakeAPI is ElevenLabs' streaming API in a test server: handler gets every
// socket with the query it was opened with.
type fakeAPI struct {
	server  *httptest.Server
	mutex   sync.Mutex
	queries []url.Values
	keys    []string
}

func newFakeAPI(t *testing.T, handler func(connection *websocket.Conn)) *fakeAPI {
	t.Helper()
	api := &fakeAPI{}
	upgrader := websocket.Upgrader{}
	api.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("xi-api-key") != "key" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		api.mutex.Lock()
		api.queries = append(api.queries, request.URL.Query())
		api.keys = append(api.keys, request.URL.Path)
		api.mutex.Unlock()
		connection, err := upgrader.Upgrade(writer, request, nil)
		if err != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		handler(connection)
	}))
	t.Cleanup(api.server.Close)
	return api
}

func (a *fakeAPI) client(t *testing.T, key string) *Client {
	t.Helper()
	client, err := NewClient(&Options{APIKey: key, BaseURL: "ws" + strings.TrimPrefix(a.server.URL, "http")})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func (a *fakeAPI) query(index int) url.Values {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	return a.queries[index]
}

// fakeTranscriptionSocket accepts the session and answers each commit with a
// keepalive, a partial, a throttle notice and the committed transcript.
func fakeTranscriptionSocket(connection *websocket.Conn, received chan<- transcriptionMessage) {
	_ = connection.WriteJSON(transcriptionMessage{Type: messageSessionStarted})
	for {
		var message transcriptionMessage
		if err := connection.ReadJSON(&message); err != nil {
			return
		}
		received <- message
		if message.Commit {
			_ = connection.WriteJSON(transcriptionMessage{Type: messagePartial, Text: ""})
			_ = connection.WriteJSON(transcriptionMessage{Type: messagePartial, Text: "hello", TurnProbability: 0.4})
			_ = connection.WriteJSON(transcriptionMessage{Type: messageCommitThrottled})
			_ = connection.WriteJSON(transcriptionMessage{Type: messageCommitted, Text: "hello there"})
		}
	}
}

// fakeSpeechSocket answers each text with an odd chunk (its last byte waits
// for the next one) and one byte, and the end of the text with is_final.
func fakeSpeechSocket(connection *websocket.Conn, received chan<- speechInput) {
	for {
		var message speechInput
		if err := connection.ReadJSON(&message); err != nil {
			return
		}
		received <- message
		if len(message.Inputs) > 0 {
			_ = connection.WriteJSON(map[string]any{"audio": base64.StdEncoding.EncodeToString([]byte{1, 2, 3})})
			_ = connection.WriteJSON(map[string]any{"audio": base64.StdEncoding.EncodeToString([]byte{4})})
		}
		if message.CloseSocket {
			_ = connection.WriteJSON(map[string]any{"is_final": true})
			return
		}
	}
}

func TestNewClient_Validates(t *testing.T) {
	if _, err := NewClient(nil); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Errorf("nil options: %v", err)
	}
	if _, err := NewClient(&Options{APIKey: "key", BaseURL: "https://api.elevenlabs.io"}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Errorf("http base URL: %v", err)
	}
	client, err := NewClient(&Options{APIKey: "key"})
	if err != nil || client.baseURL != DefaultBaseURL {
		t.Errorf("defaults: %v %+v", err, client)
	}
}

func TestTranscribeLive_StreamsPartialsAndCommits(t *testing.T) {
	received := make(chan transcriptionMessage, 16)
	api := newFakeAPI(t, func(connection *websocket.Conn) { fakeTranscriptionSocket(connection, received) })
	stream, err := api.client(t, "key").TranscribeLive(t.Context(), llm.LiveTranscriptionRequest{
		Language: "de", Commit: llm.CommitTurnPrediction, SilenceThreshold: 700 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	query := api.query(0)
	if query.Get("model_id") != DefaultTranscriptionModel || query.Get("audio_format") != "pcm_16000" ||
		query.Get("commit_strategy") != "turn_prediction" || query.Get("vad_silence_threshold_secs") != "0.700" || query.Get("language_code") != "de" {
		t.Fatalf("query %v", query)
	}
	if err := stream.Commit(); err != nil { // nothing heard yet: dropped
		t.Fatal(err)
	}
	audio := make([]byte, 16000) // 0.5 s
	if err := stream.Write(audio); err != nil {
		t.Fatal(err)
	}
	if err := stream.Commit(); err != nil {
		t.Fatal(err)
	}
	first, commit := <-received, <-received
	if first.Type != messageAudioChunk || first.SampleRate != 16000 || len(first.Audio) != base64.StdEncoding.EncodedLen(len(audio)) || !commit.Commit {
		t.Fatalf("sent %+v then %+v", first, commit)
	}
	partial, committed := <-stream.Transcripts(), <-stream.Transcripts()
	if partial != (llm.LiveTranscript{Kind: llm.LiveTranscriptPartial, Text: "hello", TurnProbability: 0.4}) ||
		committed != (llm.LiveTranscript{Kind: llm.LiveTranscriptCommitted, Text: "hello there"}) {
		t.Fatalf("got %+v then %+v", partial, committed)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	for range stream.Transcripts() {
	}
	if stream.Err() != nil {
		t.Fatalf("closed stream reports %v", stream.Err())
	}
}

func TestTranscribeLive_ReportsTheAPIsError(t *testing.T) {
	api := newFakeAPI(t, func(connection *websocket.Conn) {
		_ = connection.WriteJSON(transcriptionMessage{Type: messageSessionStarted})
		_ = connection.WriteJSON(transcriptionMessage{Type: "quota_exceeded", Error: "no credits"})
		_, _, _ = connection.ReadMessage()
	})
	stream, err := api.client(t, "key").TranscribeLive(t.Context(), llm.LiveTranscriptionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for range stream.Transcripts() {
	}
	if stream.Err() == nil || !strings.Contains(stream.Err().Error(), "no credits") {
		t.Fatalf("err %v", stream.Err())
	}
	_ = stream.Close()
}

func TestTranscribeLive_Refusals(t *testing.T) {
	api := newFakeAPI(t, func(connection *websocket.Conn) {
		_ = connection.WriteJSON(transcriptionMessage{Type: "invalid_request", Error: "unknown model"})
	})
	if _, err := api.client(t, "wrong").TranscribeLive(t.Context(), llm.LiveTranscriptionRequest{}); !errors.Is(err, llm.ErrAuthentication) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := api.client(t, "key").TranscribeLive(t.Context(), llm.LiveTranscriptionRequest{Model: "nope"}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Errorf("refused session: %v", err)
	}
}

func TestSpeakLive_SpeaksTextAsItArrives(t *testing.T) {
	received := make(chan speechInput, 16)
	api := newFakeAPI(t, func(connection *websocket.Conn) { fakeSpeechSocket(connection, received) })
	speech, err := api.client(t, "key").SpeakLive(t.Context(), llm.LiveSpeechRequest{Voice: "sarah"})
	if err != nil {
		t.Fatal(err)
	}
	if err := speech.Say("Hello there."); err != nil {
		t.Fatal(err)
	}
	if err := speech.Say("  "); err != nil {
		t.Fatal(err)
	}
	if err := speech.Say("Bye. "); err != nil {
		t.Fatal(err)
	}
	if err := speech.Finish(); err != nil {
		t.Fatal(err)
	}
	var sound []byte
	for chunk := range speech.Audio() {
		if len(chunk)%2 != 0 {
			t.Fatalf("chunk of %d bytes splits a sample", len(chunk))
		}
		sound = append(sound, chunk...)
	}
	if speech.Err() != nil || len(sound) != 8 {
		t.Fatalf("err %v, %d bytes", speech.Err(), len(sound))
	}
	voices, first, second, closing := <-received, <-received, <-received, <-received
	if voices.Voices[0] != "sarah" || !first.Flush || first.Inputs[0].Text != "Hello there. " || second.Flush ||
		second.Inputs[0].Text != "Bye. " || !closing.CloseSocket {
		t.Fatalf("sent %+v %+v %+v %+v", voices, first, second, closing)
	}
	if query := api.query(0); query.Get("model_id") != DefaultSpeechModel || query.Get("output_format") != "pcm_24000" {
		t.Fatalf("query %v", query)
	}
	_ = speech.Close()
}

func TestSpeakLive_ReportsTheAPIsError(t *testing.T) {
	api := newFakeAPI(t, func(connection *websocket.Conn) {
		_, _, _ = connection.ReadMessage()
		raw, _ := json.Marshal(map[string]any{"error": "voice_not_found", "message": "no such voice"})
		_ = connection.WriteMessage(websocket.TextMessage, raw)
		_, _, _ = connection.ReadMessage()
	})
	speech, err := api.client(t, "key").SpeakLive(t.Context(), llm.LiveSpeechRequest{Voice: "nobody"})
	if err != nil {
		t.Fatal(err)
	}
	for range speech.Audio() {
	}
	if speech.Err() == nil || !strings.Contains(speech.Err().Error(), "no such voice") {
		t.Fatalf("err %v", speech.Err())
	}
	_ = speech.Close()
}

func TestSpeakLive_CloseStopsAtOnce(t *testing.T) {
	api := newFakeAPI(t, func(connection *websocket.Conn) {
		_, _, _ = connection.ReadMessage()
		chunk := base64.StdEncoding.EncodeToString(make([]byte, 64))
		for range channelBuffer * 2 { // more than the buffer holds: the reader must not hang
			if connection.WriteJSON(map[string]any{"audio": chunk}) != nil {
				return
			}
		}
		_, _, _ = connection.ReadMessage()
	})
	speech, err := api.client(t, "key").SpeakLive(t.Context(), llm.LiveSpeechRequest{Voice: "sarah"})
	if err != nil {
		t.Fatal(err)
	}
	<-speech.Audio()
	_ = speech.Close()
	_ = speech.Close()
	timeout := time.After(testWait)
	for {
		select {
		case _, ok := <-speech.Audio():
			if !ok {
				if speech.Err() != nil {
					t.Fatalf("closed speech reports %v", speech.Err())
				}
				return
			}
		case <-timeout:
			t.Fatal("audio did not close")
		}
	}
}

func TestSpeakLive_Validates(t *testing.T) {
	client, err := NewClient(&Options{APIKey: "key", BaseURL: "ws://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SpeakLive(t.Context(), llm.LiveSpeechRequest{Voice: "sarah", Model: "eleven_flash_v2_5"}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Errorf("v2 model: %v", err)
	}
	if _, err := client.SpeakLive(t.Context(), llm.LiveSpeechRequest{}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Errorf("no voice: %v", err)
	}
	if _, err := client.SpeakLive(t.Context(), llm.LiveSpeechRequest{Voice: "sarah"}); err == nil {
		t.Error("unreachable API: no error")
	}
}

func TestStatusError(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusForbidden: llm.ErrAuthentication, http.StatusTooManyRequests: llm.ErrRateLimited,
		http.StatusBadGateway: llm.ErrServerError, http.StatusBadRequest: llm.ErrInvalidRequest,
	} {
		if got := statusError(status); !errors.Is(got, want) {
			t.Errorf("%d: %v", status, got)
		}
	}
}
