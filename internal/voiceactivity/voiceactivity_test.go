package voiceactivity

import (
	"encoding/binary"
	"testing"
)

func frame(level int16) []byte {
	audio := make([]byte, 320)
	for index := 0; index < len(audio); index += 4 {
		binary.LittleEndian.PutUint16(audio[index:], uint16(level))    //nolint:gosec // two's complement
		binary.LittleEndian.PutUint16(audio[index+2:], uint16(-level)) //nolint:gosec // two's complement
	}
	return audio
}

func TestDetector(t *testing.T) {
	detector := &Detector{}
	quiet, loud := frame(64), frame(8192) // -54 and -12 dBFS
	if detector.Speech(quiet) || !detector.Speech(loud) || detector.Speech(nil) {
		t.Fatal("quiet is speech or loud is not")
	}
}
