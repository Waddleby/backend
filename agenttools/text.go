package agenttools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text reports whether s is one visible line of at most n characters.
func Text(s string, n int) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && strings.IndexFunc(s, unicode.IsControl) < 0 && utf8.RuneCountInString(s) <= n
}

// Hidden reports whether a character can change or carry text without being
// seen. The two joiners and the two emoji selectors stay, because Persian,
// Hindi and emoji need them. So do the Arabic number signs, which are visible.
func Hidden(r rune) bool {
	switch r {
	case '\n', '\r', '\t', 0x200c, 0x200d, 0xfe0e, 0xfe0f:
		return false
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) &&
		!unicode.Is(unicode.Prepended_Concatenation_Mark, r)
}

// Lines is Text with line breaks and tabs.
func Lines(s string, n int) bool {
	return Text(strings.NewReplacer("\n", " ", "\t", " ").Replace(s), n)
}

// OneLine puts model text on a single line. A line break means nothing in a
// title or a label, so it becomes a space instead of costing the whole answer.
// Any other control character stays, and Text refuses it.
func OneLine(s string) string {
	broken := func(r rune) bool { return strings.ContainsRune("\r\n\t\u2028\u2029", r) }
	if !strings.ContainsFunc(s, broken) {
		return s
	}
	var parts []string
	for _, part := range strings.FieldsFunc(s, broken) {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " ")
}

var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n")

// Paragraphs keeps the line breaks of a draft, with at most one empty line in
// a row. Like OneLine it leaves other control characters for Lines to refuse.
func Paragraphs(s string) string {
	var out []string
	for line := range strings.SplitSeq(lineBreaks.Replace(s), "\n") {
		line = strings.TrimRight(strings.ReplaceAll(line, "\t", " "), " ")
		if line == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// markdown keeps the layout of a document, where indentation has a meaning.
func markdown(s string) string {
	return strings.ReplaceAll(lineBreaks.Replace(s), "\t", "    ")
}

// Quotes reports whether source contains quote word for word. A quote is kept
// on one line, so a line break in the source counts as a space.
func Quotes(source, quote string) bool {
	return strings.Contains(source, quote) || strings.Contains(OneLine(source), OneLine(quote))
}
