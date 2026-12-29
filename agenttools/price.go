package agenttools

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/currency"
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
	priceToken = regexp.MustCompile(`([0-9]{1,3}(?:[` + priceSpace + `][0-9]{3})+(?:[.,][0-9]+)?)(?:[^0-9]|$)|([0-9]+(?:[.,'’‘/–−-][0-9]+)*)`)
	centsDash  = regexp.MustCompile(`^[.,](?:--?|[–—−])`)
	splitFront = regexp.MustCompile(`(?:^|[^0-9.,'’/-])[0-9]{1,3}(?: [0-9]{3})* $`)
	priceStart = regexp.MustCompile(`^[0-9]{3}(?:[.,][0-9]+|[.,][-–—−]+)? ?(?:[A-Z]{3}\b|[€$£¥])`)
	priceEnd   = regexp.MustCompile(`(?:\b[A-Z]{3}|[€$£¥]) ?[0-9]{1,3}(?: [0-9]{3})*$`)
	splitBack  = regexp.MustCompile(`^ [0-9]{3}(?:[^0-9]|$)`)
)

// A bare sign belongs to the country of the page. Without one, $ is the US
// dollar and ¥ the yen.
var pageSigns = map[string]string{"ca": "CAD", "au": "AUD", "nz": "NZD", "sg": "SGD", "hk": "HKD", "tw": "TWD", "mx": "MXN", "cl": "CLP", "ar": "ARS", "cn": "CNY"}

