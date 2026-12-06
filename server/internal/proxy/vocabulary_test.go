package proxy

import "testing"

func TestCloudVocabularyEcho(t *testing.T) {
	words := []string{"Claude", "Claude Code", "GitHub", "OpenAI", "MCP"}
	for _, tc := range []struct {
		text string
		echo bool
	}{
		{"Claude Code、GitHub，OpenAI、MCP", true},
		{"Claude Code、GitHub，OpenAI", false},
		{"Claude Code、GitHub，OpenAI 是我常用的 MCP 工具", false},
		{"MCP, OpenAI, GitHub, Claude Code", false},
	} {
		if got := echoesVocabulary(tc.text, words); got != tc.echo {
			t.Errorf("%q echo=%v", tc.text, got)
		}
	}
}
