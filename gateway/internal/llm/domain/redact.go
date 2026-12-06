package domain

import (
	"regexp"
	"strings"
)

// PII redaction replaces personal identifiers in content bound for an external provider with
// placeholders such as [EMAIL]. The model still sees that an e-mail address was there, which is
// usually all an answer needs, but the address itself never leaves Enclave.
//
// Patterns, not a model: they are fast, predictable and testable, and they find the identifiers
// that have a fixed shape. Names and street addresses have none and are not found; that needs
// a named-entity model (Microsoft Presidio, for example), a later step.

// piiPattern is one kind of identifier and the placeholder that replaces it.
type piiPattern struct {
	placeholder string
	pattern     *regexp.Regexp
	// isMatch, when set, confirms a candidate the pattern found (the Luhn check of card numbers).
	isMatch func(string) bool
}

// piiPatterns are applied in order; an earlier placeholder is never matched by a later pattern.
var piiPatterns = []piiPattern{
	{placeholder: "[EMAIL]", pattern: regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)},
	{placeholder: "[CARD_NUMBER]", pattern: regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`), isMatch: passesLuhn},
	// US social security numbers and Vietnamese citizen ID numbers (CCCD: 12 digits from 0).
	{placeholder: "[ID_NUMBER]", pattern: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b|\b0\d{11}\b`)},
	// International numbers with a +, or national ones from 0 ("0912 345 678"). Plain digit
	// runs such as amounts ("12000000") have no leading 0 or + and are left alone.
	{placeholder: "[PHONE]", pattern: regexp.MustCompile(`(?:\+\d{1,3}[ .-]?|\b0)\d{2,4}(?:[ .-]?\d{3,4}){2}\b`)},
}

// RedactPII returns text with e-mail addresses, card numbers, ID numbers and phone numbers
// replaced by placeholders, and how many it replaced.
func RedactPII(text string) (string, int) {
	count := 0
	for _, p := range piiPatterns {
		text = p.pattern.ReplaceAllStringFunc(text, func(found string) string {
			if p.isMatch != nil && !p.isMatch(found) {
				return found
			}
			count++
			return p.placeholder
		})
	}
	return text, count
}

// RedactMessages returns a copy of messages with RedactPII applied to each, and the total
// number of identifiers replaced. The caller's slice is not changed: another route may need
// the original.
func RedactMessages(messages []Message) ([]Message, int) {
	redacted := make([]Message, len(messages))
	total := 0
	for i, message := range messages {
		content, count := RedactPII(message.Content)
		redacted[i] = Message{Role: message.Role, Content: content}
		total += count
	}
	return redacted, total
}

// RedactInputs returns a copy of embedding inputs with RedactPII applied to each, and the total
// number of identifiers replaced.
func RedactInputs(inputs []string) ([]string, int) {
	redacted := make([]string, len(inputs))
	total := 0
	for i, input := range inputs {
		var count int
		redacted[i], count = RedactPII(input)
		total += count
	}
	return redacted, total
}

// passesLuhn reports whether the digits in number pass the Luhn checksum every payment card
// number carries, so order numbers and other long digit runs are not taken for cards.
func passesLuhn(number string) bool {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, number)
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}
