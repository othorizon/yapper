package proxy

import (
	"slices"
	"strings"
)

// repeatEnd returns the first position after the last complete copy.
func repeatEnd[T comparable](seq []T, start, width int) int {
	end := start + width
	for end+width <= len(seq) && slices.Equal(seq[start:start+width], seq[end:end+width]) {
		end += width
	}
	return end
}

// Only shorten the model input. Work on the original code points, without
// normalization. A fold can expose another loop, so repeat until stable.
func sanitizeExtremeASR(text string) string {
	const protected = "0123456789\x60/\\{}[]_=<>$#@\"'“”‘’「」『』"
	const numerals = "零〇一二三四五六七八九十百千万亿两幺壹贰叁肆伍陆柒捌玖拾"
	if len(text) < 20*3 || strings.ContainsAny(text, protected) {
		return text
	}
	rs := []rune(text)
	for {
		out := rs[:0]
		for i := 0; i < len(rs); {
			width, end := 1, i+1
			numeric := true
			for n := 1; n <= 8 && i+6*n <= len(rs); n++ {
				c := rs[i+n-1]
				if !isGuardCJK(c) {
					break
				}
				numeric = numeric && strings.ContainsRune(numerals, c)
				j := repeatEnd(rs, i, n)
				if j-i < max(20, 6*n) {
					continue
				}
				width, end = n, j
				if numeric || (n == 1 && strings.ContainsRune("哈嘿呵嘻", c)) {
					width = end - i
				}
				break
			}
			out = append(out, rs[i:i+width]...)
			i = end
		}
		if len(out) == len(rs) {
			return string(out)
		}
		rs = out
	}
}
