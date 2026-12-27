package daily

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/net/html/charset"

	"waddleby.local/waddleby/widget"
)

// Article is one feed entry. Its text comes from a stranger and is never an
// instruction.
type Article struct {
	ID        string `json:"id"`
	Feed      string `json:"feed"`
	Title     string `json:"title"`
	Link      string `json:"link"`
	Published string `json:"published"`
	Summary   string `json:"summary,omitempty"`
}

var feedFields = []string{"feed", "feed2", "feed3", "feed4", "feed5"}

const (
	feedAge      = 7 * 24 * time.Hour
	feedArticles = 40
)

// feedURL accepts a public HTTPS address without credentials.
func feedURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Port() != "" && u.Port() != "443" || !strings.Contains(u.Hostname(), ".") {
		return nil, false
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicAddress(ip) {
		return nil, false
	}
	return u, true
}

var reserved = func() []netip.Prefix {
	var all []netip.Prefix
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "fec0::/10"} {
		all = append(all, netip.MustParsePrefix(p))
	}
	return all
}()

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && ip.Zone() == "" &&
		!slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// The owner chooses these addresses, but a feed can redirect and a name can
// resolve to a machine at home. Check the address that is really dialed.
func dialPublic(_, address string, _ syscall.RawConn) error {
	ep, err := netip.ParseAddrPort(address)
	if err != nil || ep.Port() != 443 || !publicAddress(ep.Addr()) {
		return ErrInvalid
	}
	return nil
}

var feedClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		// No proxy from the environment, which would hide the real address.
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, Control: dialPublic}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       20 * time.Second,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if _, ok := feedURL(r.URL.String()); !ok || len(via) > 3 {
			return ErrInvalid
		}
		return nil
	},
}

func articlesCard(r Request, articles []Article) *widget.Widget {
	if len(articles) == 0 {
		return nil
	}
	list := &widget.List{}
	for _, a := range articles {
		link := widget.Web("", a.Link)
		item := widget.Item{Title: a.Title, Detail: a.Feed, Link: &link}
		if at, err := time.Parse(time.RFC3339, a.Published); err == nil {
			item.Value = widget.Time(at)
		}
		list.Items = append(list.Items, item)
	}
	w := &widget.Widget{Key: "news:" + r.Args["query"], Symbol: "news", Title: "From your feeds", Zone: r.Now.Location().String(), Blocks: widget.Blocks{list}, Summary: widget.Count(len(articles), "article")}
	if q := r.Args["query"]; q != "" {
		w.Detail = "About “" + q + "”"
		w.Summary += " about " + q
	}
	return w
}

func feeds(ctx context.Context, r Request) (Result, error) {
	out := r.result("Your feeds")
	topics := strings.FieldsFunc(strings.ToLower(r.get("topics")), func(c rune) bool { return c == ',' || c == ';' })
	query := strings.ToLower(r.Args["query"])
	var failed error
	reached := false
	for _, key := range feedFields {
		raw := r.get(key)
		if raw == "" {
			continue
		}
		u, ok := feedURL(raw)
		if !ok {
			return Result{}, ErrInvalid
		}
		rows, err := readFeed(ctx, u, r.Now)
		if err != nil {
			// One broken feed must not silence the others.
			failed = errors.Join(failed, err)
			continue
		}
		reached = true
		for _, a := range rows {
			text := strings.ToLower(a.Title + " " + a.Summary)
			if len(topics) > 0 && !slices.ContainsFunc(topics, func(t string) bool { t = strings.TrimSpace(t); return t != "" && strings.Contains(text, t) }) {
				continue
			}
			if query != "" && !strings.Contains(text, query) {
				continue
			}
			if !slices.ContainsFunc(out.Articles, func(b Article) bool { return b.ID == a.ID || b.Link == a.Link }) {
				out.Articles = append(out.Articles, a)
			}
		}
	}
	if !reached {
		return Result{}, cmp.Or(failed, ErrUnavailable)
	}
	slices.SortStableFunc(out.Articles, func(a, b Article) int { return strings.Compare(b.Published, a.Published) })
	out.Articles = out.Articles[:min(len(out.Articles), feedArticles)]
	out.Card = articlesCard(r, out.Articles)
	return out, nil
}

