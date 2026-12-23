package inboxcontext

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// neverQuoteShortest is the fewest letters and digits a never-quote sentence must have to be checked: a shorter one
// ("OK", "thanks") would stop ordinary drafts.
const neverQuoteShortest = 6

// quoteKey is s as never-quote sentences are compared: compatibility-normalized (full width as half width), lower
// case, letters and digits only, so spacing, punctuation and case do not hide a repeat.
func quoteKey(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, s)
}

// QuotesAny is the first of sentences that text repeats (quoteKey contains its key), "" for none.
func QuotesAny(text string, sentences []string) string {
	key := quoteKey(text)
	for _, sentence := range sentences {
		k := quoteKey(sentence)
		if len([]rune(k)) >= neverQuoteShortest && strings.Contains(key, k) {
			return sentence
		}
	}
	return ""
}
