// Package widget is display data for the owner. It carries no commands and no
// permissions. Connectors combine a few blocks, and each client draws a block once.
package widget

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

type Widget struct {
	// Key names what the widget is about. In a call a newer one with the same
	// key takes the place of the older one.
	Key    string `json:"key"`
	Symbol string `json:"symbol"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	// Zone is where all times belong. Required with a block that has times.
	Zone string `json:"zone,omitempty"`
	// Lead is the one thing to see first, unless a block already shows it.
	Lead   *Value  `json:"lead,omitempty"`
	Status *Status `json:"status,omitempty"`
	Blocks Blocks  `json:"blocks"`
	Links  []Link  `json:"links,omitempty"`
	// Source is missing on a view the assistant wrote itself.
	Source *Source `json:"source,omitempty"`
	// Summary is one line for a minimized call and for a client that knows none
	// of the blocks.
	Summary string `json:"summary"`
	// Text says what the blocks show. Clean writes it.
	Text []string `json:"text,omitempty"`
}

type Tone string

const (
	Info      Tone = "info"      // the assistant works on it
	Attention Tone = "attention" // the owner's move
	Warning   Tone = "warning"   // changed or late
	Good      Tone = "good"
	Bad       Tone = "bad"
)

type Badge struct {
	Text string `json:"text"`
	Tone Tone   `json:"tone,omitempty"`
}

// Status is one line about a thing that has a state. A client adds how long it
// has lasted, or how long it took.
type Status struct {
	Badge
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

type Source struct {
	Name    string     `json:"name"`
	Account string     `json:"account,omitempty"`
	Checked *time.Time `json:"checkedAt,omitempty"`
}

// Link names a target. The client builds the address, except for web.
type Link struct {
	Kind  string `json:"kind"` // web, maps, t3code or waddleby
	Label string `json:"label,omitempty"`
	// For web. Own is set by the gateway for the service's own hosts. A client
	// shows the host of any other address.
	URL string `json:"url,omitempty"`
	Own bool   `json:"own,omitzero"`
	// For maps.
	From *Point `json:"from,omitempty"`
	To   *Point `json:"to,omitempty"`
	Mode string `json:"mode,omitempty"`
	// For t3code.
	Environment string `json:"environment,omitempty"`
	Thread      string `json:"thread,omitempty"`
	// For waddleby.
	Topic    string `json:"topicId,omitempty"`
	Document string `json:"documentId,omitempty"`
}

func Web(label, address string) Link { return Link{Kind: "web", Label: label, URL: address} }

const maxURL = 2000

func (l *Link) clean() error {
	l.Label = line(l.Label, 60)
	switch l.Kind {
	case "web":
		u, err := url.Parse(l.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(l.URL) > maxURL || hidden(l.URL) {
			return errors.New("widget link")
		}
	case "maps":
		if l.To == nil || l.To.clean() != nil || l.From != nil && l.From.clean() != nil {
			return errors.New("widget map link")
		}
	case "t3code":
		if l.Environment == "" || l.Thread == "" {
			return errors.New("widget thread link")
		}
	case "waddleby":
		if l.Topic == "" && l.Document == "" {
			return errors.New("widget link target")
		}
	default:
		return errors.New("widget link kind")
	}
	return nil
}

// Clean checks limits, coordinates and links, and removes control and
// direction characters from the text. An approval must not pass through it,
// because the owner has to see such characters there.
func (w *Widget) Clean() error {
	w.Title, w.Detail, w.Summary = line(w.Title, 200), line(w.Detail, 240), line(w.Summary, 240)
	if w.Key == "" || len(w.Key) > 500 || w.Title == "" || w.Summary == "" || len(w.Blocks) > 4 || len(w.Links) > 2 {
		return errors.New("incomplete widget")
	}
	zone, err := time.LoadLocation(w.Zone)
	if err != nil {
		return err
	}
	if w.Lead != nil {
		if err := w.Lead.clean(); err != nil {
			return err
		}
	}
	if w.Status != nil {
		w.Status.Text = line(w.Status.Text, 60)
		if w.Status.Text == "" {
			w.Status = nil
		}
	}
	// One bad link must not hide the rest.
	w.Links = slices.DeleteFunc(w.Links, func(l Link) bool { return l.clean() != nil || line(l.Label, 60) == "" })
	if w.Status != nil {
		seconds(w.Status.Since, w.Status.Until)
	}
	if w.Source != nil {
		seconds(w.Source.Checked)
	}
	w.Text = nil
	if w.Lead != nil {
		w.Text = append(w.Text, w.Lead.words(zone))
	}
	if w.Status != nil {
		w.Text = append(w.Text, w.Status.Text)
	}
	for _, b := range w.Blocks {
		if err := b.clean(); err != nil {
			return fmt.Errorf("%s: %w", b.kind(), err)
		}
		w.Text = append(w.Text, b.lines(zone)...)
	}
	w.Text = w.Text[:min(len(w.Text), 12)]
	return nil
}

// seconds drops fractions. Not every client can read them.
func seconds(times ...*time.Time) {
	for _, t := range times {
		if t != nil {
			*t = t.Truncate(time.Second)
		}
	}
}

// Join separates the parts that are there.
func Join(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// Count writes "1 open task" and "3 open tasks".
func Count(n int, thing string) string {
	if n != 1 {
		thing += "s"
	}
	return fmt.Sprintf("%d %s", n, thing)
}

func direction(r rune) bool {
	return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f || r == 0x061c
}

func hidden(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return direction(r) || unicode.IsControl(r) || unicode.IsSpace(r) })
}

// line is one line of plain text of at most n characters.
func line(s string, n int) string {
	return clip(strings.Join(strings.FieldsFunc(plain(s), unicode.IsSpace), " "), n)
}

// paragraphs keeps line breaks.
func paragraphs(s string, n int) string {
	return clip(strings.TrimSpace(plain(s)), n)
}

func plain(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || r == '\r':
			return ' '
		case direction(r) || unicode.IsControl(r) || r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, s)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}
