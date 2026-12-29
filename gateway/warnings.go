package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/turn"
)

// A warning says what is unusual about a request that reaches other people.
// Fixed rules find it, never a model. It informs and blocks nothing, so a rule
// belongs here only if it rarely fires on ordinary work.
const (
	warnRecipient = "recipient"
	warnLookalike = "lookalike"
	warnMany      = "many"
	warnSensitive = "sensitive"
	warnElsewhere = "elsewhere"
)

// manyGuests is more than a usual meeting.
const manyGuests = 10

// warn runs before the owner sees the request. A lookup that fails says
// nothing, because "could not check" on every card would soon be ignored.
// Caller must not hold c.mu.
func (c *Service) warn(ctx context.Context, t target, r rule, q turn.ToolQuery, seen *sighting, elsewhere bool) []integration.PromptWarning {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var args map[string]any
	if r.Read && t.read(r.Tool) || json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return nil
	}
	text, to, guests := outgoing(t.Service, q.Tool, args, seen)
	var out []integration.PromptWarning
	add := func(code, text string) { out = append(out, integration.PromptWarning{Code: code, Text: text}) }
	if len(to) > 0 {
		// Look-alikes first. They matter most.
		var odd, unknown []integration.PromptWarning
		for _, w := range c.strangers(ctx, t, to, seen) {
			if w.Code == warnLookalike {
				odd = append(odd, w)
			} else {
				unknown = append(unknown, w)
			}
		}
		if out = append(out, odd...); len(unknown) == 1 {
			out = append(out, unknown[0])
		} else if len(unknown) > 1 {
			add(warnRecipient, "You have never written to "+strconv.Itoa(len(unknown))+" of these addresses.")
		}
	}
	if found := sensitive(text); len(found) > 0 {
		add(warnSensitive, "The text contains what looks like "+joined(found)+".")
	}
	if text != "" && elsewhere {
		add(warnElsewhere, "The text repeats a number or an address that Pip read somewhere else, not in this conversation.")
	}
	if guests > manyGuests {
		add(warnMany, strconv.Itoa(guests)+" people get a message about this.")
	}
	return out[:min(len(out), 3)]
}

// outgoing is what others get to read, who gets it for the first time, and how
// many are told. A draft or a private file reaches nobody.
func outgoing(service, tool string, args map[string]any, seen *sighting) (text string, to []string, guests int) {
	str := func(key string) string { v, _ := args[key].(string); return v }
	if seen != nil {
		guests = seen.guests
	}
	switch service + "/" + tool {
	case "gmail/send_message", "gmail/reply":
		return str("subject") + "\n" + str("body"), []string{str("to")}, 1
	case "slack/slack_send_message", "discord/send_message":
		return str("text"), nil, 0
	case "drive/share_file":
		return "", []string{str("emailAddress")}, 1
	case "drive/add_comment_reply":
		return str("replyContent"), nil, 0
	case "calendar/create_event":
		people, _ := args["attendeeEmails"].([]any)
		for _, v := range people {
			if s, ok := v.(string); ok {
				to = append(to, s)
			}
		}
		if len(to) == 0 {
			return "", nil, 0
		}
		return str("summary") + "\n" + str("location") + "\n" + str("description"), to, len(to)
	case "calendar/update_event":
		if guests == 0 {
			return "", nil, 0
		}
		return str("summary") + "\n" + str("location") + "\n" + str("description"), nil, guests
	case "calendar/delete_event":
		return "", nil, guests
	case "calendar/respond_to_event":
		return str("comment"), nil, 0
	case "calendar/" + proposeTime:
		return str("message"), nil, 0
	}
	if service == "github" || service == "linear" || service == "notion" {
		var all strings.Builder
		collect(&all, args)
		return all.String(), nil, 0
	}
	return "", nil, 0
}

func collect(out *strings.Builder, v any) {
	switch v := v.(type) {
	case string:
		out.WriteString(v + "\n")
	case []any:
		for _, x := range v {
			collect(out, x)
		}
	case map[string]any:
		for _, x := range v {
			collect(out, x)
		}
	}
}

