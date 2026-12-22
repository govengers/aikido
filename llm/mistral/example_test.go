package mistral_test

import (
	"context"
	"fmt"

	"github.com/govengers/aikido/llm"
	"github.com/govengers/aikido/llm/mistral"
)

// A reply spoken by Voxtral on a local server while it is written: each Say
// is a sentence, the sound comes as 16-bit mono PCM at 24 kHz. On Mistral's
// API the options are just mistral.Options{APIKey: key}, with voice
// mistral.VoiceHeidi. voice.CallOptions takes the client as its Speaker.
func ExampleClient_SpeakLive() {
	client, err := mistral.NewClient(&mistral.Options{BaseURL: "http://127.0.0.1:8000/v1", Dialect: mistral.DialectOpenAI})
	if err != nil {
		fmt.Println(err)
		return
	}
	speech, err := client.SpeakLive(context.Background(), llm.LiveSpeechRequest{Voice: mistral.VoiceGermanFemale})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer speech.Close()
	for _, sentence := range []string{"Die Dusche kommt an die Fensterwand.", "Das Waschbecken daneben."} {
		if err := speech.Say(sentence); err != nil {
			fmt.Println(err)
			return
		}
	}
	_ = speech.Finish() // never fails
	for chunk := range speech.Audio() {
		_ = chunk // to the player
	}
	if err := speech.Err(); err != nil {
		fmt.Println(err)
	}
}
