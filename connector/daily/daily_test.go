package daily

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/widget"
)

type roundTrip func(*http.Request) string

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(r(req)))}, nil
}
func mock(t *testing.T, f roundTrip) {
	t.Helper()
	old := client
	client = &http.Client{Transport: f}
	t.Cleanup(func() { client = old })
}

func TestDailyProviders(t *testing.T) {
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	mock(t, func(req *http.Request) string {
		switch req.URL.Host {
		case "openholidaysapi.org":
			if req.URL.Query().Get("subdivisionCode") != "CH-BE" {
				t.Fatal("wrong region")
			}
			return `[{"startDate":"2027-01-02","endDate":"2027-01-02","type":"Public","temporalScope":"FullDay","regionalScope":"Regional","subdivisions":[{"code":"CH-BE"}],"name":[{"text":"Berchtold"}]},{"startDate":"2027-01-02","endDate":"2027-01-02","type":"Optional","temporalScope":"HalfDay","regionalScope":"Local","name":[{"text":"Festival"}]}]`
		case "api.open-meteo.com":
			return `{"hourly":{"time":[1798884000],"temperature_2m":[3],"precipitation_probability":[80],"wind_gusts_10m":[22],"weather_code":[73],"is_day":[1]},"daily":{"time":[1798848000],"temperature_2m_min":[-1],"temperature_2m_max":[4],"precipitation_probability_max":[80],"weather_code":[73]}}`
		case "feeds.meteoalarm.org":
			return `<feed><entry><polygon>46,7 48,7 48,8 46,8 46,7</polygon><event>Snow</event><severity>Moderate</severity><message_type>Alert</message_type><status>Actual</status><identifier>a</identifier><onset>2027-01-02T10:00:00Z</onset><expires>2027-01-02T12:00:00Z</expires></entry></feed>`
		case "api3.geo.admin.ch":
			return `{"results":[{"attrs":{"label":"<b>Bern</b>","lat":46.95,"lon":7.44,"origin":"gg25"}}]}`
		case "api.openrouteservice.org":
			if req.Header.Get("Authorization") != "fixture" || req.URL.Query().Get("start") != "7.440000,46.950000" {
				t.Fatal("wrong credential or coordinate order")
			}
			return `{"features":[{"geometry":{"coordinates":[[7.44,46.95],[7.52,47]]},"properties":{"summary":{"duration":601,"distance":830}}}]}`
		default:
			t.Fatal("unexpected host")
			return ""
		}
	})
	r := Request{Now: now, Values: map[string]any{"point": "46.95,7.44", "warnings": true, "observe": true, "region": "CH-BE", "destination": "47,7.52"}, Secrets: map[string]string{"apiKey": "fixture"}}
	result, err := maps(t.Context(), r)
	if err != nil || !strings.Contains(result.Facts[0].Text, "11 min") {
		t.Fatal(result, err)
	}
	if c := result.Card.Blocks[0].(*widget.Map).Route; c.Seconds != 601 || len(c.Path) != 2 || c.Path[1] != [2]float64{47, 7.52} {
		t.Fatal("wrong route card", c)
	}
	places, err := Search(t.Context(), "Bern")
	if err != nil || len(places) != 1 || places[0].Name != "Bern" {
		t.Fatal(places, err)
	}
	r.Secrets = nil
	result, err = forecast(t.Context(), r)
	if err != nil || len(result.Facts) != 2 || !strings.Contains(result.Facts[0].Signal, "rain=true") {
		t.Fatal(err, result)
	}
	if c := result.Card.Blocks[0].(*widget.Forecast); c.Provider != "open-meteo" || c.Hours[0].Sky != "snow" || c.Days[0].Low != -1 {
		t.Fatal("wrong weather card", c)
	}
	result, err = holidays(t.Context(), r)
	if err != nil || len(result.Facts) != 2 || !strings.HasPrefix(result.Facts[0].Key, "dayoff:") || strings.HasPrefix(result.Facts[1].Key, "dayoff:") {
		t.Fatal(err, result)
	}
	r.Values["observe"] = false
	result, err = holidays(t.Context(), r)
	if err != nil || strings.HasPrefix(result.Facts[0].Key, "dayoff:") {
		t.Fatal(result, err)
	}
}

func TestFeedAddresses(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://example.org/feed.xml": true, "https://93.184.216.34/feed": true,
		"http://example.org/feed": false, "https://user:pw@example.org/": false, "https://example.org:8443/": false, "https://localhost/": false, "https://nas/feed": false,
		"https://127.0.0.1/": false, "https://10.0.0.5/": false, "https://192.168.1.1/": false, "https://169.254.169.254/latest": false, "https://100.64.0.1/": false,
		"https://[::1]/": false, "https://[fd00::1]/": false, "https://[::ffff:10.0.0.1]/": false, "https://[64:ff9b::a00:1]/": false, "file:///etc/passwd": false, "": false,
	} {
		if _, ok := feedURL(raw); ok != want {
			t.Errorf("%q: want %t", raw, want)
		}
	}
	// A public name can still resolve to a machine at home.
	for address, want := range map[string]bool{"93.184.216.34:443": true, "10.1.2.3:443": false, "[fe80::1]:443": false, "93.184.216.34:22": false} {
		if (dialPublic("tcp", address, nil) == nil) != want {
			t.Error(address)
		}
	}
	if Validate("feeds", map[string]any{"feed": "https://example.org/a.xml", "feed2": "https://192.168.0.2/b.xml"}) == nil || Validate("feeds", map[string]any{"feed": "https://example.org/a.xml", "topics": "open source, ferry"}) != nil || Validate("feeds", map[string]any{"topics": "x"}) == nil {
		t.Error("profile validation")
	}
}
