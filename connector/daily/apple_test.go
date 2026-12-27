package daily

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/applekey"
	"waddleby.local/waddleby/widget"
)

func testApple(t *testing.T) *Apple {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(private)
	key, err := applekey.Parse("TEAM", "KEY", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	if err != nil {
		t.Fatal(err)
	}
	return &Apple{Key: key, Service: "org.example.weather"}
}

func claims(t *testing.T, header string) (head, body map[string]any) {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(header, "Bearer "), ".")
	if len(parts) != 3 {
		t.Fatal("not a signed token")
	}
	for i, v := range []*map[string]any{&head, &body} {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[i])
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
	return head, body
}

func TestAppleProviders(t *testing.T) {
	now := time.Date(2027, 1, 2, 9, 20, 0, 0, time.UTC)
	tokens := 0
	mock(t, func(req *http.Request) string {
		q, auth := req.URL.Query(), req.Header.Get("Authorization")
		if req.URL.Host == "weatherkit.apple.com" {
			head, body := claims(t, auth)
			if head["id"] != "TEAM.org.example.weather" || body["sub"] != "org.example.weather" || body["iss"] != "TEAM" {
				t.Error("wrong weather token", head, body)
			}
			if req.URL.Path != "/api/v1/weather/en/47.0500/8.3100" || q.Get("countryCode") != "CH" || !strings.Contains(q.Get("dataSets"), "weatherAlerts") {
				t.Error("wrong weather request", req.URL)
			}
			hours := []string{}
			for h := range 48 {
				hours = append(hours, fmt.Sprintf(`{"forecastStart":%q,"conditionCode":"HeavyRain","temperature":%d,"precipitationChance":0.7,"windSpeed":10,"windGust":31}`, now.Truncate(24*time.Hour).Add(time.Duration(h)*time.Hour).Format(time.RFC3339), h%10))
			}
			return `{"currentWeather":{"asOf":"2027-01-02T09:20:00Z","conditionCode":"MostlyCloudy","temperature":4.26,"windSpeed":8,"daylight":true},
 "forecastHourly":{"hours":[` + strings.Join(hours, ",") + `]},
 "forecastDaily":{"days":[{"forecastStart":"2027-01-02T00:00:00Z","conditionCode":"Snow","temperatureMax":5,"temperatureMin":-2,"precipitationChance":0.8}]},
 "weatherAlerts":{"alerts":[{"description":"Storm","expireTime":"2027-01-03T00:00:00Z","detailsUrl":"https://weatherkit.apple.com/alertDetails/a"},{"description":"Copy","expireTime":"2027-01-03T00:00:00Z","detailsUrl":"https://apple.com.example.org/a"}]}}`
		}
		if req.URL.Path == "/v1/token" {
			tokens++
			if _, body := claims(t, auth); body["scope"] != "server_api" {
				t.Error("wrong map token", body)
			}
			return `{"accessToken":"access","expiresInSeconds":1800}`
		}
		if auth != "Bearer access" {
			t.Error("missing access token")
		}
		const place = `{"results":[{"coordinate":{"latitude":47.05,"longitude":8.31},"name":"Luzern","formattedAddressLines":["6003 Luzern","Switzerland"],"countryCode":"CH","structuredAddress":{"locality":"Luzern"}}]}`
		switch req.URL.Path {
		case "/v1/search":
			if q.Get("q") != "Luzern" || q.Get("searchLocation") != "46.950000,7.440000" {
				t.Error("wrong search", q)
			}
			return place
		case "/v1/reverseGeocode":
			return place
		case "/v1/directions":
			if q.Get("origin") != "46.950000,7.440000" || q.Get("transportType") != "Automobile" {
				t.Error("wrong directions", q)
			}
			return `{"routes":[{"distanceMeters":111000,"durationSeconds":4500,"stepIndexes":[0,2]}],"steps":[{"stepPathIndex":0},{"stepPathIndex":0},{"stepPathIndex":1}],
 "stepPaths":[[{"latitude":46.95,"longitude":7.44}],[{"latitude":47,"longitude":8},{"latitude":47.05,"longitude":8.31}]]}`
		case "/v1/etas":
			return `{"etas":[{"distanceMeters":95000,"expectedTravelTimeSeconds":3900}]}`
		}
		t.Error("unexpected request", req.URL)
		return ""
	})
	r := Request{Now: now, Name: "Home", Apple: testApple(t), Values: map[string]any{"point": "46.95,7.44", "mode": "Driving"}, Args: map[string]string{"place": "Luzern"}}
	res, err := forecast(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	c := res.Card.Blocks[0].(*widget.Forecast)
	if c.Provider != "apple" || c.Place != "Luzern" || len(c.Hours) != 24 || c.Now.Celsius != 4.3 || c.Now.Sky != "cloudy" || c.Hours[0].At != "2027-01-02T09:00:00Z" || c.Hours[0].Rain != 70 || c.Hours[0].Wind != 31 || c.Days[0].Sky != "snow" {
		t.Fatal("wrong card", c, c.Now)
	}
	if len(c.Alerts) != 1 || !strings.HasPrefix(res.Facts[0].Text, "Luzern · 2027-01-02 · 0–9°C") || len(res.Hours) != 24 {
		t.Fatal("wrong facts", c.Alerts, res.Facts, len(res.Hours))
	}
	r.Args = map[string]string{"destination": "Luzern"}
	res, err = maps(t.Context(), r)
	if err != nil || res.Card.Blocks[0].(*widget.Map).Route.From.Name != "Home" || res.Card.Blocks[0].(*widget.Map).Route.To.Latitude != 47.05 || len(res.Card.Blocks[0].(*widget.Map).Route.Path) != 3 || !strings.Contains(res.Facts[0].Text, "111.0 km · about 75 min") {
		t.Fatal(err, res)
	}
	r.Args["mode"] = "transit"
	if res, err = maps(t.Context(), r); err != nil || res.Card.Blocks[0].(*widget.Map).Route.Path != nil || res.Card.Blocks[0].(*widget.Map).Route.Seconds != 3900 {
		t.Fatal(err, res)
	}
	r.Tool, r.Args = "resolve_place", map[string]string{"query": "Luzern"}
	if res, err = maps(t.Context(), r); err != nil || res.Card.Title != "Luzern" || res.Card.Blocks[0].(*widget.Map).Places[0].Latitude != 47.05 {
		t.Fatal("wrong places card", err, res.Card)
	}
	r.Tool = ""
	if tokens != 1 {
		t.Fatal("access token not reused", tokens)
	}
	r.Apple = nil
	if _, err = maps(t.Context(), r); err != ErrInvalid {
		t.Fatal("transit without Apple", err)
	}
}

func TestDrawingKeepsTheShape(t *testing.T) {
	var line []pointPair
	for i := range 20000 {
		x := float64(i) / 20000
		line = append(line, pointPair{47 + 0.1*math.Sin(6*x), 8 + x})
	}
	path := drawing(line)
	if len(path) > 400 || len(path) < 20 || path[0] != [2]float64{47, 8} || math.Abs(path[len(path)-1][1]-9) > 1e-3 {
		t.Fatal(len(path), path[0])
	}
	for _, p := range path {
		if math.Abs(p[0]-(47+0.1*math.Sin(6*(p[1]-8)))) > 1e-4 {
			t.Fatal("point left the line", p)
		}
	}
}
