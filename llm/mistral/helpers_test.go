package mistral

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/govengers/aikido/llm"
)

// SpeakLive starts a goroutine per speech (TST-009).
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

const (
	testKey  = "sk-test-key"
	testWait = 5 * time.Second
)

// recordedRequest is what the fake server received.
type recordedRequest struct {
	authorization string
	body          speechBody
	raw           map[string]any
}

// fakeServer is a speech endpoint in a test server: answer writes the answer
// to each request, requests has what came in.
type fakeServer struct {
	server   *httptest.Server
	requests chan recordedRequest
}

func newFakeServer(t *testing.T, answer func(writer http.ResponseWriter, request *http.Request, body speechBody)) *fakeServer {
	t.Helper()
	fake := &fakeServer{requests: make(chan recordedRequest, 16)}
	fake.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/audio/speech" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		encoded, _ := io.ReadAll(request.Body)
		recorded := recordedRequest{authorization: request.Header.Get("Authorization")}
		if json.Unmarshal(encoded, &recorded.body) != nil || json.Unmarshal(encoded, &recorded.raw) != nil {
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		fake.requests <- recorded
		answer(writer, request, recorded.body)
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeServer) client(t *testing.T, dialect Dialect, key string) *Client {
	t.Helper()
	client, err := NewClient(&Options{APIKey: key, BaseURL: f.server.URL + "/v1", Dialect: dialect})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// request is the next request the server received.
func (f *fakeServer) request(t *testing.T) recordedRequest {
	t.Helper()
	select {
	case request := <-f.requests:
		return request
	case <-time.After(testWait):
		t.Fatal("no request")
		return recordedRequest{}
	}
}

// writeEvents writes server-sent events: Mistral's with an event line
// before each data line, a local server's data lines only.
func writeEvents(writer http.ResponseWriter, withEventLines bool, events ...map[string]any) {
	writer.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		encoded, _ := json.Marshal(event)
		if withEventLines {
			_, _ = fmt.Fprintf(writer, "event: %s\n", event["type"])
		}
		_, _ = fmt.Fprintf(writer, "data: %s\n\n", encoded)
		writer.(http.Flusher).Flush()
	}
}

// writeChunks writes audio as it comes, chunk by chunk, as mlx-audio
// streams it.
func writeChunks(writer http.ResponseWriter, contentType string, chunks ...[]byte) {
	writer.Header().Set("Content-Type", contentType)
	for _, chunk := range chunks {
		_, _ = writer.Write(chunk)
		writer.(http.Flusher).Flush()
	}
}

// mistralDeltas are Mistral's events for the audio chunks, then the end.
func mistralDeltas(chunks ...[]byte) []map[string]any {
	var events []map[string]any
	for _, chunk := range chunks {
		events = append(events, map[string]any{"type": "speech.audio.delta", "audio_data": base64.StdEncoding.EncodeToString(chunk)})
	}
	return append(events, map[string]any{"type": eventAudioDone, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 40}})
}

// localDeltas are a local server's events for the audio chunks, then the end.
func localDeltas(chunks ...[]byte) []map[string]any {
	var events []map[string]any
	for _, chunk := range chunks {
		events = append(events, map[string]any{"type": "speech.audio.delta", "delta": base64.StdEncoding.EncodeToString(chunk)})
	}
	return append(events, map[string]any{"type": eventAudioDone})
}

// streamedWAVHeader is a WAV header up to its samples, with an unknown data size as
// a stream writes it.
func streamedWAVHeader(tag, channels uint16, rate uint32, bits uint16) []byte {
	var header bytes.Buffer
	write := func(value any) { _ = binary.Write(&header, binary.LittleEndian, value) }
	header.WriteString("RIFF")
	write(uint32(math.MaxUint32))
	header.WriteString("WAVEfmt ")
	write(uint32(16))
	write(tag)
	write(channels)
	write(rate)
	write(rate * uint32(channels) * uint32(bits/8))
	write(channels * bits / 8)
	write(bits)
	header.WriteString("data")
	write(uint32(math.MaxUint32))
	return header.Bytes()
}

func floatSamples(values ...float32) []byte {
	var samples bytes.Buffer
	for _, value := range values {
		_ = binary.Write(&samples, binary.LittleEndian, value)
	}
	return samples.Bytes()
}

func integerSamples(values ...int16) []byte {
	var samples bytes.Buffer
	for _, value := range values {
		_ = binary.Write(&samples, binary.LittleEndian, value)
	}
	return samples.Bytes()
}

// collect reads a speech's audio until it closes.
func collect(t *testing.T, speech llm.LiveSpeech) []byte {
	t.Helper()
	var sound []byte
	timeout := time.After(testWait)
	for {
		select {
		case chunk, open := <-speech.Audio():
			if !open {
				return sound
			}
			if len(chunk) == 0 || len(chunk)%2 != 0 {
				t.Errorf("chunk of %d bytes, want whole samples", len(chunk))
			}
			sound = append(sound, chunk...)
		case <-timeout:
			t.Fatal("the audio did not close")
			return nil
		}
	}
}
