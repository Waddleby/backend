package gateway

import (
	"net/mail"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

type mailHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var (
	// A quoted or international address can look like another one.
	lowerAddress = regexp.MustCompile(`^[a-z0-9._%+-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+$`)
	// Gmail repeats the envelope sender in its result, so it must be plain.
	plainPath = regexp.MustCompile(`^<?[A-Za-z0-9._%+=~/#&*!?^{|}$'-]+@[A-Za-z0-9.-]+>?$`)
	// Gmail quotes a harmless value that has a slash or an equals sign.
	quotedValue = regexp.MustCompile(`="([A-Za-z0-9._%+=~/#&*!?^{|}$'@-]*)"`)
	// These subjects, and those of trackers, carry the words of someone else.
	passedOn = regexp.MustCompile(`(?i)^\s*(?:\[|(?:re|aw|antw|sv|vs|ref|rif|r|fwd?|wg|tr|i|rv|enc|doorst)\s*(?:\[\d+\])?\s*:)`)
)

// sameOrganization compares two addresses or hosts.
func sameOrganization(one, two string) bool {
	org := func(v string) string {
		if _, host, ok := strings.Cut(v, "@"); ok {
			v = host
		}
		found, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(v))
		if err != nil {
			return ""
		}
		return found
	}
	a := org(one)
	return a != "" && a == org(two)
}

// ownWords reports whether nothing suggests that the subject, the only text of a
// mail that a check sees, comes from someone else than its sender.
func (m mailHead) ownWords(address string) bool {
	subject := m.values("Subject")
	if len(subject) != 1 || passedOn.MatchString(subject[0]) || len(m.values("List-Id"))+len(m.values("In-Reply-To"))+len(m.values("References")) > 0 {
		return false
	}
	// A platform that passes on messages lets the answer go to someone else.
	return !slices.ContainsFunc(m.values("Reply-To"), func(v string) bool {
		list, err := mail.ParseAddressList(v)
		return err != nil || slices.ContainsFunc(list, func(a *mail.Address) bool { return !sameOrganization(address, a.Address) })
	})
}

// sender returns the From address if Gmail confirmed it, or nothing. DMARC and
// an aligned DKIM signature must both pass. SPF alone proves too little, because
// many senders share one mail service. Everything missing, repeated or unclear
// counts as not confirmed.
func (m mailHead) sender() string {
	from := m.values("From")
	if len(from) != 1 {
		return ""
	}
	if path := m.values("Return-Path"); len(path) == 0 || !plainPath.MatchString(strings.TrimSpace(path[0])) {
		return ""
	}
	parsed, err := mail.ParseAddress(from[0])
	if err != nil {
		return ""
	}
	address := strings.ToLower(parsed.Address)
	if !lowerAddress.MatchString(address) {
		return ""
	}
	// Gmail puts its own result first. A sender can add one that only looks like it.
	var results [][]string
	for i, v := range m.values("Authentication-Results") {
		parts, ok := mailResults(v)
		gmail := ok && len(parts[0]) == 1 && parts[0][0] == "mx.google.com"
		if gmail != (i == 0) || !ok {
			return ""
		}
		if gmail {
			results = parts[1:]
		}
	}
	policies, passed, signed := 0, false, false
	for _, r := range results {
		if len(r) == 0 {
			continue
		}
		value := func(name string) string {
			for _, field := range r[1:] {
				if v, ok := strings.CutPrefix(field, name+"="); ok {
					return v
				}
			}
			return ""
		}
		method, result, _ := strings.Cut(r[0], "=")
		// Gmail writes its verdict last. An earlier one is a sender's text.
		if policies > 0 && (method == "dkim" || method == "arc" || method == "spf") {
			return ""
		}
		switch method {
		case "dmarc":
			policies++
			passed = result == "pass" && sameOrganization(address, value("header.from"))
		case "dkim":
			signed = signed || result == "pass" && (sameOrganization(address, value("header.i")) || sameOrganization(address, value("header.d")))
		}
	}
	if policies != 1 || !passed || !signed {
		return ""
	}
	return address
}

// mailResults splits an Authentication-Results header into its results and
// their fields. Comments can hold the sender's words, so they never count as a
// result. Any other quote or escape could hide where one ends.
func mailResults(v string) (parts [][]string, ok bool) {
	v = quotedValue.ReplaceAllString(v, "=$1")
	if strings.ContainsAny(v, "\"\\") {
		return nil, false
	}
	var plain strings.Builder
	depth := 0
	for _, r := range v {
		switch {
		case r == '(':
			depth++
		case r == ')':
			if depth--; depth < 0 {
				return nil, false
			}
			plain.WriteByte(' ')
		case depth == 0:
			plain.WriteRune(r)
		}
	}
	for part := range strings.SplitSeq(strings.ToLower(plain.String()), ";") {
		parts = append(parts, strings.Fields(part))
	}
	return parts, depth == 0
}
