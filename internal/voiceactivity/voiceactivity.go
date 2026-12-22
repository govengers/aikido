// Package voiceactivity tells speech from background by the energy of PCM
// audio.
package voiceactivity

import (
	"encoding/binary"
	"math"
	"sync"
)

// minimumSpeechLevel is the RMS, as a share of full scale, under which a
// frame is never speech: about -34 dBFS, above a quiet room after a
// browser's noise suppression.
const minimumSpeechLevel = 0.02

// Detector tells speech from background in a speaker's audio. Its zero value
// is ready, and it is safe for concurrent use. The background level
// follows the quietest frames down at once and louder ones up slowly.
type Detector struct {
	mutex      sync.Mutex
	background float64
	heard      bool // background holds a level
}

// Speech reports whether the 16-bit little-endian PCM frame holds speech.
func (v *Detector) Speech(audio []byte) bool {
	level := rootMeanSquare(audio)
	v.mutex.Lock()
	defer v.mutex.Unlock()
	speech := level > math.Max(minimumSpeechLevel, v.background*4)
	switch {
	case !v.heard || level < v.background:
		v.background = level
	default:
		v.background += (level - v.background) * 0.005
	}
	v.heard = true
	return speech
}

func rootMeanSquare(audio []byte) float64 {
	samples := len(audio) / 2
	if samples == 0 {
		return 0
	}
	var energy float64
	for index := range samples {
		sample := float64(int16(binary.LittleEndian.Uint16(audio[2*index:]))) / 32768 //nolint:gosec // a sample is 16 bits by definition
		energy += sample * sample
	}
	return math.Sqrt(energy / float64(samples))
}
