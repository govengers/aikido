// Package segmented transcribes live with a transcription model that only
// takes whole clips, such as a local Cohere Transcribe or Whisper server with
// OpenAI's POST /audio/transcriptions. Client implements llm.LiveTranscriber:
// the energy of the audio marks where speech starts and pauses, the speech so
// far is transcribed again and again for the partial transcripts, and once
// more on a pause for the committed one.
//
// There is no turn prediction: use llm.CommitVoiceActivity or
// llm.CommitManual. Because the pauses are found by loudness alone, the audio
// should come from a microphone with noise suppression (ADR-052).
package segmented

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/govengers/aikido/internal/httpstatus"
	"github.com/govengers/aikido/llm"
)

// DefaultPartialInterval is the audio between two partial transcripts.
const DefaultPartialInterval = 500 * time.Millisecond

const (
	defaultRequestTimeout = 30 * time.Second
	maximumResponseBytes  = 1 << 20
	maximumMessageBytes   = 256
)

// Options configure a Client. BaseURL is required.
type Options struct {
	// BaseURL is the API root up to and including /v1, e.g.
	// "http://127.0.0.1:8000/v1".
	BaseURL string
	// APIKey is sent as a bearer token; a local server usually takes none.
	APIKey string
	// Model is used when a request names none.
	Model string
	// PartialInterval is the audio between two partial transcripts; zero is
	// DefaultPartialInterval. A partial is left out while the server is busy.
	PartialInterval time.Duration
	// HTTPClient overrides the default client, which gives a request 30 s.
	HTTPClient *http.Client
}

// Client opens live transcriptions. It is safe for concurrent use. Failures
// match the llm sentinels; nothing is retried, and a failed request ends its
// transcription.
type Client struct {
	options    Options
	httpClient *http.Client
}

var _ llm.LiveTranscriber = (*Client)(nil)

// NewClient returns a Client. It fails with llm.ErrInvalidRequest for a
// BaseURL that is not http:// or https://.
func NewClient(options *Options) (*Client, error) {
	if options == nil {
		return nil, fmt.Errorf("aikido/segmented: nil Options: %w", llm.ErrInvalidRequest)
	}
	client := &Client{options: *options, httpClient: options.HTTPClient}
	client.options.BaseURL = strings.TrimRight(options.BaseURL, "/")
	client.options.PartialInterval = cmp.Or(options.PartialInterval, DefaultPartialInterval)
	parsed, err := url.Parse(client.options.BaseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("aikido/segmented: base URL %q is not http:// or https://: %w", options.BaseURL, llm.ErrInvalidRequest)
	}
	if client.httpClient == nil {
		client.httpClient = &http.Client{Timeout: defaultRequestTimeout}
	}
	return client, nil
}

// transcribe sends one clip of 16-bit mono PCM as a WAV file.
func (c *Client) transcribe(ctx context.Context, model, language string, sampleRate int, audio []byte) (string, error) {
	body, contentType, err := form(model, language, sampleRate, audio)
	if err != nil {
		return "", fmt.Errorf("aikido/segmented: transcription: encode: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.options.BaseURL+"/audio/transcriptions", body)
	if err != nil {
		return "", fmt.Errorf("aikido/segmented: transcription: %s: %w", err.Error(), llm.ErrInvalidRequest)
	}
	request.Header.Set("Content-Type", contentType)
	if c.options.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.options.APIKey)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		// LIB-010: the transport's error is text, the sentinel is the contract
		return "", fmt.Errorf("aikido/segmented: transcription: %s: %w", err.Error(), llm.ErrServerError)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maximumResponseBytes))
	if err != nil {
		return "", fmt.Errorf("aikido/segmented: transcription: read: %s: %w", err.Error(), llm.ErrServerError)
	}
	if response.StatusCode != http.StatusOK {
		message := strings.ToValidUTF8(string(answer[:min(len(answer), maximumMessageBytes)]), "")
		return "", fmt.Errorf("aikido/segmented: transcription: status %d: %s: %w", response.StatusCode, message, httpstatus.Sentinel(response.StatusCode))
	}
	var transcription struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(answer, &transcription); err != nil || transcription.Text == nil {
		return "", fmt.Errorf("aikido/segmented: transcription: answer without text: %w", llm.ErrInvalidResponse)
	}
	return strings.TrimSpace(*transcription.Text), nil
}

// form is the multipart body of one transcription request.
func form(model, language string, sampleRate int, audio []byte) (*bytes.Buffer, string, error) {
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	for _, field := range [][2]string{{"model", model}, {"language", language}, {"response_format", "json"}} {
		if field[1] == "" {
			continue
		}
		if err := writer.WriteField(field[0], field[1]); err != nil {
			return nil, "", err
		}
	}
	file, err := writer.CreateFormFile("file", "speech.wav")
	if err != nil {
		return nil, "", err
	}
	if _, err := file.Write(append(wavHeader(sampleRate, len(audio)), audio...)); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return body, writer.FormDataContentType(), nil
}

// wavHeader is the header of a 16-bit mono PCM WAV file of size bytes.
func wavHeader(sampleRate, size int) []byte {
	header := []byte("RIFF")
	little := binary.LittleEndian
	header = little.AppendUint32(header, uint32(36+size)) //nolint:gosec // a segment is bounded
	header = append(header, "WAVEfmt "...)
	header = little.AppendUint32(header, 16)
	header = little.AppendUint16(header, 1)                    // PCM
	header = little.AppendUint16(header, 1)                    // mono
	header = little.AppendUint32(header, uint32(sampleRate))   //nolint:gosec // a sample rate
	header = little.AppendUint32(header, uint32(2*sampleRate)) //nolint:gosec // bytes per second
	header = little.AppendUint16(header, 2)                    // block align
	header = little.AppendUint16(header, 16)                   // bits per sample
	header = append(header, "data"...)
	return little.AppendUint32(header, uint32(size)) //nolint:gosec // a segment is bounded
}
