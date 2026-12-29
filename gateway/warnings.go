package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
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
	warnEarlier   = "earlier"
)

// manyGuests is more than a usual meeting.
const manyGuests = 10

// warn runs before the owner sees the request. It says when a mailbox did not
// answer, but not when there is none to ask, because a line on every card would
// soon be ignored. Caller must not hold c.mu.
func (c *Service) warn(ctx context.Context, t target, r rule, q turn.ToolQuery, seen *sighting, elsewhere bool) []integration.PromptWarning {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var args map[string]any
	if r.Read && t.read(r.Tool) || json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return nil
	}
	text, to, guests := outgoing(t.Service, q.Tool, args, seen)
	// One line for each rule, so that none pushes out another. The most serious
	// one comes first, because a list shows only that.
	var out []integration.PromptWarning
	add := func(code, text string) {
		if text != "" {
			out = append(out, integration.PromptWarning{Code: code, Text: text})
		}
	}
	var odd, unknown string
	if len(to) > 0 {
		found, compared := c.strangers(ctx, t, to, seen)
		odd, unknown = addressed(found)
		if !compared {
			unknown = strings.TrimSpace(unknown + " Not every address could be compared with the ones you know.")
		}
	}
	add(warnLookalike, odd)
	if found := sensitive(text); len(found) > 0 {
		add(warnSensitive, "The text contains what looks like "+joined(found)+".")
	}
	if text != "" && elsewhere {
		add(warnElsewhere, "The text repeats a number or an address that Pip read somewhere else, not in this conversation.")
	}
	add(warnRecipient, unknown)
	if guests > manyGuests {
		add(warnMany, strconv.Itoa(guests)+" people get a message about this.")
	}
	return out
}

// stranger is an address the owner never wrote to. Like is the known address it
// could be taken for. Domain is set if nobody there got mail from the owner.
// Nothing is known about an unchecked one.
type stranger struct {
	address, like, domain string
	unchecked             bool
}

// addressed puts all look-alikes into one line and all other strangers into
// another, which also names those that could not be checked.
func addressed(found []stranger) (odd, unknown string) {
	var alike, others, unchecked []string
	for _, s := range found {
		s.address, s.like, s.domain = short(s.address), short(s.like), short(s.domain)
		if s.unchecked {
			unchecked = append(unchecked, s.address)
			continue
		}
		if s.like != "" {
			odd = s.address + " is almost the same as " + s.like + ", but not the same address. You have never written to it."
			alike = append(alike, s.address+" (not "+s.like+")")
			continue
		}
		unknown = "You have never written to " + s.address
		if s.domain != "" {
			unknown += " or to anyone else at " + s.domain
		}
		unknown += "."
		others = append(others, s.address)
	}
	if len(alike) > 1 {
		odd = strconv.Itoa(len(alike)) + " addresses are almost the same as known ones: " + named(alike) + ". You have never written to them."
	}
	if len(others) > 1 {
		unknown = "You have never written to " + named(others) + "."
	}
	if len(unchecked) > 0 {
		unknown = strings.TrimSpace(unknown + " Could not check whether you know " + named(unchecked) + ".")
	}
	return odd, unknown
}

// short keeps the start of an address and the end of its domain, which says who
// gets the mail. The fields of the card show all of it.
func short(address string) string {
	const most = 60
	r := []rune(address)
	if len(r) <= most {
		return address
	}
	return string(r[:most/2-1]) + "…" + string(r[len(r)-most/2:])
}

// named shortens a list of more than four to three and a count.
func named(words []string) string {
	if len(words) > 4 {
		words = append(slices.Clone(words[:3]), strconv.Itoa(len(words)-3)+" more")
	}
	return joined(words)
}

