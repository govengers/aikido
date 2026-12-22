package segmented

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/govengers/aikido/llm"
)

// frames are 100 ms frames at 16 kHz alternating between +level and -level.
func write(t *testing.T, transcription llm.LiveTranscription, level int16, frames int) {
	t.Helper()
	frame := make([]byte, 3200)
	for index := 0; index < len(frame); index += 4 {
		binary.LittleEndian.PutUint16(frame[index:], uint16(level))    //nolint:gosec // two's complement
		binary.LittleEndian.PutUint16(frame[index+2:], uint16(-level)) //nolint:gosec // two's complement
	}
	for range frames {
		if err := transcription.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
}

func open(t *testing.T, handler http.HandlerFunc, request llm.LiveTranscriptionRequest) llm.LiveTranscription {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := NewClient(&Options{BaseURL: server.URL + "/v1/", APIKey: "key", Model: "model", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	transcription, err := client.TranscribeLive(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transcription.Close() })
	return transcription
}

func next(t *testing.T, transcription llm.LiveTranscription) llm.LiveTranscript {
	t.Helper()
	select {
	case transcript := <-transcription.Transcripts():
		return transcript
	case <-time.After(5 * time.Second):
		t.Fatal("no transcript")
		return llm.LiveTranscript{}
	}
}

func TestPartialThenCommittedOnAPause(t *testing.T) {
	sizes := make(chan int64, 8)
	transcription := open(t, func(writer http.ResponseWriter, request *http.Request) {
		file, header, err := request.FormFile("file")
		if err != nil || request.URL.Path != "/v1/audio/transcriptions" || request.FormValue("model") != "model" ||
			request.FormValue("language") != "de" || request.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("request %s: %v", request.URL.Path, err)
			return
		}
		defer file.Close()
		sizes <- header.Size
		_, _ = io.WriteString(writer, `{"text":" Hallo "}`)
	}, llm.LiveTranscriptionRequest{Language: "de"})

	write(t, transcription, 0, 10)   // silence: only the pre-roll is kept
	write(t, transcription, 8192, 5) // 500 ms of speech: a partial
	if got := next(t, transcription); got.Kind != llm.LiveTranscriptPartial || got.Text != "Hallo" {
		t.Fatalf("partial %+v", got)
	}
	write(t, transcription, 0, 5) // the pause
	if got := next(t, transcription); got.Kind != llm.LiveTranscriptCommitted {
		t.Fatalf("committed %+v", got)
	}
	if partial, committed := <-sizes, <-sizes; partial != 44+5*3200 || committed != 44+13*3200 {
		t.Fatalf("clips of %d and %d bytes", partial, committed)
	}
}

func TestManualCommitDropsNoise(t *testing.T) {
	transcription := open(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, `{"text":"ja"}`)
	}, llm.LiveTranscriptionRequest{Commit: llm.CommitManual})

	write(t, transcription, 8192, 1) // a click
	if err := transcription.Commit(); err != nil {
		t.Fatal(err)
	}
	write(t, transcription, 0, 1)
	write(t, transcription, 8192, 2)
	write(t, transcription, 0, 20) // no pause commits here
	select {
	case got := <-transcription.Transcripts():
		t.Fatalf("uncommitted %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
	if err := transcription.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := next(t, transcription); got.Kind != llm.LiveTranscriptCommitted || got.Text != "ja" {
		t.Fatalf("committed %+v", got)
	}
}

func TestARefusedRequestEndsTheTranscription(t *testing.T) {
	transcription := open(t, func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "boom", http.StatusInternalServerError)
	}, llm.LiveTranscriptionRequest{})

	write(t, transcription, 0, 1) // the background the speech stands out from
	write(t, transcription, 8192, 3)
	write(t, transcription, 0, 5)
	select {
	case transcript, open := <-transcription.Transcripts():
		if open {
			t.Fatalf("a transcript of a refused request: %+v", transcript)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the transcription runs on")
	}
	if !errors.Is(transcription.Err(), llm.ErrServerError) {
		t.Fatalf("err %v", transcription.Err())
	}
	if err := transcription.Write(make([]byte, 2)); err == nil {
		t.Fatal("Write after the end")
	}
}

func TestInvalid(t *testing.T) {
	if _, err := NewClient(&Options{BaseURL: "localhost"}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Fatalf("base URL: %v", err)
	}
	client, err := NewClient(&Options{BaseURL: "http://localhost/v1"})
	if err != nil {
		t.Fatal(err)
	}
	request := llm.LiveTranscriptionRequest{Commit: llm.CommitTurnPrediction}
	if _, err := client.TranscribeLive(context.Background(), request); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Fatalf("turn prediction: %v", err)
	}
}
