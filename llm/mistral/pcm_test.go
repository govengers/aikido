package mistral

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/govengers/aikido/llm"
)

// split cuts data into chunks of size bytes.
func split(data []byte, size int) [][]byte {
	var chunks [][]byte
	for len(data) > size {
		chunks = append(chunks, data[:size])
		data = data[size:]
	}
	return append(chunks, data)
}

// extensibleFloatHeader is a WAVE_FORMAT_EXTENSIBLE header naming float
// samples, with a LIST chunk of odd length before the data.
func extensibleFloatHeader() []byte {
	var header bytes.Buffer
	write := func(value any) { _ = binary.Write(&header, binary.LittleEndian, value) }
	header.WriteString("RIFF")
	write(uint32(0))
	header.WriteString("WAVEfmt ")
	write(uint32(40))
	write(uint16(wavExtensible))
	write(uint16(1))
	write(uint32(SampleRate))
	write(uint32(SampleRate * 4))
	write(uint16(4))
	write(uint16(32))
	write(uint16(22))
	write(uint16(32))
	write(uint32(4))
	write(uint16(wavFloat))
	header.Write(make([]byte, 14)) // rest of the sub format GUID
	header.WriteString("LIST")
	write(uint32(3))
	header.WriteString("abc\x00") // padded to an even length
	header.WriteString("data")
	write(uint32(0))
	return header.Bytes()
}

func TestPCMDecoder(t *testing.T) {
	t.Parallel()
	integerWAV := append(streamedWAVHeader(wavIntegerPCM, 1, SampleRate, 16), integerSamples(1, -1, 300)...)
	floatWAV := append(streamedWAVHeader(wavFloat, 1, SampleRate, 32), floatSamples(0, 0.5, -1, 2, float32(math.NaN()), -0.000001)...)
	testCases := []struct {
		name   string
		chunks [][]byte
		want   []byte
	}{
		{name: "raw PCM split inside a sample", chunks: [][]byte{{1}, {2, 3}, {4, 5}}, want: []byte{1, 2, 3, 4}},
		{name: "raw PCM that starts like RIFF", chunks: [][]byte{[]byte("RI"), []byte("xy")}, want: []byte("RIxy")},
		{name: "integer WAV in one chunk", chunks: [][]byte{integerWAV}, want: integerSamples(1, -1, 300)},
		{name: "integer WAV byte by byte", chunks: split(integerWAV, 1), want: integerSamples(1, -1, 300)},
		{name: "float WAV in threes", chunks: split(floatWAV, 3), want: integerSamples(0, 16384, -32767, 32767, 0, 0)},
		{name: "extensible float WAV", chunks: [][]byte{extensibleFloatHeader(), floatSamples(0.25)}, want: integerSamples(8192)},
		{name: "nothing", chunks: nil, want: nil},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			var decoder pcmDecoder
			var sound []byte
			for _, chunk := range testCase.chunks {
				decoded, err := decoder.decode(chunk)
				if err != nil {
					t.Fatalf("decode: %v", err)
				}
				sound = append(sound, decoded...)
			}
			if err := decoder.finish(); err != nil {
				t.Fatalf("finish: %v", err)
			}
			if !bytes.Equal(sound, testCase.want) {
				t.Errorf("sound %v, want %v", sound, testCase.want)
			}
		})
	}
}

func TestPCMDecoderRefuses(t *testing.T) {
	t.Parallel()
	dataFirst := append([]byte("RIFF\x00\x00\x00\x00WAVEdata\x00\x00\x00\x00"), integerSamples(1)...)
	hugeChunk := append([]byte("RIFF\x00\x00\x00\x00WAVEjunk\xff\xff\x01\x00"), make([]byte, maximumHeaderBytes)...)
	testCases := map[string][]byte{
		"stereo":              streamedWAVHeader(wavIntegerPCM, 2, SampleRate, 16),
		"16 kHz":              streamedWAVHeader(wavIntegerPCM, 1, 16000, 16),
		"8-bit":               streamedWAVHeader(wavIntegerPCM, 1, SampleRate, 8),
		"24-bit":              streamedWAVHeader(wavIntegerPCM, 1, SampleRate, 24),
		"ADPCM":               streamedWAVHeader(2, 1, SampleRate, 4),
		"short format":        []byte("RIFF\x00\x00\x00\x00WAVEfmt \x04\x00\x00\x00\x01\x00\x01\x00data\x00\x00\x00\x00"),
		"samples before fmt":  dataFirst,
		"RIFF that is no WAV": []byte("RIFF\x00\x00\x00\x00AVI LIST"),
		"header without end":  hugeChunk,
	}
	for name, audio := range testCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var decoder pcmDecoder
			if _, err := decoder.decode(audio); !errors.Is(err, llm.ErrInvalidResponse) {
				t.Errorf("decode = %v, want ErrInvalidResponse", err)
			}
		})
	}
}

func TestPCMDecoderEndsInsideTheHeader(t *testing.T) {
	t.Parallel()
	var decoder pcmDecoder
	if sound, err := decoder.decode(streamedWAVHeader(wavFloat, 1, SampleRate, 32)[:30]); err != nil || sound != nil {
		t.Fatalf("decode = %v, %v; want nothing yet", sound, err)
	}
	if err := decoder.finish(); !errors.Is(err, llm.ErrInvalidResponse) {
		t.Errorf("finish = %v, want ErrInvalidResponse", err)
	}
}
