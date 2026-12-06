package proxy

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func makeTestWAVWithRate(seconds int, sampleRate uint32) []byte {
	numChannels := uint16(1)
	bitsPerSample := uint16(16)
	byteRate := sampleRate * uint32(numChannels) * uint32(bitsPerSample/8)
	dataSize := byteRate * uint32(seconds)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&buf, binary.LittleEndian, numChannels)
	_ = binary.Write(&buf, binary.LittleEndian, sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(numChannels*(bitsPerSample/8)))
	_ = binary.Write(&buf, binary.LittleEndian, bitsPerSample)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	buf.Write(make([]byte, dataSize))
	return buf.Bytes()
}

func makeTestWAV(seconds int) []byte {
	return makeTestWAVWithRate(seconds, 16000)
}

func TestParseWAVDurationAndSampleRate(t *testing.T) {
	wav := makeTestWAV(3)
	if ms := ParseWAVDurationMS(wav); ms != 3000 {
		t.Fatalf("expected 3000 ms, got %d", ms)
	}
	if sr := ParseWAVSampleRate(wav); sr != 16000 {
		t.Fatalf("expected 16000 Hz, got %d", sr)
	}

	wav48 := makeTestWAVWithRate(2, 48000)
	if ms := ParseWAVDurationMS(wav48); ms != 2000 {
		t.Fatalf("expected 2000 ms, got %d", ms)
	}
	if sr := ParseWAVSampleRate(wav48); sr != 48000 {
		t.Fatalf("expected 48000 Hz, got %d", sr)
	}

	if sr := ParseWAVSampleRate([]byte("not a wav")); sr != 16000 {
		t.Fatalf("expected default 16000 Hz for non-WAV, got %d", sr)
	}
}

func TestDashScopeNativeURL(t *testing.T) {
	got := DashScopeNativeURL("https://dashscope.aliyuncs.com/compatible-mode/v1")
	want := "https://dashscope.aliyuncs.com/api/v1/services/aigc/multimodal-generation/generation"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