func currencyNames(code, source string) []string {
	names := []string{code}
	switch code {
	case "USD":
		names = append(names, "US$")
	case "EUR":
		names = append(names, "€")
	case "GBP":
		names = append(names, "£")
	case "JPY":
		names = append(names, "円")
	case "CAD":
		names = append(names, "CA$", "C$")
	case "AUD":
		names = append(names, "A$")
	case "CHF":
		names = append(names, "FR.", "SFR.")
	}
	local := pageSigns[pageCountry(source)]
	if local == code && code != "CNY" || code == "USD" && (local == "" || local == "CNY") {
		names = append(names, "$")
	}
	if local == code && code == "CNY" || code == "JPY" && local != "CNY" {
		names = append(names, "¥")
	}
	return names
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
// Boston. What is measured, the owner's limit and the country of the page can
// tell. A comma stays a thousand if nothing speaks against it, because reading
// 1,299 as 1.299 is the mistake that would do harm. Not known means refused.
func thousandsMark(mark, code, source string, fraction, limit int64) (thousands, known bool) {
	unit, err := currency.ParseISO(code)
	if err != nil {
		return false, mark == "." || code == "%"
	}
	scale, _ := currency.Standard.Rounding(unit)
	english := slices.Contains([]string{"USD", "GBP", "CAD", "AUD", "NZD", "SGD", "HKD"}, code)
	page := ""
	switch pageCountry(source) {
	case "de", "at", "it", "es", "nl", "be", "dk", "pt", "gr":
		page = "."
	case "uk", "ie", "us", "au", "nz":
		page = ","
	}
	switch {
	case scale == 3:
		return false, mark == "."
	case mark == "," && page != "." && (english || scale == 0):
		return true, true
	// Only for a small unit price such as fuel, under 100 and near the limit.
	// A flat for 249.000 is not 249.
	case limit > 0 && limit < 100*10000 && fraction <= 5*limit && limit <= 5*fraction:
		return false, true
	case scale == 0:
		return true, true
	case english:
		return false, false
	case page != "":
		return true, mark == page
	}
	return true, mark == ","
}

// writtenAmount reads a number without its currency. It refuses a number
// with two possible values.
func writtenAmount(raw, code, source string, limit int64) (int64, bool) {
	raw = priceMarks.Replace(raw)
	value := func(whole, fraction string) (int64, bool) {
		if !groupedDigits.MatchString(whole) {
			return 0, false
		}
		return Measured(strings.NewReplacer(".", "", ",", "", "'", "", " ", "").Replace(whole) + fraction)
	}
	whole := noCents.ReplaceAllString(raw, "")
	at := strings.LastIndexAny(whole, ".,")
	if at < 0 || whole != raw {
		return value(whole, "")
	}
	head, mark, tail := raw[:at], raw[at:at+1], raw[at+1:]
	if strings.Contains(head, mark) { // 1.299.000, but never 1.299.00
		return value(raw, "")
	}
	fraction, ok := value(head, "."+tail)
	if len(tail) != 3 || head == "0" || strings.ContainsAny(head, ".,' ") {
		return fraction, ok
	}
	thousands, known := thousandsMark(mark, code, source, fraction, limit)
	if known && thousands {
		return value(raw, "")
	}
	return fraction, ok && known
}

// PriceEvidence requires a single paired amount and unit and nothing else, so
// a rate, a percentage or a model name is no price. The normalized unit in the
// observation must separately agree with the owner's rule. Never convert. The
// limit is what the owner compares with, or zero.
func PriceEvidence(evidence, unit, source string, amount, limit int64) bool {
	text, code := strings.ToUpper(strings.TrimSpace(evidence)), strings.ToUpper(unit)
	is := func(raw string) bool {
		v, ok := writtenAmount(strings.TrimSpace(raw), code, source, limit)
		return ok && v == amount
	}
	for _, name := range currencyNames(code, source) {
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
	// The words around it allow another reading: two numbers, a rate, a
	// quantity after it, another country's dollar or "Fr." for Friday. Only
	// the owner's own words settle it.
	loose bool
}

var (
	minusBefore = regexp.MustCompile(`(?:−\s*|\bMINUS\s*|(?:^|[^0-9\s])[-–]|\s[-–])$`)
	rangeBefore = regexp.MustCompile(`[0-9](?:[.,][-–—−]+)?\s*(?:[A-Z]{3}|[€$£¥])?\s*(?:[-–—−]|\s(?:BIS|TO|À|A))\s*$`)
	rateAfter   = regexp.MustCompile(`^\s*(?:/|(?:PRO|PER|PAR|AL|JE|MTL|MONTHLY|A (?:DAY|NIGHT|WEEK|MONTH|YEAR))\b|MONATLICH|MENSUEL|MENSIL)`)
	// A range or a multiple.
	moreAfter  = regexp.MustCompile(`^\s*(?:(?:[-–—−]|(?:BIS|TO|À|A)\s)\s*(?:[A-Z]{3}|[€$£¥])?\s*[0-9]|(?:MIO|MRD|TSD)\b|MILLI|MILION|BILLION|TAUSEND|THOUSAND)`)
	numberNext = regexp.MustCompile(`^\s*[0-9]`)
	// The 900 in "iPhone 15 CHF 900", but not the 2 in "190 CHF 2 nights".
	priceNext  = regexp.MustCompile(`^\s*[0-9][0-9.,'’–\s-]*(?:$|[^0-9.,'’–\s\pL-])`)
	codeAfter  = regexp.MustCompile(`^\s*([A-Z]{3})(?:\s*[^A-Z0-9\s]|\s+[^0-9\s]|\s*$)`)
	codeBefore = regexp.MustCompile(`(?:^|[^A-Z0-9\s]\s*|[^0-9\s]\s+)([A-Z]{3})\s*$`)
)

// otherCurrency reports a second currency code beside a bare sign, as in $20 AUD.
func otherCurrency(code string, m []string) bool {
	if m == nil || m[1] == code {
		return false
	}
	_, err := currency.ParseISO(m[1])
	return err == nil
}

// pricesIn finds the amounts in running text that stand next to the currency.
// A model number, a refund, a range and a multiple such as a million are none.
func pricesIn(text, code, source string) []statedPrice {
	text = strings.ToUpper(text)
	letter := func(r rune) bool { return unicode.IsLetter(r) }
	var out []statedPrice
	for _, at := range priceToken.FindAllStringSubmatchIndex(text, -1) {
		start, end := max(at[2], at[4]), max(at[3], at[5])
		end += len(centsDash.FindString(text[end:]))
		v, ok := writtenAmount(text[start:end], code, source, 0)
		left, right := strings.TrimSpace(text[:start]), strings.TrimSpace(text[end:])
		if !ok || strings.HasSuffix(left, "-") || strings.HasPrefix(right, "%") {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		for _, name := range currencyNames(code, source) {
			// What stands on both sides of the amount and its currency.
			front, back := text[:start], text[end:]
			rest, ok := strings.CutSuffix(left, name)
			edge, _ := utf8.DecodeLastRuneInString(rest)
			ok = ok && !letter(edge) && !letter(after) // Not the 4 in EUR 4K.
			follows := false
			if ok {
				front = rest
			} else {
				rest, ok = strings.CutPrefix(right, name)
				edge, _ = utf8.DecodeRuneInString(rest)
				ok = ok && !letter(edge) && !letter(before) // Not the 5 in XM5 EUR.
				back, follows = rest, numberNext.MatchString(rest)
			}
			sign := !letter([]rune(name)[0])
			if !ok || sign && (otherCurrency(code, codeAfter.FindStringSubmatch(back)) || otherCurrency(code, codeBefore.FindStringSubmatch(front))) {
				continue
			}
			if follows && priceNext.MatchString(back) || minusBefore.MatchString(front) || rangeBefore.MatchString(front) || moreAfter.MatchString(back) {
				break
			}
			loose := follows || strings.Contains(text[start:end], " ") || name == "$" || name == "¥" || strings.HasSuffix(name, ".") || rateAfter.MatchString(back)
			out = append(out, statedPrice{v, loose})
			break
		}
	}
	return out
}

// splitsPrice reports a quote that starts or ends inside a price whose
// thousands are separated by a space, such as 299,00 EUR out of 1 299,00 EUR.
func splitsPrice(before, quote, after string) bool {
	return priceStart.MatchString(quote) && splitFront.MatchString(before) || priceEnd.MatchString(quote) && splitBack.MatchString(after)
}
