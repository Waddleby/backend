package gateway

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	markup "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// What the owner chose to happen with login codes in mail. Anything else,
// including a failed lookup, hides them.
const (
	codesNotify = "notify"
	codesShow   = "show"
)

type codeSetting interface {
	LoginCodes(context.Context) (string, error)
}

func (c *Service) loginCodes(ctx context.Context) string {
	if s, ok := c.Store.(codeSetting); ok {
		if v, err := s.LoginCodes(ctx); err == nil {
			return v
		}
	}
	return ""
}

var (
	// Replies, forwards and tagged tracker mail discuss codes. They carry none.
	aboutOther = regexp.MustCompile(`(?i)^\s*(?:\[|(?:re|fwd?|aw|wg|tr|rif)\s*:)`)
	yearLike   = regexp.MustCompile(`^(?:19|20)\d\d$`)
)

// loginCode returns the code a mail was sent for, or nothing if unsure. The
// removal above takes every candidate. Showing one needs the right one.
func loginCode(subject, body string) string {
	if aboutOther.MatchString(subject) {
		return ""
	}
	body = invisible.Replace(body)
	_, codes := redactText(subject, false, false, false)
	// Words right beside a code are better evidence than its subject.
	_, beside := redactText(body, false, true, false)
	if code := bestCode(append(codes, beside...)); code != "" || !aboutCode(subject, body) {
		return code
	}
	_, all := redactText(body, true, true, false)
	return bestCode(all)
}

func bestCode(found []string) string {
	best, rank := "", 0
	for _, s := range found {
		digits, letters := 0, 0
		for _, r := range s {
			if unicode.IsDigit(r) {
				digits++
			} else if unicode.IsLetter(r) {
				letters++
			}
		}
		score := 0
		switch {
		case digits == 0 || yearLike.MatchString(s):
		case digits >= 6 && digits <= 8 && letters <= 1:
			score = 3
		case letters == 0:
			score = 2
		default:
			score = 1
		}
		if score > rank {
			best, rank = s, score
		}
	}
	return strings.Join(strings.Fields(best), "")
}

// Older mail is history, not a sign-in that waits for its code.
const codeAge = 10 * time.Minute

// freshCode reads the text of a mail only if its first words announce a code.
// The code goes to the owner's own message and never to a model.
func (g googleReader) freshCode(ctx context.Context, id, subject, snippet, at string) string {
	ms, err := strconv.ParseInt(at, 10, 64)
	snippet = html.UnescapeString(snippet)
	if err != nil || time.Since(time.UnixMilli(ms)) > codeAge || !aboutCode(subject, snippet) && loginCode(subject, snippet) == "" {
		return ""
	}
	var full apiMail
	if g.get(ctx, "messages/"+id, url.Values{"format": {"full"}, "fields": {"id,payload(mimeType,filename,headers,body,parts)"}}, &full) == nil {
		text := full.Payload.text()
		if text == "" {
			text = plainMarkup(full.Payload.typed("text/html", 0))
		}
		if len(text) > 12000 {
			text = strings.ToValidUTF8(text[:12000], "")
		}
		if code := loginCode(subject, text); code != "" {
			return code
		}
	}
	return loginCode(subject, snippet)
}

// plainMarkup keeps the words a reader would see.
func plainMarkup(source string) string {
	var out strings.Builder
	tokens := markup.NewTokenizer(strings.NewReader(source))
	hidden := 0
	for {
		kind := tokens.Next()
		switch kind {
		case markup.ErrorToken:
			return out.String()
		case markup.TextToken:
			if hidden == 0 {
				out.Write(tokens.Text())
			}
		case markup.StartTagToken, markup.EndTagToken, markup.SelfClosingTagToken:
			name, _ := tokens.TagName()
			switch atom.Lookup(name) {
			case atom.Style, atom.Script, atom.Title:
				if kind == markup.StartTagToken {
					hidden++
				} else if kind == markup.EndTagToken && hidden > 0 {
					hidden--
				}
			case atom.Span, atom.B, atom.Strong, atom.I, atom.Em, atom.Font, atom.A:
				// Some senders wrap every digit.
			default:
				out.WriteByte('\n')
			}
		}
	}
}