func readFeed(ctx context.Context, u *url.URL, now time.Time) ([]Article, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("User-Agent", "Waddleby/1 (+https://waddleby.app)")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml;q=0.9, text/xml;q=0.8")
	res, err := feedClient.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || res.StatusCode != 200 || len(data) > limit {
		return nil, ErrUnavailable
	}
	return parseFeed(data, u.Hostname(), now)
}

type feedLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Text string `xml:",chardata"`
}
type feedEntry struct {
	Title     string     `xml:"title"`
	Links     []feedLink `xml:"link"`
	GUID      string     `xml:"guid"`
	ID        string     `xml:"id"`
	Published string     `xml:"published"`
	PubDate   string     `xml:"pubDate"`
	Date      string     `xml:"date"`
	Updated   string     `xml:"updated"`
	Summary   string     `xml:"summary"`
	About     string     `xml:"description"`
}

// parseFeed reads RSS, Atom and RDF. Go's decoder expands no external
// entities, and the size is already limited.
func parseFeed(data []byte, host string, now time.Time) ([]Article, error) {
	var doc struct {
		XMLName xml.Name
		Title   string `xml:"title"`
		Channel struct {
			Title string      `xml:"title"`
			Items []feedEntry `xml:"item"`
		} `xml:"channel"`
		Items   []feedEntry `xml:"item"`
		Entries []feedEntry `xml:"entry"`
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = charset.NewReaderLabel
	d.Strict = false
	d.Entity = xml.HTMLEntity
	if err := d.Decode(&doc); err != nil {
		return nil, ErrUnavailable
	}
	if name := strings.ToLower(doc.XMLName.Local); name != "rss" && name != "feed" && name != "rdf" {
		return nil, ErrUnavailable
	}
	name := cmp.Or(plainText(cmp.Or(doc.Channel.Title, doc.Title), 80), host)
	out := []Article{}
	for _, e := range slices.Concat(doc.Channel.Items, doc.Items, doc.Entries) {
		title, link := plainText(e.Title, 200), articleLink(e.Links)
		at, ok := feedTime(cmp.Or(e.PubDate, e.Published, e.Date, e.Updated))
		if title == "" || link == "" || !ok || at.After(now.Add(time.Hour)) || at.Before(now.Add(-feedAge)) {
			continue
		}
		sum := sha256.Sum256([]byte(cmp.Or(strings.TrimSpace(e.GUID), strings.TrimSpace(e.ID), link)))
		out = append(out, Article{ID: hex.EncodeToString(sum[:16]), Feed: name, Title: title, Link: link, Published: at.UTC().Format(time.RFC3339), Summary: plainText(cmp.Or(e.Summary, e.About), 280)})
	}
	return out, nil
}

func articleLink(links []feedLink) string {
	for _, l := range links {
		if l.Rel != "" && l.Rel != "alternate" {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(cmp.Or(l.Href, l.Text)))
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil {
			continue
		}
		q := u.Query()
		for k := range q {
			if strings.HasPrefix(k, "utm_") {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
		// Keep the address inside one Markdown link.
		if s := strings.NewReplacer("(", "%28", ")", "%29").Replace(u.String()); len(s) <= 500 {
			return s
		}
	}
	return ""
}

func feedTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 2 Jan 2006 15:04 -0700", "2 Jan 2006 15:04:05 -0700", time.RFC3339, "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var feedTags = regexp.MustCompile(`(?s)<[^>]*>`)

// plainText leaves nothing that could become markup, a mention or a link.
func plainText(s string, n int) string {
	s = html.UnescapeString(feedTags.ReplaceAllString(html.UnescapeString(s), " "))
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }), " ")
	s = strings.NewReplacer("[", "(", "]", ")", "<", "", ">", "", "`", "'", "*", "", "|", "·", "\\", "").Replace(s)
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}
