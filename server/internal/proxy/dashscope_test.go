package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func makeTestWAV(seconds int) []byte {
	sampleRate := uint32(16000)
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

func TestParseWAVDurationAndExtractAudio(t *testing.T) {
	wav := makeTestWAV(3)
	if ms := ParseWAVDurationMS(wav); ms != 3000 {
		t.Fatalf("expected 3000 ms, got %d", ms)
	}

	payload, _ := json.Marshal(map[string]any{
		"model": "qwen3-asr-flash",
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type": "input_audio",
						"input_audio": map[string]string{
							"data": "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(wav),
						},
					},
				},
			},
		},
	})
	extracted := ExtractAudioFromPayload(payload)
	if !bytes.Equal(extracted, wav) {
		t.Fatalf("extracted audio mismatch: got %d bytes, want %d", len(extracted), len(wav))
	}
}

func TestDashScopeNativeURL(t *testing.T) {
	got := DashScopeNativeURL("https://dashscope.aliyuncs.com/compatible-mode/v1")
	want := "https://dashscope.aliyuncs.com/api/v1/services/aigc/multimodal-generation/generation"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
