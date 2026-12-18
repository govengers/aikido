package elevenlabs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gorilla/websocket"

	"github.com/govengers/aikido/llm"
)

// speechInput is a message to the text-to-dialogue socket: the voice with the
// first one, then text to say, a flush or the end of the text.
type speechInput struct {
	Voices      []string       `json:"voices,omitempty"`
	Inputs      []dialogueLine `json:"inputs,omitempty"`
	Flush       bool           `json:"flush,omitempty"`
	CloseSocket bool           `json:"close_socket,omitempty"`
}

// dialogueLine is text the voice says, appended to the text before it.
type dialogueLine struct {
	Text  string `json:"text"`
	Voice string `json:"voice_id"`
}

// speechOutput is a message of the text-to-dialogue socket: audio, the end,
// or a refusal.
type speechOutput struct {
	Audio   string          `json:"audio"`
	Final   bool            `json:"is_final"`
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
}

// speech is one reply on its own socket.
type speech struct {
	connection *websocket.Conn
	voice      string
	writes     sync.Mutex
	saying     bool // a text was sent: only the first one is flushed; guarded by writes
	audio      chan []byte
	closed     atomic.Bool
	done       chan struct{} // closed by Close: the reader stops delivering
	closeOnce  sync.Once
	failure    error // read after audio closed
}

// SpeakLive opens a speech and returns once the socket is open. The model
// must be an eleven_v3 or eleven_v4 one: the text-to-dialogue socket takes no
// other.
func (c *Client) SpeakLive(ctx context.Context, request llm.LiveSpeechRequest) (llm.LiveSpeech, error) {
	model := request.Model
	if model == "" {
		model = DefaultSpeechModel
	}
	if !strings.HasPrefix(model, "eleven_v3") && !strings.HasPrefix(model, "eleven_v4") {
		return nil, fmt.Errorf("aikido/elevenlabs: speech model %q: the text-to-dialogue socket takes only eleven_v3 and eleven_v4 models: %w", model, llm.ErrInvalidRequest)
	}
	if request.Voice == "" {
		return nil, fmt.Errorf("aikido/elevenlabs: speech needs a Voice: %w", llm.ErrInvalidRequest)
	}
	parameters := url.Values{
		"model_id":      {model},
		"output_format": {"pcm_" + strconv.Itoa(sampleRateOr(request.SampleRate, DefaultOutputSampleRate))},
	}
	connection, err := c.dial(ctx, "/v1/text-to-dialogue/stream-input", parameters)
	if err != nil {
		return nil, err
	}
	reply := &speech{connection: connection, voice: request.Voice, audio: make(chan []byte, channelBuffer), done: make(chan struct{})}
	if err := reply.send(speechInput{Voices: []string{request.Voice}}); err != nil {
		return nil, err
	}
	go reply.read()
	return reply, nil
}

// read is the socket's one reader; it ends when the socket does.
func (s *speech) read() {
	defer close(s.audio)
	var odd []byte // a sample's first byte when a chunk ended inside the sample
	for {
		var message speechOutput
		if err := s.connection.ReadJSON(&message); err != nil {
			// the API may close in place of a last message
			if !s.closed.Load() && !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				s.failure = fmt.Errorf("aikido/elevenlabs: speech ended: %w", err)
			}
			return
		}
		if len(message.Error) > 0 && string(message.Error) != "null" {
			s.failure = fmt.Errorf("aikido/elevenlabs: speech: %s: %s", message.Error, message.Message)
			_ = s.connection.Close()
			return
		}
		if message.Audio != "" {
			var delivered bool
			if odd, delivered = s.deliverAudio(message.Audio, odd); !delivered {
				return
			}
		}
		if message.Final {
			_ = s.connection.Close()
			return
		}
	}
}

// deliverAudio decodes a chunk and hands out its whole samples; odd is the
// byte left over from the chunk before, the byte left over now is returned.
// It reports false when the speech ended.
func (s *speech) deliverAudio(encoded string, odd []byte) ([]byte, bool) {
	sound, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		s.failure = fmt.Errorf("aikido/elevenlabs: speech: audio: %w: %w", err, llm.ErrInvalidResponse)
		_ = s.connection.Close()
		return nil, false
	}
	sound = append(odd, sound...)
	whole := len(sound) &^ 1
	rest := append([]byte(nil), sound[whole:]...)
	if whole == 0 {
		return rest, true
	}
	return rest, s.deliver(sound[:whole])
}

// deliver hands a chunk to the consumer; false once the speech was closed.
func (s *speech) deliver(sound []byte) bool {
	select {
	case s.audio <- sound:
		return true
	case <-s.done:
		return false
	}
}

func (s *speech) Say(text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if !strings.HasSuffix(text, " ") {
		text += " " // the texts are appended: without the space two sentences would run together
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	first := !s.saying
	s.saying = true
	return s.sendLocked(speechInput{Inputs: []dialogueLine{{Text: text, Voice: s.voice}}, Flush: first})
}

func (s *speech) Finish() error {
	return s.send(speechInput{CloseSocket: true})
}

func (s *speech) Audio() <-chan []byte { return s.audio }

func (s *speech) Err() error { return s.failure }

func (s *speech) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.done)
		_ = s.connection.Close()
	})
	return nil
}

func (s *speech) send(message speechInput) error {
	s.writes.Lock()
	defer s.writes.Unlock()
	return s.sendLocked(message)
}

func (s *speech) sendLocked(message speechInput) error {
	if err := writeJSON(s.connection, message); err != nil {
		return fmt.Errorf("aikido/elevenlabs: speech: send: %w", err)
	}
	return nil
}
