package agenttools

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const priceSpace = " \u00a0\u2007\u2009\u202f" // The last four never break.

var (
	priceMarks = strings.NewReplacer("’", "'", "‘", "'", "\u00a0", " ", "\u2007", " ", "\u2009", " ", "\u202f", " ")
	// Whole groups of three, joined by one kind of mark.
	groupedDigits = regexp.MustCompile(`^(?:[0-9]+|[0-9]{1,3}(?:(?:\.[0-9]{3})+|(?:,[0-9]{3})+|(?:'[0-9]{3})+|(?: [0-9]{3})+))$`)
	// A dash in the place of the cents, as in 1491.– and 169,-
	noCents = regexp.MustCompile(`[.,](?:--?|[–—−])$`)
	// Digits joined by a mark are one token, so that no part of a date, a
	// range or a longer price passes for an amount.
	priceToken = regexp.MustCompile(`([0-9]{1,3}(?:[` + priceSpace + `][0-9]{3})+(?:[.,][0-9]+)?)(?:[^0-9]|$)|([0-9]+(?:[.,'’‘/–-][0-9]+)*)`)
	centsDash  = regexp.MustCompile(`^[.,](?:--?|[–—−])`)
	splitFront = regexp.MustCompile(`(?:^|[^0-9.,'’/-])[0-9]{1,3}(?: [0-9]{3})* $`)
	priceStart = regexp.MustCompile(`^[0-9]{3}(?:[.,][0-9]+|[.,][-–—−]+)? ?(?:[A-Z]{3}\b|[€$£¥])`)
	priceEnd   = regexp.MustCompile(`(?:\b[A-Z]{3}|[€$£¥]) ?[0-9]{1,3}(?: [0-9]{3})*$`)
	splitBack  = regexp.MustCompile(`^ [0-9]{3}(?:[^0-9]|$)`)
)

func currencyNames(code string) []string {
	switch code {
	case "USD":
		return []string{code, "US$", "$"}
	case "EUR":
		return []string{code, "€"}
	case "GBP":
		return []string{code, "£"}
	case "JPY":
		return []string{code, "¥", "円"}
	case "CAD":
		return []string{code, "CA$", "C$"}
	case "AUD":
		return []string{code, "A$"}
	case "CHF":
		return []string{code, "FR.", "SFR."}
	}
	return []string{code}
}

func pageCountry(source string) string {
	u, err := url.Parse(source)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	return host[strings.LastIndexByte(host, '.')+1:]
}

// One mark before three final digits is a thousand in Berlin and a fraction in
// Boston. Only the currency or the country of the page can tell. Empty means
// that they do not, or that they disagree.
func thousandsMark(code, source string) string {
	var currency, page string
	switch code {
	case "JPY", "KRW": // No smaller unit, so no fraction.
		return ".,"
	case "USD", "GBP", "CAD", "AUD", "NZD", "SGD", "HKD":
		currency = ","
	}
	switch pageCountry(source) {
	case "de", "at", "it", "es", "nl", "be", "dk", "pt", "gr":
		page = "."
	case "uk", "ie", "us", "au", "nz":
		page = ","
	}
	if page == "" || page == currency {
		return currency
	}
	if currency == "" {
		return page
	}
	return ""
}

// writtenAmount reads a number without its currency. It refuses a number
// with two possible values.
func writtenAmount(raw, code, source string) (int64, bool) {
	raw = priceMarks.Replace(raw)
	whole := noCents.ReplaceAllString(raw, "")
	fraction := ""
	if at := strings.LastIndexAny(whole, ".,"); at >= 0 && whole == raw {
		head, mark, tail := raw[:at], raw[at:at+1], raw[at+1:]
		switch {
		case len(tail) != 3, head == "0", code == "%" && mark == ".":
			// 1.299.00 has no reading.
			if strings.Contains(head, mark) {
				return 0, false
			}
			whole, fraction = head, "."+tail
		case strings.Contains(head, mark): // 1.299.000
		case !strings.Contains(thousandsMark(code, source), mark):
			return 0, false
		}
	}
	if !groupedDigits.MatchString(whole) {
		return 0, false
	}
	return Measured(strings.NewReplacer(".", "", ",", "", "'", "", " ", "").Replace(whole) + fraction)
}

// PriceEvidence requires a single paired amount and unit and nothing else, so
// a rate, a percentage or a model name is no price. The normalized unit in the
// observation must separately agree with the owner's rule. Never convert.
func PriceEvidence(evidence, unit, source string, amount int64) bool {
	text, code := strings.ToUpper(strings.TrimSpace(evidence)), strings.ToUpper(unit)
	is := func(raw string) bool {
		v, ok := writtenAmount(strings.TrimSpace(raw), code, source)
		return ok && v == amount
	}
	for _, name := range currencyNames(code) {
		raw, ok := strings.CutPrefix(text, name)
		if !ok {
			raw, ok = strings.CutSuffix(text, name)
		}
		if ok && is(raw) {
			return true
		}
	}
	// Swiss shops print 1491.– without a currency.
	return code == "CHF" && noCents.MatchString(text) && slices.Contains([]string{"ch", "li"}, pageCountry(source)) && is(text)
}

type statedPrice struct {
	amount int64
	// The digits may be two numbers, as in "2 300.00 EUR", the amount may be
	// a rate, or "Fr." may be a Friday. Only the owner's own words settle it.
	loose bool
}

// pricesIn finds the amounts in running text that stand next to the currency.
func pricesIn(text, code, source string) []statedPrice {
	text = strings.ToUpper(text)
	letter := func(r rune) bool { return unicode.IsLetter(r) }
	var out []statedPrice
	for _, at := range priceToken.FindAllStringSubmatchIndex(text, -1) {
		start, end := max(at[2], at[4]), max(at[3], at[5])
		end += len(centsDash.FindString(text[end:]))
		v, ok := writtenAmount(text[start:end], code, source)
		left, right := strings.TrimSpace(text[:start]), strings.TrimSpace(text[end:])
		if !ok || strings.HasSuffix(left, "-") || strings.HasPrefix(right, "%") {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		for _, name := range currencyNames(code) {
			rest, ok := strings.CutSuffix(left, name)
			edge, _ := utf8.DecodeLastRuneInString(rest)
			ok = ok && !letter(edge) && !letter(after) // Not the 4 in EUR 4K.
			next := right
			if !ok {
				next, ok = strings.CutPrefix(right, name)
				edge, _ = utf8.DecodeRuneInString(next)
				ok = ok && !letter(edge) && !letter(before) // Not the 5 in XM5 EUR.
			}
			if ok {
				loose := strings.Contains(text[start:end], " ") || strings.HasPrefix(strings.TrimSpace(next), "/") || strings.HasSuffix(name, ".")
				out = append(out, statedPrice{v, loose})
				break
			}
		}
	}
	return out
}

// splitsPrice reports a quote that starts or ends inside a price whose
// thousands are separated by a space, such as 299,00 EUR out of 1 299,00 EUR.
func splitsPrice(before, quote, after string) bool {
	return priceStart.MatchString(quote) && splitFront.MatchString(before) || priceEnd.MatchString(quote) && splitBack.MatchString(after)
}
