// Package mistral speaks with Voxtral, Mistral's text-to-speech model: on
// Mistral's API (voxtral-mini-tts-3-1) or on a local server with an
// OpenAI-compatible speech endpoint that runs the open-weights
// Voxtral-4B-TTS-2603. Client implements llm.SpeechGenerator, a whole clip
// per request, and llm.LiveSpeaker, 16-bit mono PCM at 24 kHz streamed while
// it is synthesized.
//
// Both run on POST /audio/speech. A live speech sends one streamed request
// per text it is given, or per run of texts that queued up while the one
// before was spoken, so give it whole sentences, as voice.Call does. The
// stream comes as server-sent events (Mistral, voxtral-tts-server) or as
// the audio itself, chunked (mlx-audio).
// Mistral's realtime socket, which takes text in pieces, is not used: a local
// server does not offer it (ADR-051). For Voxtral without streaming,
// llm/openrouter's Speak serves mistralai/voxtral-mini-tts-3-1 too.
package mistral

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/govengers/aikido/internal/httpstatus"
	"github.com/govengers/aikido/llm"
)

// DefaultBaseURL is the root of Mistral's API.
const DefaultBaseURL = "https://api.mistral.ai/v1"

// Models. A local server that serves one model may take any name.
const (
	// ModelVoxtralMiniTTS31 is Voxtral TTS 3.1 on Mistral's API, the default
	// of DialectMistral.
	ModelVoxtralMiniTTS31 = "voxtral-mini-tts-3-1"
	// ModelVoxtral4BTTS2603 is the open-weights Voxtral TTS under the name
	// vLLM-Omni serves it, the default of DialectOpenAI. mlx-audio wants the
	// name of an MLX conversion, such as
	// "mlx-community/Voxtral-4B-TTS-2603-mlx-bf16".
	ModelVoxtral4BTTS2603 = "mistralai/Voxtral-4B-TTS-2603"
)

// SampleRate is the only rate Voxtral speaks at, in Hz.
const SampleRate = 24000

// The German preset voices of Voxtral TTS 3 on Mistral's API (December
// 2026). Any other preset or saved voice id works too; the spoken language
// follows the text, not the voice.
const (
	VoiceHeidi = "voice_481"  // German, female
	VoiceJonas = "voice_3158" // German, male
)

// The German preset voices of the open-weights Voxtral-4B-TTS-2603 as local
// servers name them; the others follow the pattern (fr_female, es_male) or
// describe a style (neutral_female, casual_male, cheerful_female).
const (
	VoiceGermanFemale = "de_female"
	VoiceGermanMale   = "de_male"
)

// Dialect is the wire format of the server a Client talks to.
type Dialect string

const (
	// DialectMistral is Mistral's API: the voice goes in voice_id, a whole
	// clip comes back as JSON with base64 audio_data.
	DialectMistral Dialect = "mistral"
	// DialectOpenAI is a server with OpenAI's speech API, such as a local
	// mlx-audio, voxtral-tts-server or vLLM-Omni running Voxtral-4B-TTS-2603:
	// the voice goes in voice, a whole clip comes back as the raw audio, pcm
	// is 16-bit.
	DialectOpenAI Dialect = "openai"
)

const (
	// defaultResponseHeaderTimeout bounds the wait for an answer's headers
	// (RES-001): a whole clip on a slow local server takes a while, a stream
	// answers at once. There is no overall timeout: a stream lasts as long as
	// its speech, the caller's context bounds it.
	defaultResponseHeaderTimeout = 2 * time.Minute
	maximumErrorBodyBytes        = 64 << 10
	maximumErrorMessageBytes     = 256
)

// Options configure a Client.
type Options struct {
	// APIKey is sent as a bearer token. DialectMistral requires it; a local
	// server usually takes none.
	APIKey string
	// BaseURL is the API root up to and including /v1, e.g.
	// "http://127.0.0.1:8000/v1" for a local server; empty is DefaultBaseURL.
	BaseURL string
	// Dialect is the server's wire format; empty is DialectMistral.
	Dialect Dialect
	// HTTPClient overrides the default client, which waits at most two
	// minutes for an answer's headers and sets no overall timeout.
	HTTPClient *http.Client
}

// Client speaks text with Voxtral. It is safe for concurrent use. Failures
// match the llm sentinels: a refused request the one for its HTTP status
// (llm.ErrAuthentication, llm.ErrRateLimited, llm.ErrServerError,
// llm.ErrInvalidRequest), an unreachable server llm.ErrServerError, an answer
// that does not decode llm.ErrInvalidResponse. Nothing is retried.
type Client struct {
	apiKey     string
	baseURL    string
	dialect    Dialect
	httpClient *http.Client
}

var (
	_ llm.SpeechGenerator = (*Client)(nil)
	_ llm.LiveSpeaker     = (*Client)(nil)
)

