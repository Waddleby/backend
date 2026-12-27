package widget

import "fmt"

// These make the widgets of data that can come from more than one provider.

func ForForecast(f Forecast) *Widget {
	w := &Widget{Key: "weather:" + f.Place, Symbol: "weather", Title: "Weather in " + f.Place, Zone: f.Zone, Blocks: Blocks{&f}, Summary: "Weather in " + f.Place}
	switch {
	case f.Now != nil:
		w.Summary = fmt.Sprintf("%.0f° in %s", f.Now.Celsius, f.Place)
	case len(f.Days) > 0:
		w.Summary = fmt.Sprintf("%.0f to %.0f° in %s", f.Days[0].Low, f.Days[0].High, f.Place)
	}
	return w
}

var modes = map[string]string{"walking": "on foot", "cycling": "by bike", "driving": "by car", "transit": "by public transport"}

func ForRoute(r Route) *Widget {
	mode := modes[r.Mode]
	if mode == "" {
		mode = r.Mode
	}
	// The same way by bus is still the same way.
	return &Widget{Key: "route:" + r.From.Name + ":" + r.To.Name, Symbol: "route", Title: r.From.Name + " to " + r.To.Name,
		Detail: kilometers(r.Meters) + " " + mode, Lead: &Value{Kind: "duration", Seconds: r.Seconds}, Blocks: Blocks{&Map{Route: &r}},
		Links:   []Link{{Kind: "maps", Label: "Open in Maps", From: &r.From, To: &r.To, Mode: r.Mode}},
		Summary: minutes(r.Seconds) + " " + mode + " to " + r.To.Name}
}

func ForTrips(t Trips) *Widget {
	title := t.From + " to " + t.To
	return &Widget{Key: "trips:" + title, Symbol: "train", Title: title, Zone: t.Zone, Blocks: Blocks{&t}, Summary: title}
}

// ForPictures shows images from one conversation.
func ForPictures(from string, p Pictures) *Widget {
	return &Widget{Key: "pictures:" + from, Symbol: "image", Title: "Images from " + from, Blocks: Blocks{&p}, Summary: Count(len(p.Items), "image") + " from " + from}
}

type Place struct {
	Point
	Detail string
}

// ForPlaces numbers the places like the pins on the map.
func ForPlaces(title string, places []Place) *Widget {
	m, list := &Map{}, &List{Style: "numbered"}
	for _, p := range places[:min(len(places), maxItems)] {
		m.Places = append(m.Places, p.Point)
		list.Items = append(list.Items, Item{Title: p.Name, Detail: p.Detail, Link: &Link{Kind: "maps", To: &p.Point}})
	}
	summary := title
	if len(places) == 1 {
		summary = places[0].Name
	}
	return &Widget{Key: "map:" + title, Symbol: "map", Title: title, Blocks: Blocks{m, list}, Summary: summary}
}