// unusual is what the card shows: what was found when Pip asked, and whether
// something it asked for before did not happen. A mail could say that it did.
// The gateway knows only the order, so it states only that. Caller holds c.mu.
func (c *Service) unusual(v *review) []integration.PromptWarning {
	if !v.sends() || v.origin == "" {
		return v.Warnings
	}
	var last *review
	for _, o := range c.reviews {
		missed := slices.Contains([]string{"expired", "changed", "denied", "unconfirmed"}, o.State) && o.Progress != "withdrawn" && o.Progress != "repeated"
		if missed && o.origin == v.origin && o.order().Before(v.order()) && (last == nil || last.order().Before(o.order())) {
			last = o
		}
	}
	if last == nil {
		return v.Warnings
	}
	end := "It was not done."
	if last.State == "unconfirmed" || last.Progress == "uncertain" {
		end = "It could not be confirmed."
	}
	// It comes last, below what the rules found.
	return slices.Concat(v.Warnings, []integration.PromptWarning{{Code: warnEarlier, Text: "Pip asked for “" + last.Card.Title + "” before this. " + end}})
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
			if s, ok := v.(string); ok && !slices.ContainsFunc(to, func(k string) bool { return strings.EqualFold(k, s) }) {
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

// strangers finds the addresses the owner never wrote to. The mailbox of
// the same account knows. Someone who takes part in the conversation is no
// stranger, but can still pretend to be someone else. Not compared means that
// one of them can be a look-alike without saying so.
func (c *Service) strangers(ctx context.Context, t target, to []string, seen *sighting) (found []stranger, compared bool) {
	if t.Service != "gmail" {
		c.learnAddresses(ctx, t)
	}
	box, bp, own, unsure := c.sentMail(t)
	if box.ID == "" && !unsure {
		return nil, true
	}
	has := func(list []string, address string) bool {
		return slices.ContainsFunc(list, func(k string) bool { return strings.EqualFold(k, address) })
	}
	to = slices.DeleteFunc(slices.Clone(to), func(address string) bool { return address == "" || has(own, address) })
	token, err := "", errDenied
	if box.ID != "" {
		token, err = c.accountToken(ctx, box)
	}
	if err != nil {
		for _, address := range to {
			found = append(found, stranger{address: address, unchecked: true})
		}
		return found, true
	}
	g := googleReader{token: token, current: func() bool { return ctx.Err() == nil && c.current(box, bp.Rev) }}
	var plain, names, fresh []string
	for _, address := range to {
		if plainAddress.MatchString(address) {
			plain = append(plain, address)
		}
	}
	wrote, failed := g.wroteToEach(ctx, plain)
	for _, address := range to {
		if slices.Contains(wrote, address) || slices.Contains(failed, address) {
			continue
		}
		fresh = append(fresh, address)
		if name, _ := splitAddress(address); plainAddress.MatchString(name+"@x") && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	known, compared := own, true
	if len(fresh) > 0 {
		var more []string
		more, compared = g.correspondents(ctx, names)
		known = slices.Concat(own, more)
	}
	var here []string
	if seen != nil {
		here = seen.people
		compared = compared && (len(fresh) == 0 || !seen.unread)
	}
	for _, address := range to {
		if slices.Contains(failed, address) {
			found = append(found, stranger{address: address, unchecked: true})
			continue
		}
		if !slices.Contains(fresh, address) {
			continue
		}
		_, domain := splitAddress(address)
		others := slices.Clone(known)
		for _, k := range here {
			// Colleagues in one conversation often have similar names.
			if _, other := splitAddress(k); other != domain {
				others = append(others, k)
			}
		}
		if like := lookalike(address, others); like != "" || !has(here, address) {
			found = append(found, stranger{address: address, like: like})
		}
	}
	unlike := func(s stranger) bool { return s.like == "" && !s.unchecked }
	first := slices.IndexFunc(found, unlike)
	if first < 0 {
		return found, compared
	}
	// Only the line about a single one has room for the domain.
	if one := found[first].address; slices.Contains(plain, one) && !slices.ContainsFunc(found[first+1:], unlike) {
		if _, domain := splitAddress(one); !slices.Contains(publicMail, domain) {
			if wrote, err := g.wroteTo(ctx, domain); err == nil && !wrote {
				found[first].domain = domain
			}
		}
	}
	return found, compared
}

// learnAddresses finds out now which mailbox belongs to an account. After a
// restart, or without scheduled checks, nothing else has.
func (c *Service) learnAddresses(ctx context.Context, t target) {
	var group sync.WaitGroup
	c.mu.Lock()
	targets, _ := c.targets()
	for _, x := range targets {
		if x.ID != t.ID && x.Service != "gmail" || c.addresses[x.Entry.GrantID].value != "" {
			continue
		}
		p, err := c.policy(x)
		if look, _ := readableBy(x, p, "search_threads"); err != nil || x.ID != t.ID && !look {
			continue
		}
		// The hour between two attempts is for scheduled checks, not for this.
		delete(c.addresses, x.Entry.GrantID)
		group.Go(func() { c.learnAddress(ctx, x, p) })
	}
	c.mu.Unlock()
	group.Wait()
}

// sentMail is the mailbox that belongs to an account, if Pip may search it,
// and every address of the owner. Unsure means that none was found because a
// lookup failed, so there may be one.
func (c *Service) sentMail(t target) (box target, bp policy, own []string, unsure bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	targets, err := c.targets()
	if err != nil {
		return target{}, policy{}, nil, true
	}
	for _, a := range c.addresses {
		if a.value != "" {
			own = append(own, a.value)
		}
	}
	mine := c.addresses[t.Entry.GrantID].value
	for _, x := range targets {
		if x.Service != "gmail" || t.Service == "gmail" && x.ID != t.ID {
			continue
		}
		xp, err := c.policy(x)
		if look, _ := readableBy(x, xp, "search_threads"); err == nil && !look {
			continue
		}
		its := c.addresses[x.Entry.GrantID].value
		switch {
		case err != nil || t.Service != "gmail" && (mine == "" || its == ""):
			unsure = true
		case t.Service == "gmail" || strings.EqualFold(its, mine):
			box, bp = x, xp
		}
	}
	return box, bp, own, unsure
}

// sentTo is the Gmail search for mail to any of these. Each must be plain.
func sentTo(whom ...string) string {
	var q strings.Builder
	for _, w := range whom {
		q.WriteString(" to:" + w + " cc:" + w + " bcc:" + w)
	}
	return "in:sent {" + strings.TrimSpace(q.String()) + "}"
}

func (g googleReader) wroteTo(ctx context.Context, whom ...string) (bool, error) {
	var page struct {
		Messages []gmailRef `json:"messages"`
	}
	err := g.get(ctx, "messages", url.Values{"q": {sentTo(whom...)}, "maxResults": {"1"}, "fields": {"messages(id)"}}, &page)
	return len(page.Messages) > 0, err
}

// wroteToEach asks about five at once, because often the owner wrote to none
// of them. Only otherwise it asks about each.
func (g googleReader) wroteToEach(ctx context.Context, whom []string) (wrote, failed []string) {
	var mu sync.Mutex
	var group errgroup.Group
	group.SetLimit(4)
	for five := range slices.Chunk(whom, 5) {
		group.Go(func() error {
			some, err := g.wroteTo(ctx, five...)
			for _, w := range five {
				one, e := some, err
				if some && len(five) > 1 {
					one, e = g.wroteTo(ctx, w)
				}
				mu.Lock()
				if e != nil {
					failed = append(failed, w)
				} else if one {
					wrote = append(wrote, w)
				}
				mu.Unlock()
			}
			return nil
		})
	}
	_ = group.Wait()
	return wrote, failed
}

// correspondents are people the owner wrote to lately, and before that to someone
// with one of these names. Not all means that a lookup failed.
func (g googleReader) correspondents(ctx context.Context, names []string) (out []string, all bool) {
	hits, failed := g.wroteToEach(ctx, names)
	// Gmail limits the requests of one second, so many names get fewer mails each.
	each := max(3, 10/max(1, len(hits)))
	rows, errs := make([][]string, len(hits)+1), make([]error, len(hits)+1)
	var group errgroup.Group
	group.SetLimit(4)
	group.Go(func() error {
		rows[0], errs[0] = g.recipients(ctx, url.Values{"labelIds": {"SENT"}}, 25)
		return nil
	})
	for i, name := range hits {
		group.Go(func() error {
			rows[i+1], errs[i+1] = g.recipients(ctx, url.Values{"q": {sentTo(name)}}, each)
			return nil
		})
	}
	_ = group.Wait()
	return slices.Concat(rows...), len(failed) == 0 && errors.Join(errs...) == nil
}

// recipients are the people of at most this many sent mails. Only an address the owner never
// wrote to is compared with them, so this is rarely read.
func (g googleReader) recipients(ctx context.Context, params url.Values, most int) ([]string, error) {
	var page struct {
		Messages []gmailRef `json:"messages"`
	}
	params.Set("fields", "messages(id)")
	params.Set("maxResults", strconv.Itoa(most))
	if err := g.get(ctx, "messages", params, &page); err != nil {
		return nil, err
	}
	page.Messages = page.Messages[:min(len(page.Messages), most)]
	rows, errs := make([][]string, len(page.Messages)), make([]error, len(page.Messages))
	var group errgroup.Group
	group.SetLimit(8)
	for i, m := range page.Messages {
		if !gmailMessageID.MatchString(m.ID) {
			continue
		}
		group.Go(func() error {
			var one apiMail
			err := g.get(ctx, "messages/"+m.ID, url.Values{"format": {"metadata"}, "metadataHeaders": {"To", "Cc"}, "fields": {"payload(headers)"}}, &one)
			var all bool
			if rows[i], all = one.people(); err == nil && !all {
				err = errUnreadable
			}
			errs[i] = err
			return nil
		})
	}
	_ = group.Wait()
	return slices.Concat(rows...), errors.Join(errs...)
}

var errUnreadable = errors.New("unreadable address header")

// addressList needs only the addresses, so a name in a character set that Go
// does not know is no reason to give up on them.
var addressList = mail.AddressParser{WordDecoder: &mime.WordDecoder{CharsetReader: func(_ string, in io.Reader) (io.Reader, error) { return in, nil }}}

// people are the addresses in the headers of a mail. A quoted name can hold
// whole sentences, and a warning names these addresses, so it is left out. Not
// all means that a header could not be read.
func (m apiMail) people() (out []string, all bool) {
	all = true
	for _, h := range m.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "from", "to", "cc", "reply-to":
			list, err := addressList.ParseList(h.Value)
			if err != nil && strings.TrimSpace(h.Value) != "" {
				all = false
			}
			for _, a := range list {
				if mailAddress(a.Address) {
					out = append(out, a.Address)
				}
			}
		}
	}
	return out, all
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
	return min(len(an), len(bn)) >= 5 && (shape(an) == shape(bn) && strings.Count(a, ".") == strings.Count(b, ".") || near5(a, b))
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
	secretWord = regexp.MustCompile(`(?i)\b(?:password|passwort|passphrase|passcode|kennwort|mot de passe|contraseña|pwd|pw|pin(?:[- ]?code)?)["”»]?(?:\s+(?:is|ist|lautet|est|es)\b\s*:?|\s*[:=])\s*["“«„]?([^\s"“”«»]{4,64})`)
	// A PIN needs no other word before its digits.
	pinNumber   = regexp.MustCompile(`\b(?:PIN|Pin)(?:[- ]?[Cc]ode)?\s+[0-9]{4,8}\b`)
	secretToken = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abeprs]-[A-Za-z0-9-]{20,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35}|glpat-[A-Za-z0-9_-]{20,}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.)`)
	bankNumber  = regexp.MustCompile(`(?i)\b[a-z]{2}[0-9]{2}(?:[ .\x{00a0}\x{202f}-]?[a-z0-9]){11,30}\b`)
	cardNumber  = regexp.MustCompile(`\b(?:4[0-9]|5[1-5]|2[2-7]|3[47]|6[05])(?:[ .-]?[0-9]){13,14}\b`)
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
	// A character nobody sees must not split a number.
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
	add("a password", pinNumber.MatchString(text))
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
	s = strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s))
	// The expression can run into the next word, so only the length of the
	// country counts. Without a known country ordinary words would match.
	n := ibanLength[s[:2]]
	if n == 0 || len(s) < n || len(digitsOf(s[:n])) < 8 {
		return false
	}
	rest := 0
	for _, r := range s[4:n] + s[:4] {
		if r >= 'A' {
			rest = (rest*100 + int(r-'A') + 10) % 97
		} else {
			rest = (rest*10 + int(r-'0')) % 97
		}
	}
	return rest == 1
}

var ibanLength = map[string]int{"CH": 21, "LI": 21, "DE": 22, "AT": 20, "FR": 27, "IT": 27, "GB": 22, "NL": 18, "BE": 16, "ES": 24, "LU": 20, "PT": 25, "PL": 28, "SE": 24, "DK": 18, "NO": 15, "FI": 18, "IE": 22,
	"CZ": 24, "SK": 24, "HU": 28, "RO": 24, "BG": 22, "HR": 21, "SI": 19, "GR": 27, "CY": 28, "MT": 31, "EE": 20, "LV": 21, "LT": 20, "IS": 26, "MC": 27, "SM": 27, "TR": 26, "UA": 29, "RS": 22, "BA": 20, "AL": 28, "IL": 23, "AE": 23, "SA": 24, "BR": 29}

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
