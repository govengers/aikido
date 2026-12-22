package mistral

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/govengers/aikido/llm"
)

// WAV format tags; an extensible header names one of the others in its sub
// format.
const (
	wavIntegerPCM = 1
	wavFloat      = 3
	wavExtensible = 0xFFFE
)

const (
	riffHeaderBytes  = 12
	chunkHeaderBytes = 8
	// minimumFormatBytes and extensibleTagOffset are the layout of a WAV fmt
	// chunk: the plain fields, and where an extensible one names its format.
	minimumFormatBytes  = 16
	extensibleTagOffset = 24
	// maximumHeaderBytes bounds what is buffered while looking for the
	// samples; a real header is under a hundred bytes.
	maximumHeaderBytes = 64 << 10
)

var riffMagic = []byte("RIFF")

// pcmDecoder turns the audio of one generation into 16-bit little-endian
// mono PCM at SampleRate, chunk by chunk. Audio that starts with a WAV header
// is read by it, 16-bit integer or 32-bit float samples; any other audio is
// taken as 16-bit PCM already, which is what local servers stream whatever
// format was asked for. The data size in the header is ignored: a stream
// writes the header before it knows the size.
type pcmDecoder struct {
	pending  []byte // what is not decoded yet: an incomplete header or sample
	decoding bool   // the format is known
	float    bool   // the samples are 32-bit float
}

// decode returns the whole samples the audio so far completes, converted.
func (d *pcmDecoder) decode(chunk []byte) ([]byte, error) {
	d.pending = append(d.pending, chunk...)
	if !d.decoding {
		known, err := d.readFormat()
		if err != nil || !known {
			return nil, err
		}
	}
	return d.samples(), nil
}

// finish fails for audio that ended before its samples began. A byte of an
// incomplete sample at the end is dropped.
func (d *pcmDecoder) finish() error {
	if !d.decoding && len(d.pending) > 0 {
		return fmt.Errorf("aikido/mistral: speech: the audio ended inside its WAV header: %w", llm.ErrInvalidResponse)
	}
	return nil
}

// readFormat takes the format from the WAV header and drops the header. It
// reports false while the header is still incomplete.
func (d *pcmDecoder) readFormat() (bool, error) {
	if !bytes.HasPrefix(riffMagic, d.pending[:min(len(d.pending), len(riffMagic))]) {
		d.decoding = true // no WAV: 16-bit PCM
		return true, nil
	}
	header, complete, err := parseWAVHeader(d.pending)
	switch {
	case err != nil:
		return false, err
	case !complete && len(d.pending) > maximumHeaderBytes:
		return false, fmt.Errorf("aikido/mistral: speech: no samples in the first %d bytes of the WAV: %w", maximumHeaderBytes, llm.ErrInvalidResponse)
	case !complete:
		return false, nil
	}
	d.decoding, d.float = true, header.float
	d.pending = d.pending[header.size:]
	return true, nil
}

// samples converts the whole samples pending and keeps the rest.
func (d *pcmDecoder) samples() []byte {
	sampleBytes := 2
	if d.float {
		sampleBytes = 4
	}
	whole := len(d.pending) / sampleBytes * sampleBytes
	if whole == 0 {
		return nil
	}
	var sound []byte
	if d.float {
		sound = floatToInteger(d.pending[:whole])
	} else {
		sound = bytes.Clone(d.pending[:whole])
	}
	d.pending = append(d.pending[:0], d.pending[whole:]...)
	return sound
}

// wavHeader is what a WAV header says about its samples.
type wavHeader struct {
	float bool
	size  int // bytes up to the first sample
}

// parseWAVHeader reads a WAV header up to its data chunk. It reports false
// while data ends before that.
func parseWAVHeader(data []byte) (wavHeader, bool, error) {
	if len(data) < riffHeaderBytes {
		return wavHeader{}, false, nil
	}
	if string(data[8:riffHeaderBytes]) != "WAVE" {
		return wavHeader{}, false, fmt.Errorf("aikido/mistral: speech: RIFF audio that is no WAV: %w", llm.ErrInvalidResponse)
	}
	var header wavHeader
	formatRead := false
	for offset := riffHeaderBytes; len(data) >= offset+chunkHeaderBytes; {
		identifier := string(data[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+chunkHeaderBytes]))
		start := offset + chunkHeaderBytes
		if identifier == "data" {
			if !formatRead {
				return wavHeader{}, false, fmt.Errorf("aikido/mistral: speech: WAV samples before their format: %w", llm.ErrInvalidResponse)
			}
			header.size = start
			return header, true, nil
		}
		end := start + size + size%2 // chunks are padded to an even length
		if len(data) < end {
			return wavHeader{}, false, nil
		}
		if identifier == "fmt " {
			float, err := parseWAVFormat(data[start : start+size])
			if err != nil {
				return wavHeader{}, false, err
			}
			header.float, formatRead = float, true
		}
		offset = end
	}
	return wavHeader{}, false, nil
}

// parseWAVFormat reads a fmt chunk and reports whether its samples are
// 32-bit float rather than 16-bit integers. Anything else fails: more than
// one channel, another rate than SampleRate, another sample size.
func parseWAVFormat(chunk []byte) (bool, error) {
	if len(chunk) < minimumFormatBytes {
		return false, fmt.Errorf("aikido/mistral: speech: WAV format of %d bytes: %w", len(chunk), llm.ErrInvalidResponse)
	}
	tag := binary.LittleEndian.Uint16(chunk[0:2])
	channels := binary.LittleEndian.Uint16(chunk[2:4])
	rate := binary.LittleEndian.Uint32(chunk[4:8])
	bits := binary.LittleEndian.Uint16(chunk[14:16])
	if tag == wavExtensible && len(chunk) >= extensibleTagOffset+2 {
		tag = binary.LittleEndian.Uint16(chunk[extensibleTagOffset : extensibleTagOffset+2])
	}
	switch {
	case channels != 1 || rate != SampleRate:
		return false, fmt.Errorf("aikido/mistral: speech: WAV with %d channels at %d Hz, want mono at %d Hz: %w", channels, rate, SampleRate, llm.ErrInvalidResponse)
	case tag == wavIntegerPCM && bits == 16:
		return false, nil
	case tag == wavFloat && bits == 32:
		return true, nil
	default:
		return false, fmt.Errorf("aikido/mistral: speech: WAV format %d with %d-bit samples, want 16-bit integer or 32-bit float: %w", tag, bits, llm.ErrInvalidResponse)
	}
}

// floatToInteger converts 32-bit float samples to 16-bit integer ones,
// clipping what lies outside -1 to 1.
func floatToInteger(samples []byte) []byte {
	converted := make([]byte, len(samples)/2)
	for index := 0; index+4 <= len(samples); index += 4 {
		value := math.Float32frombits(binary.LittleEndian.Uint32(samples[index:]))
		binary.LittleEndian.PutUint16(converted[index/2:], uint16(integerSample(value))) //nolint:gosec // G115: the two's complement bits of the int16 are the sample
	}
	return converted
}

func integerSample(value float32) int16 {
	switch {
	case math.IsNaN(float64(value)):
		return 0
	case value >= 1:
		return math.MaxInt16
	case value <= -1:
		return -math.MaxInt16
	default:
		return int16(math.Round(float64(value) * math.MaxInt16))
	}
}
