package widget

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"time"
)

// Block is one of the types in this package.
type Block interface {
	kind() string
	clean() error
	lines(*time.Location) []string
}

// Blocks writes and reads the "type" of each block. This is the only list of them.
type Blocks []Block

func (b *Blocks) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var raw []jsontext.Value
	if err := json.UnmarshalDecode(dec, &raw); err != nil {
		return err
	}
	*b = nil
	for _, v := range raw {
		var head typed
		if err := json.Unmarshal(v, &head); err != nil {
			return err
		}
		var block Block
		switch head.Type {
		case "text":
			block = &Text{}
		case "facts":
			block = &Facts{}
		case "list":
			block = &List{}
		case "chart":
			block = &Chart{}
		case "map":
			block = &Map{}
		case "forecast":
			block = &Forecast{}
		case "trips":
			block = &Trips{}
		case "pictures":
			block = &Pictures{}
		default:
			continue
		}
		if err := json.Unmarshal(head.Rest, block); err != nil {
			return err
		}
		*b = append(*b, block)
	}
	return nil
}

type typed struct {
	Type string         `json:"type"`
	Rest jsontext.Value `json:",embed"`
}

func (b Blocks) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginArray); err != nil {
		return err
	}
	for _, block := range b {
		rest, err := json.Marshal(block)
		if err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, typed{block.kind(), rest}); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndArray)
}

// Text is one plain paragraph.
type Text struct {
	Text string `json:"text"`
}

func (*Text) kind() string { return "text" }
func (t *Text) clean() error {
	if t.Text = paragraphs(t.Text, 1000); t.Text == "" {
		return errors.New("empty text")
	}
	return nil
}
func (t *Text) lines(*time.Location) []string { return []string{line(t.Text, 240)} }

// MaxPictures is what one card holds.
const MaxPictures = 6

// Pictures are images the owner sent before. The file is the one every client
// already reads from the chat, so a picture never comes from elsewhere.
type Pictures struct {
	Items []Picture `json:"items"`
}

type Picture struct {
	File    jsontext.Value `json:"file"`
	Caption string         `json:"caption,omitempty"`
}

func (*Pictures) kind() string { return "pictures" }
func (p *Pictures) clean() error {
	if len(p.Items) == 0 || len(p.Items) > MaxPictures {
		return errors.New("wrong number of pictures")
	}
	for i := range p.Items {
		v := &p.Items[i]
		if v.File.Kind() != '{' {
			return errors.New("picture without a file")
		}
		v.Caption = line(v.Caption, 160)
	}
	return nil
}
func (p *Pictures) lines(*time.Location) (out []string) {
	for i, v := range p.Items {
		out = append(out, Join(": ", fmt.Sprintf("Image %d", i+1), v.Caption))
	}
	return out
}

type Fact struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}
type Facts struct {
	Items []Fact `json:"items"`
}

func (*Facts) kind() string { return "facts" }
func (f *Facts) clean() error {
	if len(f.Items) == 0 || len(f.Items) > 12 {
		return errors.New("wrong number of facts")
	}
	for i := range f.Items {
		v := &f.Items[i]
		if v.Label, v.Text = line(v.Label, 80), paragraphs(v.Text, 500); v.Label == "" || v.Text == "" {
			return errors.New("empty fact")
		}
	}
	return nil
}
func (f *Facts) lines(*time.Location) (out []string) {
	for _, v := range f.Items {
		out = append(out, v.Label+": "+line(v.Text, 200))
	}
	return out
}

// List shows rows. In an agenda each has a start, or a day for the whole day.
type List struct {
	Style string `json:"style,omitempty"` // agenda or numbered
	Items []Item `json:"items"`
	// Omitted counts rows that were not sent.
	Omitted int `json:"omitted,omitzero"`
}

type Item struct {
	Title  string     `json:"title"`
	Detail string     `json:"detail,omitempty"`
	Start  *time.Time `json:"start,omitempty"`
	End    *time.Time `json:"end,omitempty"`
	// Date and the exclusive EndDate are for the whole day.
	Date    string `json:"date,omitempty"`
	EndDate string `json:"endDate,omitempty"`
	Value   *Value `json:"value,omitempty"`
	Badge   *Badge `json:"badge,omitempty"`
	Link    *Link  `json:"link,omitempty"`
}

