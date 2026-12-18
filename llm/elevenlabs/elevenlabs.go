// Package elevenlabs implements llm.LiveTranscriber and llm.LiveSpeaker
// against ElevenLabs' streaming speech API: the realtime speech-to-text
// socket (Scribe) and the text-to-dialogue stream-input socket, the only
// streaming input the eleven_v3 and eleven_v4 models take. Each transcription
// and each speech runs on a WebSocket of its own.
package elevenlabs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/govengers/aikido/llm"
)

// Defaults Client applies to unset request fields.
const (
	DefaultBaseURL            = "wss://api.elevenlabs.io"
	DefaultTranscriptionModel = "scribe_v3_live"
	DefaultSpeechModel        = "eleven_v4_turbo"
	DefaultInputSampleRate    = 16000
	DefaultOutputSampleRate   = 24000
)

const (
	handshakeTimeout = 10 * time.Second
	writeTimeout     = 5 * time.Second
	// maximumMessageBytes bounds one message of the API: a synthesized chunk
	// is some ten KB of base64, far below it.
	maximumMessageBytes = 4 << 20
	// channelBuffer holds results while the consumer is busy; a consumer that
	// stops reading stalls the socket's reader, not the API.
	channelBuffer = 256
)

// Options configure a Client. APIKey is required.
type Options struct {
	APIKey string
	// BaseURL is the API's WebSocket origin; empty is DefaultBaseURL.
	BaseURL string
}

// Client opens live transcriptions and live speeches. It is safe for
// concurrent use.
type Client struct {
	apiKey  string
	baseURL string
	dialer  *websocket.Dialer
}

var (
	_ llm.LiveTranscriber = (*Client)(nil)
	_ llm.LiveSpeaker     = (*Client)(nil)
)

// NewClient returns a Client. It fails without an API key or with a base URL
// that is not ws:// or wss://.
func NewClient(options *Options) (*Client, error) {
	if options == nil || options.APIKey == "" {
		return nil, fmt.Errorf("aikido/elevenlabs: Options needs APIKey: %w", llm.ErrInvalidRequest)
	}
	baseURL := strings.TrimRight(options.BaseURL, "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if !strings.HasPrefix(baseURL, "ws://") && !strings.HasPrefix(baseURL, "wss://") {
		return nil, fmt.Errorf("aikido/elevenlabs: base URL %q is not ws:// or wss://: %w", baseURL, llm.ErrInvalidRequest)
	}
	return &Client{apiKey: options.APIKey, baseURL: baseURL, dialer: &websocket.Dialer{HandshakeTimeout: handshakeTimeout}}, nil
}

// dial opens a WebSocket of the API at path with the key in its header.
func (c *Client) dial(ctx context.Context, path string, parameters url.Values) (*websocket.Conn, error) {
	header := http.Header{"xi-api-key": []string{c.apiKey}}
	connection, response, err := c.dialer.DialContext(ctx, c.baseURL+path+"?"+parameters.Encode(), header)
	if response != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		if response != nil {
			return nil, fmt.Errorf("aikido/elevenlabs: open %s: status %d: %w", path, response.StatusCode, statusError(response.StatusCode))
		}
		return nil, fmt.Errorf("aikido/elevenlabs: open %s: %w", path, err)
	}
	connection.SetReadLimit(maximumMessageBytes)
	return connection, nil
}

// statusError maps a refused handshake onto the llm sentinels.
func statusError(status int) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return llm.ErrAuthentication
	case status == http.StatusTooManyRequests:
		return llm.ErrRateLimited
	case status >= http.StatusInternalServerError:
		return llm.ErrServerError
	default:
		return llm.ErrInvalidRequest
	}
}

// writeJSON sends one message within writeTimeout; a failed write closes the
// socket, which ends its reader.
func writeJSON(connection *websocket.Conn, message any) error {
	if err := connection.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	if err := connection.WriteJSON(message); err != nil {
		return errors.Join(err, connection.Close())
	}
	return nil
}
