package tts

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"strings"

	mp3 "github.com/hajimehoshi/go-mp3"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

const (
	TargetSampleRate = 24000
)

// Synthesizer converts a sentence into 24kHz 16-bit signed little-endian mono PCM chunks.
type Synthesizer interface {
	Synthesize(ctx context.Context, text string, onPCM24k func([]byte)) error
}

func NewSynthesizer(cfg config.TTSConfig) (Synthesizer, error) {
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	switch provider {
	case "", "edge_tts":
		edgeSynth := NewEdgeSynthesizer(cfg)
		if strings.TrimSpace(cfg.Endpoint) != "" {
			httpFallback, err := NewHTTPSynthesizer(cfg)
			if err == nil {
				return &fallbackSynthesizer{
					primary:  edgeSynth,
					fallback: httpFallback,
				}, nil
			}
		}
		return edgeSynth, nil
	case "http_tts", "cosyvoice_http", "kokoro_http", "openai_tts":
		return NewHTTPSynthesizer(cfg)
	default:
		return nil, fmt.Errorf("unsupported tts provider %q", cfg.Provider)
	}
}

type fallbackSynthesizer struct {
	primary  Synthesizer
	fallback Synthesizer
}

func (f *fallbackSynthesizer) Synthesize(ctx context.Context, text string, onPCM24k func([]byte)) error {
	emitted := false
	err := f.primary.Synthesize(ctx, text, func(chunk []byte) {
		if len(chunk) > 0 {
			emitted = true
			onPCM24k(chunk)
		}
	})
	if err == nil || emitted || ctx.Err() != nil || f.fallback == nil {
		return err
	}
	return f.fallback.Synthesize(ctx, text, onPCM24k)
}

// DecodeMP3ToPCM24kMono decodes MP3 bytes to 24kHz S16LE mono PCM using pure Go go-mp3.
func DecodeMP3ToPCM24kMono(ctx context.Context, mp3Bytes []byte, onPCM24k func([]byte)) error {
	if len(mp3Bytes) == 0 {
		return nil
	}
	decoder, err := mp3.NewDecoder(bytes.NewReader(mp3Bytes))
	if err != nil {
		return fmt.Errorf("init mp3 decoder: %w", err)
	}
	srcRate := decoder.SampleRate()
	if srcRate <= 0 {
		srcRate = TargetSampleRate
	}

	// go-mp3 always outputs 16-bit signed LE 2-channel stereo PCM (4 bytes per sample frame).
	rawBuf := make([]byte, 16384)
	var leftover []byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := decoder.Read(rawBuf)
		if n > 0 {
			chunk := rawBuf[:n]
			if len(leftover) > 0 {
				combined := make([]byte, len(leftover)+len(chunk))
				copy(combined, leftover)
				copy(combined[len(leftover):], chunk)
				chunk = combined
				leftover = nil
			}
			aligned := len(chunk) - (len(chunk) % 4)
			if aligned < len(chunk) {
				leftover = append([]byte(nil), chunk[aligned:]...)
				chunk = chunk[:aligned]
			}
			if aligned > 0 {
				mono := stereoS16ToMono(chunk)
				if srcRate != TargetSampleRate {
					mono = resampleS16MonoLinear(mono, srcRate, TargetSampleRate)
				}
				if len(mono) > 0 && onPCM24k != nil {
					onPCM24k(mono)
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("decode mp3 frame: %w", readErr)
		}
	}
	return nil
}

func stereoS16ToMono(stereo []byte) []byte {
	frames := len(stereo) / 4
	if frames == 0 {
		return nil
	}
	mono := make([]byte, frames*2)
	for i := 0; i < frames; i++ {
		left := int32(int16(binary.LittleEndian.Uint16(stereo[i*4 : i*4+2])))
		right := int32(int16(binary.LittleEndian.Uint16(stereo[i*4+2 : i*4+4])))
		avg := int16((left + right) / 2)
		binary.LittleEndian.PutUint16(mono[i*2:i*2+2], uint16(avg))
	}
	return mono
}

func resampleS16MonoLinear(pcm []byte, srcRate, dstRate int) []byte {
	if srcRate == dstRate || srcRate <= 0 || dstRate <= 0 || len(pcm) < 4 {
		return pcm
	}
	srcSamples := len(pcm) / 2
	dstSamples := int(int64(srcSamples) * int64(dstRate) / int64(srcRate))
	if dstSamples <= 0 {
		return nil
	}
	out := make([]byte, dstSamples*2)
	ratio := float64(srcRate) / float64(dstRate)
	for i := 0; i < dstSamples; i++ {
		pos := float64(i) * ratio
		idx := int(pos)
		frac := pos - float64(idx)
		if idx >= srcSamples-1 {
			idx = srcSamples - 1
			sample := binary.LittleEndian.Uint16(pcm[idx*2 : idx*2+2])
			binary.LittleEndian.PutUint16(out[i*2:i*2+2], sample)
			continue
		}
		s0 := float64(int16(binary.LittleEndian.Uint16(pcm[idx*2 : idx*2+2])))
		s1 := float64(int16(binary.LittleEndian.Uint16(pcm[(idx+1)*2 : (idx+1)*2+2])))
		val := int16(s0 + (s1-s0)*frac)
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(val))
	}
	return out
}

// StripWAVHeaderIfPresent returns raw PCM payload and sample rate when input is a RIFF/WAVE blob.
func StripWAVHeaderIfPresent(data []byte) (pcm []byte, sampleRate int, channels int, ok bool) {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return data, TargetSampleRate, 1, false
	}
	sampleRate = TargetSampleRate
	channels = 1
	pos := 12
	for pos+8 <= len(data) {
		chunkID := string(data[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		bodyStart := pos + 8
		if bodyStart > len(data) {
			break
		}
		switch chunkID {
		case "fmt ":
			if bodyStart+16 <= len(data) {
				channels = int(binary.LittleEndian.Uint16(data[bodyStart+2 : bodyStart+4]))
				sampleRate = int(binary.LittleEndian.Uint32(data[bodyStart+4 : bodyStart+8]))
			}
		case "data":
			bodyEnd := bodyStart + chunkSize
			if chunkSize <= 0 || bodyEnd > len(data) {
				bodyEnd = len(data)
			}
			return data[bodyStart:bodyEnd], sampleRate, channels, true
		}
		pos = bodyStart + chunkSize
		if chunkSize%2 == 1 {
			pos++
		}
	}
	return data[44:], sampleRate, channels, true
}