const maxItems = 12

func (*List) kind() string { return "list" }
func (l *List) clean() error {
	if len(l.Items) == 0 {
		return errors.New("empty list")
	}
	if n := len(l.Items) - maxItems; n > 0 {
		l.Items, l.Omitted = l.Items[:maxItems], l.Omitted+n
	}
	for i := range l.Items {
		v := &l.Items[i]
		if v.Title, v.Detail = line(v.Title, 200), line(v.Detail, 240); v.Title == "" {
			return errors.New("row without a title")
		}
		if l.Style == "agenda" && v.Start == nil && !civil(v.Date) || v.EndDate != "" && !civil(v.EndDate) {
			return errors.New("row without a time")
		}
		seconds(v.Start, v.End)
		if v.Value != nil {
			if err := v.Value.clean(); err != nil {
				return err
			}
		}
		if v.Badge != nil {
			if v.Badge.Text = line(v.Badge.Text, 40); v.Badge.Text == "" {
				v.Badge = nil
			}
		}
		if v.Link != nil && v.Link.clean() != nil {
			v.Link = nil
		}
	}
	return nil
}
func (l *List) lines(zone *time.Location) (out []string) {
	for _, v := range l.Items {
		when, value, badge := "", "", ""
		switch {
		case v.Start != nil && v.End != nil:
			when = v.Start.In(zone).Format("15:04") + " to " + v.End.In(zone).Format("15:04")
		case v.Start != nil:
			when = v.Start.In(zone).Format("15:04")
		case v.Date != "":
			when = "All day"
		}
		if v.Value != nil {
			value = v.Value.words(zone)
		}
		if v.Badge != nil {
			badge = v.Badge.Text
		}
		out = append(out, Join(", ", Join(" ", when, v.Title), v.Detail, value, badge))
	}
	return out
}

// Chart has bars with labels, a line over time, or spans of a state.
type Chart struct {
	Style string `json:"style"`
	Bars  []Bar  `json:"bars,omitempty"`
	// For a line.
	Points []Moment `json:"points,omitempty"`
	Unit   string   `json:"unit,omitempty"`
	Digits int      `json:"digits,omitzero"`
	// For spans. Rest names the state in between.
	From  *time.Time `json:"from,omitempty"`
	To    *time.Time `json:"to,omitempty"`
	Spans []Span     `json:"spans,omitempty"`
	Rest  string     `json:"rest,omitempty"`
}

// Bar is an amount of money or a number.
type Bar struct {
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Value  Value  `json:"value"`
}

// Moment is one reading, or the range of several. Without a value it is a gap.
type Moment struct {
	At    time.Time `json:"at"`
	Value *float64  `json:"value,omitempty"`
	Low   *float64  `json:"low,omitempty"`
	High  *float64  `json:"high,omitempty"`
}

type Span struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Label string    `json:"label"`
	Tone  Tone      `json:"tone,omitempty"`
}