func joined(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// plainAddress can go into a Gmail search without changing its meaning.
var plainAddress = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$`)

// Anyone can have an address at these. The domain says nothing about a person.
var publicMail = strings.Fields(`gmail.com googlemail.com outlook.com hotmail.com live.com icloud.com me.com yahoo.com
 proton.me protonmail.com gmx.ch gmx.de gmx.net web.de bluewin.ch hispeed.ch sunrise.ch aol.com`)

// strangers warns about addresses the owner never wrote to. The mailbox of
// the same account knows. People in the conversation are no strangers.
func (c *Service) strangers(ctx context.Context, t target, to []string, seen *sighting) []integration.PromptWarning {
	box, bp, own := c.sentMail(t)
	if box.ID == "" {
		return nil
	}
	token, err := c.accountToken(ctx, box)
	if err != nil {
		return nil
	}
	g := googleReader{token: token, current: func() bool { return ctx.Err() == nil && c.current(box, bp.Rev) }}
	known := slices.Clone(own)
	if seen != nil {
		known = append(known, seen.people...)
	}
	recent := sync.OnceValue(func() []string { return append(known, g.recipients(ctx)...) })
	found := make([]integration.PromptWarning, len(to))
	group, sub := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, address := range to {
		if slices.ContainsFunc(known, func(k string) bool { return strings.EqualFold(k, address) }) {
			continue
		}
		group.Go(func() error {
			_, domain, _ := strings.CutLast(strings.ToLower(address), "@")
			plain := plainAddress.MatchString(address)
			if plain {
				if wrote, err := g.wroteTo(sub, address); err != nil || wrote {
					return nil //nolint:nilerr // A failed lookup is no finding.
				}
			}
			if like := lookalike(address, recent()); like != "" {
				found[i] = integration.PromptWarning{Code: warnLookalike, Text: address + " is almost the same as " + like + ", but not the same address. You have never written to it."}
				return nil
			}
			text := "You have never written to " + address
			if plain && !slices.Contains(publicMail, domain) {
				if wrote, err := g.wroteTo(sub, domain); err == nil && !wrote {
					text += " or to anyone else at " + domain
				}
			}
			found[i] = integration.PromptWarning{Code: warnRecipient, Text: text + "."}
			return nil
		})
	}
	_ = group.Wait()
	return slices.DeleteFunc(found, func(w integration.PromptWarning) bool { return w.Code == "" })
}

// sentMail is the mailbox that belongs to an account, if Pip may search it,
// and every address of the owner.
func (c *Service) sentMail(t target) (target, policy, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	targets, err := c.targets()
	if err != nil {
		return target{}, policy{}, nil
	}
	var own []string
	for _, a := range c.addresses {
		if a.value != "" {
			own = append(own, a.value)
		}
	}
	mine := c.addresses[t.Entry.GrantID].value
	var box target
	var bp policy
	for _, x := range targets {
		if x.Service != "gmail" || t.Service == "gmail" && x.ID != t.ID || t.Service != "gmail" && (mine == "" || !strings.EqualFold(c.addresses[x.Entry.GrantID].value, mine)) {
			continue
		}
		xp, err := c.policy(x)
		if look, _ := readableBy(x, xp, "search_threads"); err == nil && look {
			box, bp = x, xp
		}
	}
	return box, bp, own
}

func (g googleReader) wroteTo(ctx context.Context, whom string) (bool, error) {
	var page struct {
		Messages []gmailRef `json:"messages"`
	}
	err := g.get(ctx, "messages", url.Values{"q": {"in:sent {to:" + whom + " cc:" + whom + " bcc:" + whom + "}"}, "maxResults": {"1"}, "fields": {"messages(id)"}}, &page)
	return len(page.Messages) > 0, err
}

// recipients are the people of the last sent mails. Only an unknown address is
// compared with them, so this is rarely read.
func (g googleReader) recipients(ctx context.Context) []string {
	var page struct {
		Messages []gmailRef `json:"messages"`
	}
	if g.get(ctx, "messages", url.Values{"labelIds": {"SENT"}, "maxResults": {"25"}, "fields": {"messages(id)"}}, &page) != nil {
		return nil
	}
	rows := make([][]string, len(page.Messages))
	group, sub := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for i, m := range page.Messages {
		group.Go(func() error {
			var one apiMail
			if gmailMessageID.MatchString(m.ID) && g.get(sub, "messages/"+m.ID, url.Values{"format": {"metadata"}, "metadataHeaders": {"To", "Cc"}, "fields": {"payload(headers)"}}, &one) == nil {
				rows[i] = one.people()
			}
			return nil
		})
	}
	_ = group.Wait()
	return slices.Concat(rows...)
}

// people are all addresses in the headers of a mail.
func (m apiMail) people() []string {
	var out []string
	for _, h := range m.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "from", "to", "cc", "reply-to":
			list, _ := mail.ParseAddressList(h.Value)
			for _, a := range list {
				out = append(out, a.Address)
			}
		}
	}
	return out
}

// lookalike finds a known address that a reader would take for this one.
func lookalike(address string, known []string) string {
	name, domain := splitAddress(address)
	for _, k := range known {
		n, d := splitAddress(k)
		switch {
		case n == name && d == domain || d == "":
		case d == domain:
			if near5(name, n) {
				return k
			}
		case resembles(domain, d):
			return k
		}
	}
	for _, d := range publicMail {
		if domain != d && !slices.Contains(publicMail, domain) && resembles(domain, d) {
			return d
		}
	}
	return ""
}

func splitAddress(address string) (name, domain string) {
	name, domain, _ = strings.CutLast(address, "@")
	domain = strings.ToLower(domain)
	if shown, err := idna.ToUnicode(domain); err == nil {
		domain = shown
	}
	return strings.ToLower(name), domain
}

// resembles compares two domains. The same name with another ending counts,
// and so does the known domain in front of a foreign one.
func resembles(a, b string) bool {
	if a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a) {
		return false
	}
	an, _, _ := strings.Cut(a, ".")
	bn, _, _ := strings.Cut(b, ".")
	if strings.HasPrefix(a, b+".") || shape(a) == shape(b) {
		return true
	}
	// Short names such as sbb and abb differ by one letter for good reasons.
	return min(len(an), len(bn)) >= 5 && (an == bn && strings.Count(a, ".") == strings.Count(b, ".") || near5(a, b))
}

// near5 is true for the same shape, or for one typing mistake in at least
// five characters. Shorter names differ by one character too often. A
// different number is another person, not a mistake.
func near5(a, b string) bool {
	if shape(a) == shape(b) {
		return true
	}
	x, y := []rune(a), []rune(b)
	if min(len(x), len(y)) < 5 || len(x)-len(y) > 1 || len(y)-len(x) > 1 {
		return false
	}
	i := 0
	for i < len(x) && i < len(y) && x[i] == y[i] {
		i++
	}
	x, y = x[i:], y[i:]
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	if slices.ContainsFunc(append(slices.Clone(x), y...), unicode.IsDigit) {
		return false
	}
	return len(x) <= 1 && len(y) <= 1 || len(x) == 2 && len(y) == 2 && x[0] == y[1] && x[1] == y[0]
}

// shape replaces what looks the same in most fonts.
var shape = strings.NewReplacer("rn", "m", "vv", "w", "0", "o", "1", "l", "i", "l", "ı", "l", "|", "l",
	"а", "a", "е", "e", "о", "o", "р", "p", "с", "c", "у", "y", "х", "x", "і", "l", "ѕ", "s", "ԁ", "d", "ո", "n", "ο", "o", "ν", "v", "α", "a").Replace

var (
	secretWord  = regexp.MustCompile(`(?i)\b(?:password|passwort|passphrase|passcode|kennwort|mot de passe|contraseña|pwd|pin(?:[- ]?code)?)["”»]?(?:\s+(?:is|ist|lautet|est|es)\b\s*:?|\s*[:=])\s*["“«„]?([^\s"“”«»]{4,64})`)
	secretToken = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abeprs]-[A-Za-z0-9-]{20,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35}|glpat-[A-Za-z0-9_-]{20,}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.)`)
	bankNumber  = regexp.MustCompile(`\b[A-Z]{2}[0-9]{2}(?:[ \x{00a0}]?[A-Z0-9]){11,30}\b`)
	cardNumber  = regexp.MustCompile(`\b(?:4[0-9]|5[1-5]|2[2-7]|3[47]|6[05])(?:[ -]?[0-9]){13,14}\b`)
	swissNumber = regexp.MustCompile(`\b756[. ]?[0-9]{4}[. ]?[0-9]{4}[. ]?[0-9]{2}\b`)
	usNumber    = regexp.MustCompile(`\b[0-8][0-9]{2}-[0-9]{2}-[0-9]{4}\b`)
	idDocument  = regexp.MustCompile(`(?i:\b(?:passport|reisepass|personalausweis|identity card|identitätskarte|id card|passeport)\b)\P{Nd}{0,24}?\b[A-Z]{0,3}[0-9]{6,9}\b`)
)

// sensitive names the kinds of secrets in a text, never the secrets. Numbers
// count only with a valid checksum or right next to a word that names them.
func sensitive(text string) []string {
	var out []string
	add := func(kind string, found bool) {
		if found && !slices.Contains(out, kind) {
			out = append(out, kind)
		}
	}
	for _, m := range secretWord.FindAllStringSubmatch(text, -1) {
		add("a password", strings.ContainsFunc(m[1], func(r rune) bool { return unicode.IsDigit(r) }))
	}
	add("an access key", secretToken.MatchString(text))
	_, codes := redactText(text, false, false, false)
	add("a login code", bestCode(codes) != "")
	add("a bank account number", slices.ContainsFunc(bankNumber.FindAllString(text, -1), validIBAN))
	add("a card number", slices.ContainsFunc(cardNumber.FindAllString(text, -1), validCard))
	add("an identity number", idDocument.MatchString(text) || usNumber.MatchString(text) ||
		slices.ContainsFunc(swissNumber.FindAllString(text, -1), func(s string) bool { return validEAN(digitsOf(s)) }))
	return out
}

func digitsOf(s string) string {
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, s)
}

func validIBAN(s string) bool {
	s = strings.NewReplacer(" ", "", "\u00a0", "").Replace(s)
	// The expression can run into the next word, so shorter ends count too.
	for n := len(s); n >= 15; n-- {
		rest := 0
		for _, r := range s[4:n] + s[:4] {
			if r >= 'A' {
				rest = (rest*100 + int(r-'A') + 10) % 97
			} else {
				rest = (rest*10 + int(r-'0')) % 97
			}
		}
		if rest == 1 && n == cmp.Or(ibanLength[s[:2]], len(s)) {
			return true
		}
	}
	return false
}

var ibanLength = map[string]int{"CH": 21, "LI": 21, "DE": 22, "AT": 20, "FR": 27, "IT": 27, "GB": 22, "NL": 18, "BE": 16, "ES": 24, "LU": 20, "PT": 25, "PL": 28, "SE": 24, "DK": 18, "NO": 15, "FI": 18, "IE": 22}

func validCard(s string) bool {
	d := digitsOf(s)
	sum := 0
	for i := range len(d) {
		n := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}

// validEAN verifies the check digit of a Swiss insurance number.
func validEAN(d string) bool {
	sum := 0
	for i := range len(d) {
		n := int(d[i] - '0')
		if i%2 == 0 {
			sum += n
		} else {
			sum += n * 3
		}
	}
	return len(d) == 13 && sum%10 == 0
}
