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
)

type Hour struct {
	At          string  `json:"at"`
	Temperature float64 `json:"celsius"`
	Rain        int     `json:"rainPercent"`
	Gust        float64 `json:"gustKmh"`
}

func forecast(ctx context.Context, r Request) (Result, error) {
	p, err := coordinates(r.get("point"))
	if err != nil {
		return Result{}, err
	}
	at, err := day(r)
	if err != nil || at.Before(r.Now.AddDate(0, 0, -1)) || at.After(r.Now.AddDate(0, 0, 7)) {
		return Result{}, ErrInvalid
	}
	q := p.query()
	q.Set("timezone", at.Location().String())
	q.Set("hourly", "temperature_2m,precipitation_probability,wind_gusts_10m")
	q.Set("timeformat", "unixtime")
	q.Set("start_date", at.Format(time.DateOnly))
	q.Set("end_date", at.Format(time.DateOnly))
	endpoint := "https://api.open-meteo.com/v1/forecast"
	if key := r.Secrets["apiKey"]; key != "" {
		endpoint = "https://customer-api.open-meteo.com/v1/forecast"
		q.Set("apikey", key)
	}
	var page struct {
		Hourly struct {
			Time []int64    `json:"time"`
			Temp []*float64 `json:"temperature_2m"`
			Rain []*int     `json:"precipitation_probability"`
			Gust []*float64 `json:"wind_gusts_10m"`
		} `json:"hourly"`
	}
	if err = get(ctx, endpoint, q, "", &page); err != nil {
		return Result{}, err
	}
	out := r.result("Open-Meteo · CC BY 4.0 (summarized)")
	h := page.Hourly
	n := len(h.Time)
	if n == 0 || n > 26 || n != len(h.Temp) || n != len(h.Rain) || n != len(h.Gust) {
		return Result{}, ErrUnavailable
	}
	var lo, hi, gust float64
	var rain int
	var wet string
	for i, sec := range h.Time {
		t := time.Unix(sec, 0).In(at.Location())
		if t.Before(at) || !t.Before(at.AddDate(0, 0, 1)) || h.Temp[i] == nil || h.Rain[i] == nil || h.Gust[i] == nil {
			continue
		}
		temp := *h.Temp[i]
		if len(out.Hours) == 0 {
			lo, hi = temp, temp
		}
		out.Hours = append(out.Hours, Hour{t.Format(time.RFC3339), temp, *h.Rain[i], *h.Gust[i]})
		lo, hi, gust = min(lo, temp), max(hi, temp), max(gust, *h.Gust[i])
		if t.Add(time.Hour).After(r.Now) && *h.Rain[i] > rain {
			rain, wet = *h.Rain[i], t.Format("15:04")
		}
	}
	if len(out.Hours) == 0 {
		return Result{}, ErrUnavailable
	}
	when := ""
	if wet != "" {
		when = " at " + wet
	}
	out.Facts = append(out.Facts, Fact{"forecast:" + at.Format(time.DateOnly), fmt.Sprintf("%s · %.0f–%.0f°C, peak rain chance %d%%%s, gusts to %.0f km/h · Open-Meteo", at.Format(time.DateOnly), lo, hi, rain, when, gust), fmt.Sprintf("rain=%t gust=%t frost=%t hot=%t", rain >= 60, gust >= 60, lo <= 0, hi >= 30)})
	if r.flag("warnings") {
		out.Source += " · MeteoAlarm"
		if err = warnings(ctx, &out, p, r.Now); err != nil {
			return Result{}, err
		}
	}
	return out, nil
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
		places, e := Search(ctx, r.Args["query"])
		out.Places = places
		return out, e
	}
	a, e := coordinates(r.get("point"))
	if e != nil {
		return Result{}, e
	}
	b, e := coordinates(cmp.Or(r.Args["destination"], r.get("destination")))
	if e != nil {
		return Result{}, e
	}
	mode := cmp.Or(r.get("mode"), "Walking")
	profile := map[string]string{"Walking": "foot-walking", "Driving": "driving-car", "Cycling": "cycling-regular"}[mode]
	if profile == "" || r.Secrets["apiKey"] == "" {
		return Result{}, ErrInvalid
	}
	params := url.Values{"start": {fmt.Sprintf("%f,%f", a.lon, a.lat)}, "end": {fmt.Sprintf("%f,%f", b.lon, b.lat)}}
	var res struct {
		Features []struct {
			Properties struct {
				Summary struct {
					Duration float64 `json:"duration"`
					Distance float64 `json:"distance"`
				} `json:"summary"`
			} `json:"properties"`
		} `json:"features"`
	}
	if e = get(ctx, "https://api.openrouteservice.org/v2/directions/"+profile, params, r.Secrets["apiKey"], &res); e != nil || len(res.Features) == 0 {
		return Result{}, ErrUnavailable
	}
	sum := res.Features[0].Properties.Summary
	if sum.Duration <= 0 || sum.Distance <= 0 {
		return Result{}, ErrUnavailable
	}
	out := r.result("openrouteservice.org · OpenStreetMap contributors")
	minutes := int(math.Ceil(sum.Duration / 60))
	out.Facts = append(out.Facts, Fact{"route:usual", fmt.Sprintf("%s · %.1f km · about %d min without live traffic · openrouteservice / OSM", mode, sum.Distance/1000, minutes), fmt.Sprint(minutes / 5)})
	return out, nil
}