func (*Chart) kind() string { return "chart" }
func (c *Chart) clean() error {
	c.Unit, c.Rest = line(c.Unit, 12), line(c.Rest, 40)
	invalid := errors.New("invalid chart")
	switch c.Style {
	case "bars":
		if len(c.Bars) == 0 || len(c.Bars) > maxItems {
			return invalid
		}
		for i := range c.Bars {
			b := &c.Bars[i]
			if b.Label, b.Detail = line(b.Label, 80), line(b.Detail, 240); b.Label == "" || b.Value.clean() != nil || b.Value.Kind != "money" && b.Value.Kind != "number" {
				return invalid
			}
		}
	case "line":
		if len(c.Points) < 2 || len(c.Points) > 120 {
			return invalid
		}
		some := false
		for i := range c.Points {
			p := &c.Points[i]
			seconds(&p.At)
			if p.At.IsZero() || i > 0 && p.At.Before(c.Points[i-1].At) {
				return invalid
			}
			for _, n := range []*float64{p.Value, p.Low, p.High} {
				if n != nil && !finite(*n) {
					return invalid
				}
			}
			some = some || p.Value != nil
		}
		if !some {
			return invalid
		}
	case "spans":
		seconds(c.From, c.To)
		if c.From == nil || c.To == nil || !c.From.Before(*c.To) || c.Rest == "" || len(c.Spans) > 120 {
			return invalid
		}
		for i := range c.Spans {
			s := &c.Spans[i]
			seconds(&s.From, &s.To)
			if s.Label = line(s.Label, 40); s.Label == "" || s.From.Before(*c.From) || s.To.After(*c.To) || s.To.Before(s.From) {
				return invalid
			}
		}
	default:
		return invalid
	}
	return nil
}
func (c *Chart) lines(zone *time.Location) (out []string) {
	switch c.Style {
	case "bars":
		for _, b := range c.Bars {
			out = append(out, Join(", ", b.Label+" "+b.Value.words(zone), b.Detail))
		}
	case "line":
		var last, low, high *Moment
		for i := range c.Points {
			p := &c.Points[i]
			if p.Value == nil {
				continue
			}
			last = p
			if low == nil || p.min() < low.min() {
				low = p
			}
			if high == nil || p.max() > high.max() {
				high = p
			}
		}
		say := func(what string, n float64, at time.Time) {
			out = append(out, fmt.Sprintf("%s %s at %s", what, Number(n, c.Unit, c.Digits).words(zone), at.In(zone).Format("Mon 15:04")))
		}
		say("Last", *last.Value, last.At)
		say("Lowest", low.min(), low.At)
		say("Highest", high.max(), high.At)
	case "spans":
		for _, s := range c.Spans {
			out = append(out, fmt.Sprintf("%s %s to %s", s.Label, s.From.In(zone).Format("Mon 15:04"), s.To.In(zone).Format("15:04")))
		}
		if len(out) == 0 {
			out = append(out, c.Rest+" all the time")
		}
	}
	return out
}
func (m *Moment) min() float64 {
	if m.Low != nil {
		return *m.Low
	}
	return *m.Value
}
func (m *Moment) max() float64 {
	if m.High != nil {
		return *m.High
	}
	return *m.Value
}

// Point is a named place.
type Point struct {
	Name      string  `json:"name"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

func (p *Point) clean() error {
	if p.Name = line(p.Name, 200); p.Name == "" || !onEarth(p.Latitude, p.Longitude) {
		return errors.New("invalid place")
	}
	return nil
}

func onEarth(lat, lon float64) bool { return math.Abs(lat) <= 90 && math.Abs(lon) <= 180 }

// Map shows places, or one way between two of them.
type Map struct {
	Places []Point `json:"places,omitempty"`
	Route  *Route  `json:"route,omitempty"`
}

type Route struct {
	// Mode is walking, cycling, driving or transit. Transit has no path.
	Mode     string       `json:"mode"`
	From     Point        `json:"from"`
	To       Point        `json:"to"`
	Meters   int          `json:"meters"`
	Seconds  int          `json:"seconds"`
	Provider string       `json:"provider"`
	Path     [][2]float64 `json:"path,omitempty"`
}

func (*Map) kind() string { return "map" }
func (m *Map) clean() error {
	if (m.Route == nil) == (len(m.Places) == 0) || len(m.Places) > maxItems {
		return errors.New("a map has places or a route")
	}
	for i := range m.Places {
		if err := m.Places[i].clean(); err != nil {
			return err
		}
	}
	if r := m.Route; r != nil {
		if r.From.clean() != nil || r.To.clean() != nil || r.Meters < 0 || r.Seconds < 0 || r.Mode == "" || len(r.Path) > 400 {
			return errors.New("invalid route")
		}
		for _, p := range r.Path {
			if !onEarth(p[0], p[1]) {
				return errors.New("invalid route")
			}
		}
	}
	return nil
}
func (m *Map) lines(*time.Location) (out []string) {
	if r := m.Route; r != nil {
		return []string{fmt.Sprintf("%s to %s, %s, %s %s", r.From.Name, r.To.Name, kilometers(r.Meters), minutes(r.Seconds), r.Mode)}
	}
	// The list under a map names its places.
	return nil
}
