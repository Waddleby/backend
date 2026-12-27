package widget

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

var noon = time.Date(2031, 5, 3, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time { t := noon.Add(d); return &t }

func sample() Widget {
	return Widget{Key: "a/b", Symbol: "calendar", Title: "Today", Summary: "Two events", Zone: "Europe/Zurich", Lead: Money("12.50", "CHF"),
		Status: &Status{Badge: Badge{"Open", Warning}, Since: at(0)},
		Blocks: Blocks{
			&List{Style: "agenda", Items: []Item{{Title: "Visit", Detail: "Pier 1", Start: at(0), End: at(90 * time.Minute), Badge: &Badge{"Overlaps", Warning}, Link: &Link{Kind: "web", URL: "https://calendar.google.com/a"}}, {Title: "Holiday", Date: "2031-05-03", EndDate: "2031-05-04"}}},
			&Chart{Style: "line", Unit: "°C", Digits: 1, Points: []Moment{{At: noon, Value: new(1.5)}, {At: noon.Add(time.Hour)}, {At: noon.Add(2 * time.Hour), Value: new(3.0), Low: new(2.0), High: new(4.0)}}},
			&Map{Route: &Route{Mode: "walking", From: Point{"A", 1, 2}, To: Point{"B", 3, 4}, Meters: 1640, Seconds: 1240, Path: [][2]float64{{1, 2}, {3, 4}}}},
			&Trips{From: "A", To: "B", Trips: []Trip{{Departure: "2031-05-03T14:00:00+02:00", Arrival: "2031-05-03T15:00:00+02:00", Delay: 4}}}}}
}

func TestRoundTrip(t *testing.T) {
	w := sample()
	if err := w.Clean(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(w)
	if err != nil || !strings.Contains(string(data), `"blocks":[{"type":"list","style":"agenda"`) {
		t.Fatal(err, string(data))
	}
	var got Widget
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, w) {
		t.Fatalf("%v\n%#v\n%#v", err, got, w)
	}
	for _, want := range []string{"CHF 12.50", "14:00 to 15:30 Visit, Pier 1, Overlaps", "All day Holiday", "Lowest 1.5 °C at Sat 14:00", "A to B, 1.6 km, 21 min walking", "14:00 to 15:00, 4 min late"} {
		if !strings.Contains(strings.Join(w.Text, "\n"), want) {
			t.Errorf("text lacks %q in %q", want, w.Text)
		}
	}
	// A block of a newer server is skipped and the rest stays.
	if err := json.Unmarshal([]byte(`[{"type":"gauge","value":3},{"type":"text","text":"Hi"}]`), &got.Blocks); err != nil || len(got.Blocks) != 1 {
		t.Fatal(err, got.Blocks)
	}
}

func TestClean(t *testing.T) {
	w := sample()
	w.Title = "Pay\u202e \x00now\nplease"
	w.Status.Since = at(1500 * time.Millisecond)
	w.Links = []Link{Web("Open", "https://user@evil.example/"), Web("Open", "http://a.example"), Web("Open", "https://a.example/ok"), {Kind: "command", Label: "Run"}}[:2]
	w.Blocks = Blocks{&List{Items: slicesRepeat(Item{Title: "Row", Link: &Link{Kind: "web", URL: "javascript:alert(1)"}}, 15)}}
	if err := w.Clean(); err != nil {
		t.Fatal(err)
	}
	list := w.Blocks[0].(*List)
	if w.Status.Since.Nanosecond() != 0 || w.Title != "Pay now please" || len(w.Links) != 0 || len(list.Items) != 12 || list.Omitted != 3 || list.Items[0].Link != nil {
		t.Fatalf("%q %v %d %d", w.Title, w.Links, len(list.Items), list.Omitted)
	}
	for name, change := range map[string]func(*Widget){
		"title":       func(w *Widget) { w.Title = "\u200e" },
		"coordinates": func(w *Widget) { w.Blocks = Blocks{&Map{Places: []Point{{"A", 91, 0}}}} },
		"empty map":   func(w *Widget) { w.Blocks = Blocks{&Map{}} },
		"money":       func(w *Widget) { w.Lead = Money("12,50", "CHF") },
		"value kind":  func(w *Widget) { w.Lead = &Value{Kind: "gauge"} },
		"no reading":  func(w *Widget) { w.Blocks = Blocks{&Chart{Style: "line", Points: []Moment{{At: noon}, {At: noon}}}} },
		"agenda":      func(w *Widget) { w.Blocks = Blocks{&List{Style: "agenda", Items: []Item{{Title: "When?"}}}} },
		"zone":        func(w *Widget) { w.Zone = "Moon/Base" },
	} {
		w := sample()
		change(&w)
		if w.Clean() == nil {
			t.Error("accepted", name)
		}
	}
}

func slicesRepeat(v Item, n int) (out []Item) {
	for range n {
		link := *v.Link
		v.Link = &link
		out = append(out, v)
	}
	return out
}

// The published examples and this package agree on what a widget is.
func TestContractExamples(t *testing.T) {
	data, err := os.ReadFile("../contracts/client/v1/vectors.json")
	var examples []struct {
		Name, Schema string
		Valid        bool
		Value        jsontext.Value
	}
	if err != nil || json.Unmarshal(data, &examples, json.MatchCaseInsensitiveNames(true)) != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range examples {
		// A newer server may send a value this one cannot make.
		if e.Schema != "responses.Widget" || !e.Valid || e.Name == "value of a newer server" {
			continue
		}
		n++
		var w Widget
		if err := json.Unmarshal(e.Value, &w, json.RejectUnknownMembers(true)); err != nil {
			t.Error(e.Name, err)
		} else if err := w.Clean(); err != nil {
			t.Error(e.Name, err)
		}
	}
	if n < 8 {
		t.Fatal("examples are missing", n)
	}
}
