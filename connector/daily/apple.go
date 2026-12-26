package daily

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/applekey"
)

// Apple answers weather and map questions with the operator's developer key.
// Without one, the adapters use their open services.
type Apple struct {
	Key *applekey.Key
	// Service is the WeatherKit service ID.
	Service string

	mu     sync.Mutex
	access string
	until  time.Time
}

const appleWeather, appleMaps = "https://weatherkit.apple.com/api/v1/weather/", "https://maps-api.apple.com/v1/"

func (a *Apple) weatherToken(now time.Time) (string, error) {
	return a.Key.Sign(map[string]string{"id": a.Key.Team + "." + a.Service}, map[string]any{"sub": a.Service, "iat": now.Unix(), "exp": now.Add(20 * time.Minute).Unix()})
}

// MapToken lets a browser draw Apple's map on this origin for a short time.
func (a *Apple) MapToken(now time.Time, origin string) (string, time.Time, error) {
	until := now.Add(30 * time.Minute)
	claims := map[string]any{"iat": now.Unix(), "exp": until.Unix(), "scope": "mapkit_js"}
	if origin != "" {
		claims["origin"] = origin
	}
	token, err := a.Key.Sign(map[string]string{"typ": "JWT"}, claims)
	return token, until, err
}

// maps reads the Maps Server API. Its access token lasts half an hour.
func (a *Apple) maps(ctx context.Context, path string, q url.Values, v any) error {
	a.mu.Lock()
	access, now := a.access, time.Now()
	if !now.Before(a.until) {
		access = ""
	}
	a.mu.Unlock()
	if access == "" {
		signed, err := a.Key.Sign(map[string]string{"typ": "JWT"}, map[string]any{"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "scope": "server_api"})
		if err != nil {
			return ErrUnavailable
		}
		var grant struct {
			Access  string `json:"accessToken"`
			Seconds int    `json:"expiresInSeconds"`
		}
		if err = get(ctx, appleMaps+"token", nil, "Bearer "+signed, &grant); err != nil || grant.Access == "" {
			return ErrUnavailable
		}
		access = grant.Access
		a.mu.Lock()
		a.access, a.until = access, now.Add(time.Duration(grant.Seconds)*time.Second-time.Minute)
		a.mu.Unlock()
	}
	return get(ctx, appleMaps+path, q, "Bearer "+access, v)
}

type applePlace struct {
	Name  string   `json:"name"`
	Lines []string `json:"formattedAddressLines"`
	Where *struct {
		Lat float64 `json:"latitude"`
		Lon float64 `json:"longitude"`
	} `json:"coordinate"`
	Country string `json:"countryCode"`
	Address struct {
		Locality string `json:"locality"`
	} `json:"structuredAddress"`
}

func (p applePlace) label() string {
	// The last line names the country.
	address := strings.Join(p.Lines[:max(0, len(p.Lines)-1)], ", ")
	if p.Name != "" && !strings.Contains(address, p.Name) {
		return strings.TrimSuffix(p.Name+", "+address, ", ")
	}
	return cmp.Or(address, p.Name)
}

// Places searches without a hint about where the owner is.
func (a *Apple) Places(ctx context.Context, query string) ([]Place, error) {
	if !safe(query) {
		return nil, ErrInvalid
	}
	return a.search(ctx, query, nil)
}

func (a *Apple) search(ctx context.Context, query string, near *pointPair) ([]Place, error) {
	q := url.Values{"q": {query}, "lang": {"en-GB"}}
	if near != nil {
		q.Set("searchLocation", near.String())
	}
	var page struct {
		Results []applePlace `json:"results"`
	}
	if err := a.maps(ctx, "search", q, &page); err != nil {
		return nil, err
	}
	var places []Place
	for _, v := range page.Results {
		if name := v.label(); v.Where != nil && safe(name) && len(places) < 6 {
			places = append(places, Place{name, pointPair{v.Where.Lat, v.Where.Lon}.String(), "place"})
		}
	}
	return places, nil
}

// where names a point and its country, which Apple needs for local warnings.
func (a *Apple) where(ctx context.Context, p pointPair) (name, country string) {
	var page struct {
		Results []applePlace `json:"results"`
	}
	if a.maps(ctx, "reverseGeocode", url.Values{"loc": {p.String()}, "lang": {"en-GB"}}, &page) != nil || len(page.Results) == 0 {
		return "", ""
	}
	return page.Results[0].Address.Locality, page.Results[0].Country
}

func (a *Apple) forecast(ctx context.Context, p pointPair, from time.Time, country string) (*agenttools.Forecast, error) {
	signed, err := a.weatherToken(time.Now())
	if err != nil {
		return nil, ErrUnavailable
	}
	sets := "currentWeather,forecastHourly,forecastDaily"
	q := url.Values{"timezone": {from.Location().String()}, "hourlyStart": {from.UTC().Format(time.RFC3339)}, "hourlyEnd": {from.AddDate(0, 0, 2).UTC().Format(time.RFC3339)}}
	if country != "" {
		q.Set("countryCode", country)
		sets += ",weatherAlerts"
	}
	q.Set("dataSets", sets)
	type hour struct {
		At     time.Time `json:"asOf"`
		Start  time.Time `json:"forecastStart"`
		Code   string    `json:"conditionCode"`
		Temp   *float64  `json:"temperature"`
		Rain   float64   `json:"precipitationChance"`
		Wind   float64   `json:"windSpeed"`
		Gust   float64   `json:"windGust"`
		Bright *bool     `json:"daylight"`
	}
	var page struct {
		Now    *hour `json:"currentWeather"`
		Hourly struct {
			Hours []hour `json:"hours"`
		} `json:"forecastHourly"`
		Daily struct {
			Days []struct {
				Start time.Time `json:"forecastStart"`
				Code  string    `json:"conditionCode"`
				High  float64   `json:"temperatureMax"`
				Low   float64   `json:"temperatureMin"`
				Rain  float64   `json:"precipitationChance"`
			} `json:"days"`
		} `json:"forecastDaily"`
		Alerts struct {
			Alerts []struct {
				Title string    `json:"description"`
				Until time.Time `json:"expireTime"`
				Ends  time.Time `json:"eventEndTime"`
				Link  string    `json:"detailsUrl"`
			} `json:"alerts"`
		} `json:"weatherAlerts"`
	}
	if err = get(ctx, fmt.Sprintf("%sen/%.4f/%.4f", appleWeather, p.lat, p.lon), q, "Bearer "+signed, &page); err != nil {
		return nil, err
	}
	zone := from.Location()
	read := func(h hour, at time.Time) agenttools.Weather {
		return agenttools.Weather{At: at.In(zone).Format(time.RFC3339), Celsius: round(*h.Temp), Sky: appleSky(h.Code), Rain: percent(h.Rain), Wind: round(max(h.Wind, h.Gust)), Night: h.Bright != nil && !*h.Bright}
	}
	f := &agenttools.Forecast{Latitude: p.lat, Longitude: p.lon, Zone: zone.String(), Provider: "apple"}
	if n := page.Now; n != nil && n.Temp != nil {
		now := read(*n, n.At)
		f.Now = &now
	}
	for _, h := range page.Hourly.Hours {
		if h.Temp != nil && len(f.Hours) < 50 {
			f.Hours = append(f.Hours, read(h, h.Start))
		}
	}
	for _, d := range page.Daily.Days {
		if len(f.Days) < 10 {
			f.Days = append(f.Days, agenttools.WeatherDay{Date: d.Start.In(zone).Format(time.DateOnly), Low: round(d.Low), High: round(d.High), Sky: appleSky(d.Code), Rain: percent(d.Rain)})
		}
	}
	for _, w := range page.Alerts.Alerts {
		link, e := url.Parse(w.Link)
		if e != nil || link.Scheme != "https" || !strings.HasSuffix("."+link.Hostname(), ".apple.com") || !safe(w.Title) || len(f.Alerts) >= 4 {
			continue
		}
		until := w.Ends
		if until.IsZero() {
			until = w.Until
		}
		f.Alerts = append(f.Alerts, agenttools.WeatherAlert{Title: w.Title, Until: until.In(zone).Format(time.RFC3339), Link: w.Link})
	}
	if len(f.Hours) == 0 {
		return nil, ErrUnavailable
	}
	return f, nil
}

func (a *Apple) route(ctx context.Context, from, to pointPair, mode string) (*agenttools.Route, error) {
	out := &agenttools.Route{Mode: mode, Provider: "apple"}
	if mode == "transit" {
		var page struct {
			ETAs []struct {
				Meters  int `json:"distanceMeters"`
				Seconds int `json:"expectedTravelTimeSeconds"`
			} `json:"etas"`
		}
		if err := a.maps(ctx, "etas", url.Values{"origin": {from.String()}, "destinations": {to.String()}, "transportType": {"Transit"}}, &page); err != nil || len(page.ETAs) == 0 || page.ETAs[0].Seconds <= 0 {
			return nil, ErrUnavailable
		}
		out.Meters, out.Seconds = page.ETAs[0].Meters, page.ETAs[0].Seconds
		return out, nil
	}
	kind := map[string]string{"walking": "Walking", "cycling": "Cycling", "driving": "Automobile"}[mode]
	var page struct {
		Routes []struct {
			Meters  int   `json:"distanceMeters"`
			Seconds int   `json:"durationSeconds"`
			Steps   []int `json:"stepIndexes"`
		} `json:"routes"`
		Steps []struct {
			Path int `json:"stepPathIndex"`
		} `json:"steps"`
		Paths [][]struct {
			Lat float64 `json:"latitude"`
			Lon float64 `json:"longitude"`
		} `json:"stepPaths"`
	}
	if err := a.maps(ctx, "directions", url.Values{"origin": {from.String()}, "destination": {to.String()}, "transportType": {kind}}, &page); err != nil || len(page.Routes) == 0 || page.Routes[0].Seconds <= 0 {
		return nil, ErrUnavailable
	}
	best := page.Routes[0]
	out.Meters, out.Seconds = best.Meters, best.Seconds
	var line []pointPair
	for _, i := range best.Steps {
		if i < 0 || i >= len(page.Steps) || page.Steps[i].Path < 0 || page.Steps[i].Path >= len(page.Paths) {
			return nil, ErrUnavailable
		}
		for _, p := range page.Paths[page.Steps[i].Path] {
			line = append(line, pointPair{p.Lat, p.Lon})
		}
	}
	out.Path = drawing(line)
	return out, nil
}

func round(v float64) float64      { return math.Round(v*10) / 10 }
func percent(v float64) int        { return int(math.Round(min(max(v, 0), 1) * 100)) }
func (p pointPair) String() string { return fmt.Sprintf("%.6f,%.6f", p.lat, p.lon) }

// drawing keeps a route's shape with few enough points for a message.
func drawing(line []pointPair) [][2]float64 {
	const limit = 400
	for tolerance := 0.00002; len(line) > limit; tolerance *= 2 {
		line = simplify(line, tolerance)
	}
	out := make([][2]float64, len(line))
	for i, p := range line {
		out[i] = [2]float64{math.Round(p.lat*1e5) / 1e5, math.Round(p.lon*1e5) / 1e5}
	}
	return out
}

// simplify drops points closer than the tolerance to the line between their
// neighbours (Douglas-Peucker). Longitudes shrink towards the poles.
func simplify(line []pointPair, tolerance float64) []pointPair {
	if len(line) < 3 {
		return line
	}
	a, b := line[0], line[len(line)-1]
	scale := math.Cos(a.lat * math.Pi / 180)
	dx, dy := (b.lon-a.lon)*scale, b.lat-a.lat
	far, at := 0.0, 0
	for i, p := range line[1 : len(line)-1] {
		x, y := (p.lon-a.lon)*scale, p.lat-a.lat
		d := math.Hypot(x, y)
		if length := math.Hypot(dx, dy); length > 0 {
			t := min(max((x*dx+y*dy)/(length*length), 0), 1)
			d = math.Hypot(x-t*dx, y-t*dy)
		}
		if d > far {
			far, at = d, i+1
		}
	}
	if far <= tolerance {
		return []pointPair{a, b}
	}
	left := simplify(line[:at+1], tolerance)
	return append(left[:len(left)-1:len(left)-1], simplify(line[at:], tolerance)...)
}

// Clients draw one icon per sky, so both providers use the same few names.
func appleSky(code string) string {
	switch code {
	case "Clear", "MostlyClear", "Hot", "Frigid":
		return "clear"
	case "PartlyCloudy", "SunShowers", "SunFlurries":
		return "partly_cloudy"
	case "Foggy", "Haze", "Smoky", "BlowingDust":
		return "fog"
	case "Drizzle":
		return "drizzle"
	case "Rain", "HeavyRain", "ScatteredShowers", "Showers":
		return "rain"
	case "Snow", "HeavySnow", "Flurries", "Blizzard", "BlowingSnow", "SnowShowers", "ScatteredSnowShowers":
		return "snow"
	case "Sleet", "Hail", "FreezingRain", "FreezingDrizzle", "WintryMix", "MixedRainAndSleet", "MixedRainAndSnow", "MixedRainfall", "MixedSnowAndSleet":
		return "sleet"
	case "Thunderstorms", "IsolatedThunderstorms", "ScatteredThunderstorms", "StrongStorms", "SevereThunderstorm", "Thunderstorm", "Tornado", "Hurricane", "TropicalStorm":
		return "thunderstorm"
	case "Breezy", "Windy":
		return "wind"
	}
	return "cloudy"
}
