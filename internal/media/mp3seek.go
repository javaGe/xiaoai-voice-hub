package media

import (
	"bytes"
	"io"
)

var (
	mpeg1Layer3Bitrates = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mpeg2Layer3Bitrates = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	mpeg1SampleRates    = [4]int{44100, 48000, 32000, 0}
	mpeg2SampleRates    = [4]int{22050, 24000, 16000, 0}
	mpeg25SampleRates   = [4]int{11025, 12000, 8000, 0}
)

// findMP3SeekOffset locates a frame-aligned byte offset in an MP3 file corresponding
// to startSec seconds into a track of durationSec seconds.
// Returns 0 when seeking is not applicable or no valid MPEG frame boundary is found.
func findMP3SeekOffset(r io.ReaderAt, fileSize int64, durationSec int, startSec int) int64 {
	if r == nil || fileSize <= 1024 || durationSec <= 0 || startSec <= 0 || startSec >= durationSec {
		return 0
	}

	audioStart := id3v2TagSize(r, fileSize)
	audioLen := fileSize - audioStart
	if audioLen <= 1024 {
		return 0
	}

	approxOffset := audioStart + (audioLen*int64(startSec))/int64(durationSec)
	if approxOffset < audioStart {
		approxOffset = audioStart
	}
	if approxOffset >= fileSize-64 {
		return 0
	}

	const windowSize = 8192
	bufLen := int64(windowSize)
	if approxOffset+bufLen > fileSize {
		bufLen = fileSize - approxOffset
	}
	buf := make([]byte, bufLen)
	n, err := r.ReadAt(buf, approxOffset)
	if err != nil && err != io.EOF {
		return 0
	}
	buf = buf[:n]

	for i := 0; i+4 <= len(buf); i++ {
		frameLen := parseMPEGFrameLength(buf[i : i+4])
		if frameLen < 24 {
			continue
		}
		next := i + frameLen
		if next+4 <= len(buf) {
			if parseMPEGFrameLength(buf[next:next+4]) >= 24 {
				return approxOffset + int64(i)
			}
		}
	}
	return 0
}

func id3v2TagSize(r io.ReaderAt, fileSize int64) int64 {
	var hdr [10]byte
	if _, err := r.ReadAt(hdr[:], 0); err != nil {
		return 0
	}
	if !bytes.Equal(hdr[:3], []byte("ID3")) {
		return 0
	}
	if hdr[6]&0x80 != 0 || hdr[7]&0x80 != 0 || hdr[8]&0x80 != 0 || hdr[9]&0x80 != 0 {
		return 0
	}
	size := int64(hdr[6])<<21 | int64(hdr[7])<<14 | int64(hdr[8])<<7 | int64(hdr[9])
	total := 10 + size
	if hdr[5]&0x10 != 0 {
		total += 10
	}
	if total < 0 || total >= fileSize {
		return 0
	}
	return total
}

func parseMPEGFrameLength(hdr []byte) int {
	if len(hdr) < 4 {
		return 0
	}
	if hdr[0] != 0xFF || (hdr[1]&0xE0) != 0xE0 {
		return 0
	}
	versionBits := (hdr[1] >> 3) & 0x03
	if versionBits == 1 {
		return 0
	}
	layerBits := (hdr[1] >> 1) & 0x03
	if layerBits != 1 { // Layer III (MP3) only
		return 0
	}
	bitrateIdx := (hdr[2] >> 4) & 0x0F
	sampleRateIdx := (hdr[2] >> 2) & 0x03
	padding := int((hdr[2] >> 1) & 0x01)

	var bitrateKbps, sampleRate, coeff int
	switch versionBits {
	case 3: // MPEG Version 1
		bitrateKbps = mpeg1Layer3Bitrates[bitrateIdx]
		sampleRate = mpeg1SampleRates[sampleRateIdx]
		coeff = 144000
	case 2: // MPEG Version 2
		bitrateKbps = mpeg2Layer3Bitrates[bitrateIdx]
		sampleRate = mpeg2SampleRates[sampleRateIdx]
		coeff = 72000
	case 0: // MPEG Version 2.5
		bitrateKbps = mpeg2Layer3Bitrates[bitrateIdx]
		sampleRate = mpeg25SampleRates[sampleRateIdx]
		coeff = 72000
	default:
		return 0
	}
	if bitrateKbps <= 0 || sampleRate <= 0 {
		return 0
	}
	return (coeff*bitrateKbps)/sampleRate + padding
}
