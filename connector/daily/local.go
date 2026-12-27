package daily

import (
	"cmp"
	"context"
	"encoding/xml"
	"fmt"
	"html"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

type Hour struct {
	At          string  `json:"at"`
	Temperature float64 `json:"celsius"`
	Rain        int     `json:"rainPercent"`
	Gust        float64 `json:"gustKmh"`
}

func forecast(ctx context.Context, r Request) (Result, error) {
	at, err := day(r)
	if err != nil || at.Before(r.Now.AddDate(0, 0, -1)) || at.After(r.Now.AddDate(0, 0, 7)) {
		return Result{}, ErrInvalid
	}
	p, name, err := r.locate(ctx, cmp.Or(r.Args["place"], r.get("point")))
	if err != nil {
		return Result{}, err
	}
	if r.Args["place"] == "" {
		name = r.Name
	}
	// Today's card starts now and another day's at midnight.
	from := at
	if at.Format(time.DateOnly) == r.Now.Format(time.DateOnly) {
		from = r.Now.Truncate(time.Hour)
	}
	var f *agenttools.Forecast
	source, credit := "Open-Meteo · CC BY 4.0 (summarized)", "Open-Meteo"
	if r.Apple != nil {
		town, country := r.Apple.where(ctx, p)
		// A town fits a card better than a full address.
		if r.Args["place"] != "" && town != "" || name == "" {
			name = town
		}
		source, credit = "Apple Weather", "Apple Weather"
		f, err = r.Apple.forecast(ctx, p, at, country)
	} else {
		f, err = openMeteo(ctx, p, at, r.Secrets["apiKey"])
	}
	if err != nil {
		return Result{}, err
	}
	f.Place = cmp.Or(name, p.String())
	out := r.result(source)
	var lo, hi, gust float64
	var rain int
	var wet string
	var ahead []agenttools.Weather
	for _, h := range f.Hours {
		t, e := time.Parse(time.RFC3339, h.At)
		if e != nil {
			return Result{}, ErrUnavailable
		}
		if !t.Before(from) && len(ahead) < 24 {
			ahead = append(ahead, h)
		}
		if t.Before(at) || !t.Before(at.AddDate(0, 0, 1)) {
			continue
		}
		if len(out.Hours) == 0 {
			lo, hi = h.Celsius, h.Celsius
		}
		out.Hours = append(out.Hours, Hour{h.At, h.Celsius, h.Rain, h.Wind})
		lo, hi, gust = min(lo, h.Celsius), max(hi, h.Celsius), max(gust, h.Wind)
		if t.Add(time.Hour).After(r.Now) && h.Rain > rain {
			rain, wet = h.Rain, t.In(at.Location()).Format("15:04")
		}
	}
	if len(out.Hours) == 0 {
		return Result{}, ErrUnavailable
	}
	f.Hours = ahead
	if from.Equal(at) {
		f.Now = nil
	}
	when := ""
	if wet != "" {
		when = " at " + wet
	}
	text := fmt.Sprintf("%s · %.0f–%.0f°C, peak rain chance %d%%%s, gusts to %.0f km/h · %s", at.Format(time.DateOnly), lo, hi, rain, when, gust, credit)
	if r.Args["place"] != "" {
		text = f.Place + " · " + text
	}
	out.Facts = append(out.Facts, Fact{"forecast:" + at.Format(time.DateOnly), text, fmt.Sprintf("rain=%t gust=%t frost=%t hot=%t", rain >= 60, gust >= 60, lo <= 0, hi >= 30)})
	for _, w := range f.Alerts {
		out.Facts = append(out.Facts, Fact{"warning:" + w.Link, w.Title + " · until " + w.Until + " · " + credit, w.Until})
	}
	if r.flag("warnings") && r.Args["place"] == "" {
		out.Source += " · MeteoAlarm"
		if err = warnings(ctx, &out, p, r.Now); err != nil {
			return Result{}, err
		}
	}
	// The rows describe the card to a client that cannot draw it.
	card := &agenttools.Panel{Kind: "weather", Title: "Weather in " + f.Place, Weather: f}
	for _, d := range f.Days {
		card.Rows = append(card.Rows, agenttools.PanelRow{Label: d.Date, Detail: fmt.Sprintf("%.0f–%.0f °C, rain %d%%", d.Low, d.High, d.Rain)})
	}
	out.Card = card
	return out, nil
}

// openMeteo reads one day by the hour and the week by the day.
func openMeteo(ctx context.Context, p pointPair, at time.Time, key string) (*agenttools.Forecast, error) {
	q := p.query()
	q.Set("timezone", at.Location().String())
	q.Set("current", "temperature_2m,weather_code,wind_gusts_10m,is_day")
	q.Set("hourly", "temperature_2m,precipitation_probability,wind_gusts_10m,weather_code,is_day")
	q.Set("daily", "temperature_2m_min,temperature_2m_max,precipitation_probability_max,weather_code")
	q.Set("timeformat", "unixtime")
	q.Set("start_date", at.Format(time.DateOnly))
	q.Set("end_date", at.AddDate(0, 0, 6).Format(time.DateOnly))
	endpoint := "https://api.open-meteo.com/v1/forecast"
	if key != "" {
		endpoint = "https://customer-api.open-meteo.com/v1/forecast"
		q.Set("apikey", key)
	}
	var page struct {
		Now *struct {
			Time int64    `json:"time"`
			Temp *float64 `json:"temperature_2m"`
			Gust float64  `json:"wind_gusts_10m"`
			Code int      `json:"weather_code"`
			Day  int      `json:"is_day"`
		} `json:"current"`
		Hourly struct {
			Time []int64    `json:"time"`
			Temp []*float64 `json:"temperature_2m"`
			Rain []*int     `json:"precipitation_probability"`
			Gust []*float64 `json:"wind_gusts_10m"`
			Code []int      `json:"weather_code"`
			Day  []int      `json:"is_day"`
		} `json:"hourly"`
		Daily struct {
			Time []int64    `json:"time"`
			Low  []*float64 `json:"temperature_2m_min"`
			High []*float64 `json:"temperature_2m_max"`
			Rain []*int     `json:"precipitation_probability_max"`
			Code []int      `json:"weather_code"`
		} `json:"daily"`
	}
	if err := get(ctx, endpoint, q, "", &page); err != nil {
		return nil, err
	}
	h, d := page.Hourly, page.Daily
	n := len(h.Time)
	if n == 0 || n > 200 || n != len(h.Temp) || n != len(h.Rain) || n != len(h.Gust) || n != len(h.Code) || n != len(h.Day) {
		return nil, ErrUnavailable
	}
	zone := at.Location()
	stamp := func(sec int64) time.Time { return time.Unix(sec, 0).In(zone) }
	f := &agenttools.Forecast{Latitude: p.lat, Longitude: p.lon, Zone: zone.String(), Provider: "open-meteo"}
	if w := page.Now; w != nil && w.Temp != nil {
		f.Now = &agenttools.Weather{At: stamp(w.Time).Format(time.RFC3339), Celsius: round(*w.Temp), Sky: wmoSky(w.Code), Wind: round(w.Gust), Night: w.Day == 0}
	}
	for i, sec := range h.Time {
		t := stamp(sec)
		if h.Temp[i] == nil || h.Rain[i] == nil || h.Gust[i] == nil || t.Before(at) || !t.Before(at.AddDate(0, 0, 2)) {
			continue
		}
		f.Hours = append(f.Hours, agenttools.Weather{At: t.Format(time.RFC3339), Celsius: *h.Temp[i], Sky: wmoSky(h.Code[i]), Rain: *h.Rain[i], Wind: *h.Gust[i], Night: h.Day[i] == 0})
	}
	if n := len(d.Time); n == len(d.Low) && n == len(d.High) && n == len(d.Rain) && n == len(d.Code) {
		for i, sec := range d.Time {
			if d.Low[i] != nil && d.High[i] != nil && d.Rain[i] != nil {
				f.Days = append(f.Days, agenttools.WeatherDay{Date: stamp(sec).Format(time.DateOnly), Low: *d.Low[i], High: *d.High[i], Sky: wmoSky(d.Code[i]), Rain: *d.Rain[i]})
			}
		}
	}
	return f, nil
}

// wmoSky maps the WMO weather codes that Open-Meteo reports.
func wmoSky(code int) string {
	switch {
	case code <= 1:
		return "clear"
	case code == 2:
		return "partly_cloudy"
	case code == 45 || code == 48:
		return "fog"
	case code == 51 || code == 53 || code == 55:
		return "drizzle"
	case code == 56 || code == 57 || code == 66 || code == 67:
		return "sleet"
	case code >= 61 && code <= 65 || code >= 80 && code <= 82:
		return "rain"
	case code >= 71 && code <= 77 || code == 85 || code == 86:
		return "snow"
	case code >= 95:
		return "thunderstorm"
	}
	return "cloudy"
}

// locate accepts coordinates or searches for the first match of a name.
func (r Request) locate(ctx context.Context, s string) (pointPair, string, error) {
	if p, err := coordinates(s); err == nil {
		return p, "", nil
	}
	places, err := r.search(ctx, s)
	if err != nil {
		return pointPair{}, "", err
	}
	if len(places) == 0 {
		return pointPair{}, "", ErrInvalid
	}
	p, err := coordinates(places[0].Point)
	return p, places[0].Name, err
}

func (r Request) search(ctx context.Context, query string) ([]Place, error) {
	if !safe(query) || len(strings.Fields(query)) > 12 {
		return nil, ErrInvalid
	}
	if r.Apple == nil {
		return Search(ctx, query)
	}
	var near *pointPair
	if p, err := coordinates(r.get("point")); err == nil {
		near = &p
	}
	return r.Apple.search(ctx, query, near)
}

func warnings(ctx context.Context, out *Result, point pointPair, now time.Time) error {
	b, e := fetch(ctx, "https://feeds.meteoalarm.org/feeds/meteoalarm-legacy-atom-switzerland", url.Values{}, "")
	if e != nil {
		return e
	}
	var feed struct {
		XMLName xml.Name `xml:"feed"`
		Entries []struct {
			ID       string    `xml:"identifier"`
			Event    string    `xml:"event"`
			Severity string    `xml:"severity"`
			Type     string    `xml:"message_type"`
			Status   string    `xml:"status"`
			Expires  time.Time `xml:"expires"`
			Onset    time.Time `xml:"onset"`
			Polygons []string  `xml:"polygon"`
		} `xml:"entry"`
	}
	if xml.Unmarshal(b, &feed) != nil {
		return ErrUnavailable
	}
	for _, v := range feed.Entries {
		if v.Status != "Actual" || v.Type == "Cancel" || !v.Expires.After(now) || v.ID == "" || !safe(v.Event) || !safe(v.Severity) {
			continue
		}
		if slices.ContainsFunc(v.Polygons, func(s string) bool { return inside(point, s) }) {
			out.Facts = append(out.Facts, Fact{"warning:" + v.ID, fmt.Sprintf("MeteoAlarm · %s · %s · %s to %s", v.Severity, v.Event, v.Onset.In(now.Location()).Format("02 Jan 15:04"), v.Expires.In(now.Location()).Format("02 Jan 15:04")), v.Severity + v.Expires.String()})
		}
	}
	return nil
}
func inside(p pointPair, polygon string) bool {
	points := strings.Fields(polygon)
	if len(points) < 3 {
		return false
	}
	a, e := coordinates(points[len(points)-1])
	if e != nil {
		return false
	}
	hit := false
	for _, s := range points {
		b, err := coordinates(s)
		if err != nil {
			return false
		}
		if (a.lat > p.lat) != (b.lat > p.lat) && p.lon < (b.lon-a.lon)*(p.lat-a.lat)/(b.lat-a.lat)+a.lon {
			hit = !hit
		}
		a = b
	}
	return hit
}

type holiday struct {
	Start string `json:"startDate"`
	End   string `json:"endDate"`
	Names []struct {
		Text string `json:"text"`
	} `json:"name"`
	Type     string `json:"type"`
	Scope    string `json:"regionalScope"`
	Span     string `json:"temporalScope"`
	National bool   `json:"nationwide"`
	Regions  []struct {
		Code string `json:"code"`
	} `json:"subdivisions"`
}

func holidays(ctx context.Context, r Request) (Result, error) {
	at, e := day(r)
	if e != nil {
		return Result{}, e
	}
	date := at.Format(time.DateOnly)
	region := r.get("region")
	country, _, sub := strings.Cut(region, "-")
	q := url.Values{"countryIsoCode": {country}, "languageIsoCode": {"EN"}, "validFrom": {date}, "validTo": {at.AddDate(0, 0, 30).Format(time.DateOnly)}}
	if sub {
		q.Set("subdivisionCode", region)
	}
	out := r.result("OpenHolidays API · ODbL")
	kinds := []string{"PublicHolidays"}
	if r.flag("school") {
		kinds = append(kinds, "SchoolHolidays")
	}
	for _, kind := range kinds {
		var rows []holiday
		if err := get(ctx, "https://openholidaysapi.org/"+kind, q, "", &rows); err != nil || rows == nil {
			return Result{}, ErrUnavailable
		}
		for _, v := range rows {
			if len(v.Names) == 0 || !safe(v.Names[0].Text) || v.End < date {
				continue
			}
			start, err := time.Parse(time.DateOnly, v.Start)
			if err != nil {
				return Result{}, ErrUnavailable
			}
			if end, err := time.Parse(time.DateOnly, v.End); err != nil || end.Before(start) {
				return Result{}, ErrUnavailable
			}
			exact := v.National
			for _, area := range v.Regions {
				if area.Code == region {
					exact = true
				}
			}
			scope := v.Type + " " + v.Span
			if !exact || v.Scope == "Local" {
				scope += " · local only"
			}
			if kind == "SchoolHolidays" {
				scope = "school break"
			}
			key := "holiday:" + v.Start
			if r.flag("observe") && kind == "PublicHolidays" && exact && v.Scope != "Local" && v.Type == "Public" && v.Span == "FullDay" {
				// Tomorrow’s day mode must already be available at midnight.
				key = "dayoff:" + max(date, v.Start)
			}
			dates := v.Start
			if v.End != v.Start {
				dates += " – " + v.End
			}
			text := fmt.Sprintf("%s · %s · %s · %s · OpenHolidays", dates, region, v.Names[0].Text, scope)
			out.Facts = append(out.Facts, Fact{key + ":" + v.Names[0].Text, text, text})
		}
	}
	return out, nil
}

var markup = regexp.MustCompile("<[^>]*>")

func Search(ctx context.Context, query string) ([]Place, error) {
	if !safe(query) || len(strings.Fields(query)) > 10 {
		return nil, ErrInvalid
	}
	var page struct {
		Results []struct {
			Attrs struct {
				Label  string   `json:"label"`
				Lat    *float64 `json:"lat"`
				Lon    *float64 `json:"lon"`
				Origin string   `json:"origin"`
			} `json:"attrs"`
		} `json:"results"`
	}
	err := get(ctx, "https://api3.geo.admin.ch/rest/services/api/SearchServer", url.Values{"searchText": {query}, "type": {"locations"}, "sr": {"4326"}, "limit": {"6"}}, "", &page)
	if err != nil || page.Results == nil {
		return nil, ErrUnavailable
	}
	var places []Place
	for _, v := range page.Results {
		a := v.Attrs
		name := strings.Join(strings.Fields(html.UnescapeString(markup.ReplaceAllString(a.Label, ""))), " ")
		if safe(name) && a.Lat != nil && a.Lon != nil && safe(a.Origin) {
			places = append(places, Place{name, fmt.Sprintf("%.6f,%.6f", *a.Lat, *a.Lon), a.Origin})
		}
	}
	return places, nil
}

func maps(ctx context.Context, r Request) (Result, error) {
	if r.Tool == "resolve_place" {
		out := r.result("geo.admin.ch · swisstopo")
		if r.Apple != nil {
			out.Source = "Apple Maps"
		}
		places, e := r.search(ctx, r.Args["query"])
		out.Places = places
		out.Card = placesCard(r.Args["query"], places)
		return out, e
	}
	mode := strings.ToLower(cmp.Or(r.Args["mode"], r.get("mode"), "Walking"))
	if !slices.Contains([]string{"walking", "cycling", "driving", "transit"}, mode) || r.Apple == nil && (mode == "transit" || r.Secrets["apiKey"] == "") {
		return Result{}, ErrInvalid
	}
	a, from, e := r.locate(ctx, cmp.Or(r.Args["origin"], r.get("point")))
	if e != nil {
		return Result{}, e
	}
	if r.Args["origin"] == "" {
		from = r.Name
	}
	b, to, e := r.locate(ctx, cmp.Or(r.Args["destination"], r.get("destination")))
	if e != nil {
		return Result{}, e
	}
	out := r.result("openrouteservice.org · OpenStreetMap contributors")
	credit, traffic := "openrouteservice / OSM", " without live traffic"
	var route *agenttools.Route
	if r.Apple != nil {
		out.Source, credit, traffic = "Apple Maps", "Apple Maps", ""
		route, e = r.Apple.route(ctx, a, b, mode)
	} else {
		route, e = openRoute(ctx, a, b, mode, r.Secrets["apiKey"])
	}
	if e != nil {
		return Result{}, e
	}
	route.From = agenttools.RoutePoint{Name: cmp.Or(from, a.String()), Latitude: a.lat, Longitude: a.lon}
	route.To = agenttools.RoutePoint{Name: cmp.Or(to, "Destination"), Latitude: b.lat, Longitude: b.lon}
	minutes := int(math.Ceil(float64(route.Seconds) / 60))
	distance := fmt.Sprintf("%.1f km", float64(route.Meters)/1000)
	title := strings.ToUpper(mode[:1]) + mode[1:]
	ends := ""
	if r.Args["origin"] != "" || r.Args["destination"] != "" {
		ends = " · " + route.From.Name + " to " + route.To.Name
	}
	out.Facts = append(out.Facts, Fact{"route:usual", fmt.Sprintf("%s%s · %s · about %d min%s · %s", title, ends, distance, minutes, traffic, credit), fmt.Sprint(minutes / 5)})
	out.Card = &agenttools.Panel{Kind: "route", Title: "Route to " + route.To.Name, Route: route, Rows: []agenttools.PanelRow{{Label: route.From.Name + " to " + route.To.Name, Detail: fmt.Sprintf("%s, about %d min %s", distance, minutes, mode)}}}
	return out, nil
}

// placesCard shows where the places are. The name of a place comes first, then its address.
func placesCard(query string, places []Place) *agenttools.Panel {
	card := &agenttools.Panel{Kind: "map", Title: query}
	for _, p := range places {
		at, err := coordinates(p.Point)
		if err != nil {
			continue
		}
		name, address, _ := strings.Cut(p.Name, ", ")
		card.Rows = append(card.Rows, agenttools.PanelRow{Label: name, Detail: address, Latitude: &at.lat, Longitude: &at.lon})
	}
	if len(card.Rows) == 0 {
		return nil
	}
	return card
}

func openRoute(ctx context.Context, a, b pointPair, mode, key string) (*agenttools.Route, error) {
	profile := map[string]string{"walking": "foot-walking", "driving": "driving-car", "cycling": "cycling-regular"}[mode]
	params := url.Values{"start": {fmt.Sprintf("%f,%f", a.lon, a.lat)}, "end": {fmt.Sprintf("%f,%f", b.lon, b.lat)}}
	var res struct {
		Features []struct {
			Geometry struct {
				Line [][]float64 `json:"coordinates"`
			} `json:"geometry"`
			Properties struct {
				Summary struct {
					Duration float64 `json:"duration"`
					Distance float64 `json:"distance"`
				} `json:"summary"`
			} `json:"properties"`
		} `json:"features"`
	}
	if e := get(ctx, "https://api.openrouteservice.org/v2/directions/"+profile, params, key, &res); e != nil || len(res.Features) == 0 {
		return nil, ErrUnavailable
	}
	sum := res.Features[0].Properties.Summary
	if sum.Duration <= 0 || sum.Distance <= 0 {
		return nil, ErrUnavailable
	}
	var line []pointPair
	for _, p := range res.Features[0].Geometry.Line {
		if len(p) >= 2 {
			line = append(line, pointPair{p[1], p[0]})
		}
	}
	return &agenttools.Route{Mode: mode, Provider: "openrouteservice", Meters: int(math.Round(sum.Distance)), Seconds: int(math.Ceil(sum.Duration)), Path: drawing(line)}, nil
}
