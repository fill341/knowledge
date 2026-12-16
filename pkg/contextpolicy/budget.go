package contextpolicy

import "unicode/utf8"

// CharsPerToken is the provider-independent estimate used by Knowledge.
const CharsPerToken = 3.5

func Chars(tokens int) int { return int(float64(tokens) * CharsPerToken) }

func Estimate(text string) int {
	return int(float64(utf8.RuneCountInString(text))/CharsPerToken + 0.999)
}
