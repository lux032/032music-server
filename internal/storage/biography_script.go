package storage

import (
	"strings"
	"sync"
	"unicode"

	"github.com/longbridgeapp/opencc"
)

var (
	bioT2SOnce sync.Once
	bioT2SCC   *opencc.OpenCC
)

const (
	// minTraditionalHanDiffs requires at least 3 converted Han characters in the
	// narrative body so an occasional proper-noun kanji or variant character does
	// not misclassify a Mainland Simplified biography as Traditional Chinese.
	minTraditionalHanDiffs = 3
	// minTraditionalHanRatio is the minimum fraction of converted Han characters
	// among narrative Han characters for a zh biography to be treated as
	// containing Traditional Chinese prose (including mixed-script articles).
	minTraditionalHanRatio = 0.02
)

func getBioT2S() *opencc.OpenCC {
	bioT2SOnce.Do(func() {
		cc, err := opencc.New("t2s")
		if err == nil {
			bioT2SCC = cc
		}
	})
	return bioT2SCC
}

// ToSimplifiedChinese converts Traditional Chinese text to Simplified Chinese
// using OpenCC t2s. If the input is empty or OpenCC initialization/conversion
// fails, it safely returns the original text unchanged.
func ToSimplifiedChinese(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	cc := getBioT2S()
	if cc == nil {
		return text
	}
	converted, err := cc.Convert(text)
	if err != nil || strings.TrimSpace(converted) == "" {
		return text
	}
	return converted
}

// stripQuotedAndParentheticalSpans removes matched parenthetical annotations
// ((...), （...）) and quoted work titles (《...》, 「...」, 『...』) in linear
// time so foreign native names or original-script work titles inside a
// Simplified Chinese biography do not skew Traditional Chinese detection.
// Unmatched opening delimiters are left untouched so malformed punctuation
// never swallows prose.
func stripQuotedAndParentheticalSpans(text string) string {
	runes := []rune(text)
	n := len(runes)
	if n == 0 {
		return ""
	}
	type openFrame struct {
		pos  int
		kind int
	}
	var stack []openFrame
	var openCounts [5]int
	diff := make([]int, n+1)
	for i, r := range runes {
		if kind, isOpen := bioDelimiterOpenKind(r); isOpen {
			stack = append(stack, openFrame{pos: i, kind: kind})
			openCounts[kind]++
			continue
		}
		kind, isClose := bioDelimiterCloseKind(r)
		if !isClose || openCounts[kind] == 0 {
			continue
		}
		for s := len(stack) - 1; s >= 0; s-- {
			openCounts[stack[s].kind]--
			if stack[s].kind == kind {
				diff[stack[s].pos]++
				diff[i+1]--
				stack = stack[:s]
				break
			}
		}
	}
	var b strings.Builder
	b.Grow(len(text))
	depth := 0
	for i, r := range runes {
		depth += diff[i]
		if depth == 0 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func bioDelimiterOpenKind(open rune) (int, bool) {
	switch open {
	case '(':
		return 0, true
	case '（':
		return 1, true
	case '《':
		return 2, true
	case '「':
		return 3, true
	case '『':
		return 4, true
	default:
		return -1, false
	}
}

func bioDelimiterCloseKind(closeRune rune) (int, bool) {
	switch closeRune {
	case ')':
		return 0, true
	case '）':
		return 1, true
	case '》':
		return 2, true
	case '」':
		return 3, true
	case '』':
		return 4, true
	default:
		return -1, false
	}
}

// HasTraditionalChineseBody reports whether the narrative prose of a Chinese
// biography contains clear Traditional Chinese script features after excluding
// parenthetical annotations and quoted work titles.
func HasTraditionalChineseBody(text string) bool {
	body := strings.TrimSpace(stripQuotedAndParentheticalSpans(text))
	if body == "" {
		return false
	}
	cc := getBioT2S()
	if cc == nil {
		return false
	}
	converted, err := cc.Convert(body)
	if err != nil {
		return false
	}
	origRunes := []rune(body)
	convRunes := []rune(converted)

	var hanCount, diffCount int
	if len(origRunes) == len(convRunes) {
		for i, r := range origRunes {
			if !unicode.In(r, unicode.Han) {
				continue
			}
			hanCount++
			if r != convRunes[i] {
				diffCount++
			}
		}
	} else {
		origFreq := make(map[rune]int)
		convFreq := make(map[rune]int)
		for _, r := range origRunes {
			if unicode.In(r, unicode.Han) {
				hanCount++
				origFreq[r]++
			}
		}
		for _, r := range convRunes {
			if unicode.In(r, unicode.Han) {
				convFreq[r]++
			}
		}
		for r, c := range origFreq {
			if delta := c - convFreq[r]; delta > 0 {
				diffCount += delta
			}
		}
	}
	if hanCount == 0 || diffCount < minTraditionalHanDiffs {
		return false
	}
	return float64(diffCount)/float64(hanCount) >= minTraditionalHanRatio
}

// isLikelyChineseText reports whether untagged profile prose (after stripping
// parenthetical annotations and quoted titles) is written in Chinese rather
// than Japanese, Korean, or English with an incidental Han artist name.
func isLikelyChineseText(text string) bool {
	body := stripQuotedAndParentheticalSpans(text)
	var han, hiragana, katakana, hangul, latin int
	for _, r := range body {
		switch {
		case unicode.In(r, unicode.Hiragana):
			hiragana++
		case unicode.In(r, unicode.Katakana):
			katakana++
		case unicode.In(r, unicode.Hangul):
			hangul++
		case unicode.In(r, unicode.Han):
			han++
		case unicode.In(r, unicode.Latin):
			latin++
		}
	}
	if han == 0 || hiragana > 0 || hangul > 0 {
		return false
	}
	if katakana > 0 && katakana*5 >= han {
		return false
	}
	if latin == 0 {
		return han >= 2
	}
	return han >= 6 && han*2 >= latin
}
