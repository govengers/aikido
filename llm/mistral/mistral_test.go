package mistral

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/govengers/aikido/llm"
)

func TestNewClient(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name    string
		options *Options
		wantErr bool
	}{
		{name: "nil options", wantErr: true},
		{name: "Mistral without key", options: &Options{}, wantErr: true},
		{name: "unknown dialect", options: &Options{APIKey: testKey, Dialect: "grpc"}, wantErr: true},
		{name: "WebSocket URL", options: &Options{APIKey: testKey, BaseURL: "wss://api.mistral.ai/v1"}, wantErr: true},
		{name: "URL without scheme", options: &Options{Dialect: DialectOpenAI, BaseURL: "127.0.0.1:8000/v1"}, wantErr: true},
		{name: "Mistral", options: &Options{APIKey: testKey}},
		{name: "local server without key", options: &Options{Dialect: DialectOpenAI, BaseURL: "http://127.0.0.1:8000/v1/"}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			client, err := NewClient(testCase.options)
			if testCase.wantErr {
				if !errors.Is(err, llm.ErrInvalidRequest) || client != nil {
					t.Errorf("NewClient = %v, %v; want ErrInvalidRequest", client, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			if strings.HasSuffix(client.baseURL, "/") || client.dialect == "" || client.httpClient == nil {
				t.Errorf("client %+v: defaults not applied", client)
			}
		})
	}
}

func TestNewClientDefaults(t *testing.T) {
	t.Parallel()
	client, err := NewClient(&Options{APIKey: testKey})
	if err != nil {
		t.Fatal(err)
	}
	if client.baseURL != DefaultBaseURL || client.dialect != DialectMistral {
		t.Errorf("base URL %q, dialect %q", client.baseURL, client.dialect)
	}
}

func TestErrorMessage(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name string
		body string
		want string
	}{
		{name: "Mistral", body: `{"object":"error","message":"Voice not found","type":"invalid_request_error"}`, want: "Voice not found"},
		{name: "Mistral validation", body: `{"object":"error","message":{"detail":[{"loc":["body","input"]}]}}`, want: `{"detail":[{"loc":["body","input"]}]}`},
		{name: "OpenAI", body: `{"error":{"message":"Input text must not be empty.","type":"invalid_request_error"}}`, want: "Input text must not be empty."},
		{name: "plain text", body: " upstream timed out \n", want: "upstream timed out"},
		{name: "long body", body: strings.Repeat("x", 1000), want: strings.Repeat("x", maximumErrorMessageBytes)},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := errorMessage([]byte(testCase.body)); got != testCase.want {
				t.Errorf("errorMessage = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, llm.ErrAuthentication},
		{http.StatusTooManyRequests, llm.ErrRateLimited},
		{http.StatusNotFound, llm.ErrInvalidRequest},
		{http.StatusUnprocessableEntity, llm.ErrInvalidRequest},
		{http.StatusServiceUnavailable, llm.ErrServerError},
	}
	for _, testCase := range testCases {
		t.Run(http.StatusText(testCase.status), func(t *testing.T) {
			t.Parallel()
			server := newFakeServer(t, func(writer http.ResponseWriter, _ *http.Request, _ speechBody) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(testCase.status)
				_, _ = writer.Write([]byte(`{"object":"error","message":"refused by the fake"}`))
			})
			_, err := server.client(t, DialectMistral, testKey).Speak(t.Context(), llm.SpeechRequest{Input: "Hallo."})
			if !errors.Is(err, testCase.want) || !strings.Contains(err.Error(), "refused by the fake") {
				t.Errorf("Speak = %v, want %v with the message", err, testCase.want)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Error("the error names the API key")
			}
		})
	}
}

func TestUnreachableServer(t *testing.T) {
	t.Parallel()
	server := newFakeServer(t, func(http.ResponseWriter, *http.Request, speechBody) {})
	client := server.client(t, DialectOpenAI, "")
	server.server.Close()
	if _, err := client.Speak(t.Context(), llm.SpeechRequest{Input: "Hallo."}); !errors.Is(err, llm.ErrServerError) {
		t.Errorf("Speak = %v, want ErrServerError", err)
	}
}
