package mistral

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/govengers/aikido/llm"
)

// The audio formats Voxtral answers in.
const (
	formatMP3  = "mp3"
	formatWAV  = "wav"
	formatPCM  = "pcm"
	formatFLAC = "flac"
	formatOpus = "opus"
)

// contentTypes is the media type of each format Speak returns.
var contentTypes = map[string]string{
	formatMP3:  "audio/mpeg",
	formatWAV:  "audio/wav",
	formatPCM:  "audio/pcm",
	formatFLAC: "audio/flac",
	formatOpus: "audio/ogg",
}

// maximumClipBytes caps a whole clip read into memory, far above minutes of
// WAV.
const maximumClipBytes = 64 << 20

// Speak synthesizes request.Input in one request and returns the whole clip.
// Model and Voice are the dialect's: empty is its default model and the
// server's default voice. Format is mp3 (empty), wav, pcm, flac or opus; pcm
// is 16-bit little-endian mono at SampleRate as everywhere in llm, from
// Mistral asked for as WAV and converted, since its own pcm is 32-bit float.
//
// An empty Input, another Format or a Speed other than 1 (Voxtral has no
// speed control) fail with llm.ErrInvalidRequest before any request. The
// response has no GenerationID; a price per character is the caller's, as
// voice.Options.SpeechUSDPerCharacter.
func (c *Client) Speak(ctx context.Context, request llm.SpeechRequest) (llm.SpeechResponse, error) {
	format := cmp.Or(request.Format, formatMP3)
	if err := validateSpeech(request, format); err != nil {
		return llm.SpeechResponse{}, err
	}
	requested := format
	if format == formatPCM {
		requested = c.pcmFormat()
	}
	response, err := c.postSpeech(ctx, c.newSpeechBody(request.Model, request.Voice, request.Input, requested))
	if err != nil {
		return llm.SpeechResponse{}, err
	}
	audio, err := readClip(response)
	if err != nil {
		return llm.SpeechResponse{}, err
	}
	if format == formatPCM {
		if audio, err = wholePCM(audio); err != nil {
			return llm.SpeechResponse{}, err
		}
	}
	return llm.SpeechResponse{Audio: audio, ContentType: contentTypes[format]}, nil
}

func validateSpeech(request llm.SpeechRequest, format string) error {
	switch {
	case strings.TrimSpace(request.Input) == "":
		return fmt.Errorf("aikido/mistral: speech: input is required: %w", llm.ErrInvalidRequest)
	case contentTypes[format] == "":
		return fmt.Errorf("aikido/mistral: speech: format %q is not mp3, wav, pcm, flac or opus: %w", format, llm.ErrInvalidRequest)
	case request.Speed != nil && *request.Speed != 1:
		return fmt.Errorf("aikido/mistral: speech: Voxtral has no speed control: %w", llm.ErrInvalidRequest)
	}
	return nil
}

// readClip reads a whole clip and closes the body: Mistral answers JSON with
// base64 audio_data, an OpenAI-compatible server the audio itself.
func readClip(response *http.Response) ([]byte, error) {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maximumClipBytes+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("aikido/mistral: speech: read: %s: %w", err.Error(), llm.ErrServerError)
	case len(body) > maximumClipBytes:
		return nil, fmt.Errorf("aikido/mistral: speech: clip above %d bytes: %w", maximumClipBytes, llm.ErrInvalidResponse)
	}
	if mediaType(response) == "application/json" {
		body, err = jsonAudio(body)
		if err != nil {
			return nil, err
		}
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("aikido/mistral: speech: no audio: %w", llm.ErrInvalidResponse)
	}
	return body, nil
}

// jsonAudio decodes the audio of Mistral's {"audio_data": "<base64>"}.
func jsonAudio(body []byte) ([]byte, error) {
	var clip struct {
		AudioData string `json:"audio_data"`
	}
	if err := json.Unmarshal(body, &clip); err != nil {
		return nil, fmt.Errorf("aikido/mistral: speech: %s: %w", err.Error(), llm.ErrInvalidResponse)
	}
	audio, err := base64.StdEncoding.DecodeString(clip.AudioData)
	if err != nil {
		return nil, fmt.Errorf("aikido/mistral: speech: audio_data: %s: %w", err.Error(), llm.ErrInvalidResponse)
	}
	return audio, nil
}

// pcmFormat is the format to ask for when the answer is to become 16-bit
// PCM: Mistral's own pcm is 32-bit float, so its WAV, whose header says so;
// pcm for OpenAI-compatible servers, where it is 16-bit by definition.
func (c *Client) pcmFormat() string {
	if c.dialect == DialectOpenAI {
		return formatPCM
	}
	return formatWAV
}

// mediaType is the answer's Content-Type without parameters.
func mediaType(response *http.Response) string {
	parsed, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	return parsed
}

// wholePCM converts a whole WAV clip to 16-bit PCM.
func wholePCM(clip []byte) ([]byte, error) {
	var decoder pcmDecoder
	sound, err := decoder.decode(clip)
	if err != nil {
		return nil, err
	}
	return sound, decoder.finish()
}
