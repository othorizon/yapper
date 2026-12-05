package vocab

import "testing"

func TestNormalizeAndValidateTerm(t *testing.T) {
	if NormalizeTermKey("Claude Code") != "claudecode" || NormalizeTermKey("claude-code") != "claudecode" {
		t.Fatalf("unexpected normalized keys")
	}
	if !ValidateTerm("Hindsight") || !ValidateTerm("pgvector") || !ValidateTerm("阿里云百炼") {
		t.Fatalf("expected valid domain terms to pass")
	}
	for _, bad := range []string{"a", "the", "我们", "this is too many words here", "hello, world", "12345"} {
		if ValidateTerm(bad) {
			t.Fatalf("expected %q to fail ValidateTerm", bad)
		}
	}
}

func TestExtractCorrectionsAndSoundsLikeMerge(t *testing.T) {
	pairs := ExtractCorrections("今天集成了 handinsight 记忆系统", "今天集成了 Hindsight 记忆系统")
	if len(pairs) != 1 || pairs[0].Term != "Hindsight" || pairs[0].SoundsLike != "handinsight" {
		t.Fatalf("unexpected correction pairs: %+v", pairs)
	}
	merged := MergeSoundsLike([]string{"handinsight", "handsight"}, []string{"HANDINSIGHT", "hand insight"}, 8)
	if len(merged) != 3 {
		t.Fatalf("expected 3 deduped sounds_like, got %v", merged)
	}
}