// NewClient returns a Client. It fails with llm.ErrInvalidRequest for an
// unknown Dialect, DialectMistral without an APIKey, or a BaseURL that is not
// http:// or https://.
func NewClient(options *Options) (*Client, error) {
	if options == nil {
		return nil, fmt.Errorf("aikido/mistral: nil Options: %w", llm.ErrInvalidRequest)
	}
	client := &Client{apiKey: options.APIKey, baseURL: strings.TrimRight(options.BaseURL, "/"), dialect: options.Dialect, httpClient: options.HTTPClient}
	if client.dialect == "" {
		client.dialect = DialectMistral
	}
	if client.baseURL == "" {
		client.baseURL = DefaultBaseURL
	}
	if client.httpClient == nil {
		client.httpClient = defaultHTTPClient()
	}
	if err := client.validate(); err != nil {
		return nil, err
	}
	return client, nil
}

func (c *Client) validate() error {
	switch c.dialect {
	case DialectMistral:
		if c.apiKey == "" {
			return fmt.Errorf("aikido/mistral: Mistral's API needs Options.APIKey: %w", llm.ErrInvalidRequest)
		}
	case DialectOpenAI:
	default:
		return fmt.Errorf("aikido/mistral: unknown dialect %q: %w", c.dialect, llm.ErrInvalidRequest)
	}
	parsed, err := url.Parse(c.baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("aikido/mistral: base URL %q is not http:// or https://: %w", c.baseURL, llm.ErrInvalidRequest)
	}
	return nil
}

// defaultHTTPClient clones http.DefaultTransport (dial and TLS timeouts) and
// adds the response-header timeout. An application that replaced
// http.DefaultTransport with its own RoundTripper keeps it, unchanged.
func defaultHTTPClient() *http.Client {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Client{Transport: http.DefaultTransport}
	}
	withHeaderTimeout := transport.Clone()
	withHeaderTimeout.ResponseHeaderTimeout = defaultResponseHeaderTimeout
	return &http.Client{Transport: withHeaderTimeout}
}

// speechBody is a request to the speech endpoint. The voice goes in VoiceID
// or Voice, by dialect.
type speechBody struct {
	Model          string `json:"model"`
	Input          string `json:"input"`
	VoiceID        string `json:"voice_id,omitempty"`
	Voice          string `json:"voice,omitempty"`
	ResponseFormat string `json:"response_format"`
	Stream         bool   `json:"stream,omitempty"`
}

// newSpeechBody fills in the dialect's default model and its voice field.
func (c *Client) newSpeechBody(model, voice, input, format string) speechBody {
	body := speechBody{Model: model, Input: input, ResponseFormat: format}
	switch c.dialect {
	case DialectOpenAI:
		body.Voice = voice
		if body.Model == "" {
			body.Model = ModelVoxtral4BTTS2603
		}
	default:
		body.VoiceID = voice
		if body.Model == "" {
			body.Model = ModelVoxtralMiniTTS31
		}
	}
	return body
}

// postSpeech sends body to the speech endpoint and returns a 200 answer with
// its body unread; any other status is an error matching its llm sentinel.
func (c *Client) postSpeech(ctx context.Context, body speechBody) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("aikido/mistral: speech: encode: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/audio/speech", bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("aikido/mistral: speech: %s: %w", err.Error(), llm.ErrInvalidRequest)
	}
	request.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("aikido/mistral: speech: %w", ctx.Err())
		}
		// LIB-010: the transport's error is text, the sentinel is the contract
		return nil, fmt.Errorf("aikido/mistral: speech: %s: %w", err.Error(), llm.ErrServerError)
	}
	if response.StatusCode != http.StatusOK {
		return nil, refusal(response)
	}
	return response, nil
}

// refusal turns an answer with an unexpected status into an error and closes
// its body. The status alone picks the sentinel; the body only adds detail,
// so its read and close errors carry nothing worth returning.
func refusal(response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, maximumErrorBodyBytes))
	_ = response.Body.Close()
	return fmt.Errorf("aikido/mistral: speech: status %d: %s: %w", response.StatusCode, errorMessage(body), httpstatus.Sentinel(response.StatusCode))
}

// errorMessage is the message of an error body: Mistral's {"message": ...},
// whose message may be an object, or OpenAI's {"error": {"message": ...}};
// anything else is the body itself.
func errorMessage(body []byte) string {
	var envelope struct {
		Message json.RawMessage `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	message := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &envelope) == nil {
		switch {
		case envelope.Error.Message != "":
			message = envelope.Error.Message
		case len(envelope.Message) > 0:
			message = jsonText(envelope.Message)
		}
	}
	if len(message) > maximumErrorMessageBytes {
		message = strings.ToValidUTF8(message[:maximumErrorMessageBytes], "")
	}
	return message
}

// jsonText is a JSON string's text, or the JSON itself for any other value.
func jsonText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}
