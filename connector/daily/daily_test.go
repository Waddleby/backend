package daily

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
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

func TestRail(t *testing.T) {
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	mock(t, func(req *http.Request) string {
		if req.URL.Query().Get("isArrivalTime") != "1" || req.URL.Query().Get("time") != "11:50" {
			t.Fatal("arrival buffer missing")
		}
		return `{"connections":[{"from":{"station":{"name":"Bern"},"departureTimestamp":1798884000,"platform":"6","prognosis":{"platform":"8"}},"to":{"station":{"name":"Thun"},"arrivalTimestamp":1798885200,"delay":5},"products":["IC 6"],"transfers":0}]}`
	})
	r := Request{Now: now, Tool: "find_journeys", Args: map[string]string{"origin": "Bern", "destination": "Thun", "arriveBy": "2027-01-02T12:00:00+01:00"}}
	res, err := rail(t.Context(), r)
	if err != nil || len(res.Trips) != 1 || res.Trips[0].Platform != "8" || res.Trips[0].Expected == "" {
		t.Fatal(err, res)
	}
	if c := res.Card.Blocks[0].(*widget.Trips); res.Card.Title != "Bern to Thun" || c.Trips[0].Line != "IC 6" || c.Trips[0].Platform != "8" {
		t.Fatal("wrong card", c)
	}
	r.Watch = &res.Trips[0]
	if !ValidWatch(r.Watch, now) {
		t.Fatal("watch rejected")
	}
	res.Trips = nil
	res.monitor(r, now.Add(time.Hour))
	if res.Facts[0].Signal != "unknown" {
		t.Fatal("invented cancellation")
	}
}

// The way to the first stop belongs to a journey from an address.
func TestJourneyFromHome(t *testing.T) {
	mock(t, func(req *http.Request) string {
		if q := req.URL.Query(); q.Get("from") != "Bundesplatz 3, Bern" || q.Get("to") != "Sechseläutenplatz 1, Zürich" {
			t.Fatal("wrong endpoints", q)
		}
		return `{"connections":[{"from":{"station":{"name":"Bern, Bundesplatz 3"},"departureTimestamp":1798884000},"to":{"station":{"name":"Zürich, Sechseläutenplatz 1"},"arrivalTimestamp":1798888980},"products":["IC 1","S3"],"transfers":1,"sections":[
 {"departure":{"station":{"name":"Bern, Bundesplatz 3"},"departureTimestamp":1798884000},"arrival":{"station":{"name":"Bern"},"arrivalTimestamp":1798884660}},
 {"departure":{"station":{"name":"Bern"},"departureTimestamp":1798884660,"platform":"4"},"arrival":{"station":{"name":"Zürich HB"},"arrivalTimestamp":1798888080},"journey":{"category":"IC","number":"1"}}]}]}`
	})
	values := map[string]any{"home": "Bundesplatz 3, Bern", "leave": true}
	if Validate("sbb", values) != nil || Validate("sbb", map[string]any{"leave": true}) == nil {
		t.Fatal("start address")
	}
	res, err := rail(t.Context(), Request{Now: time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC), Tool: "find_journeys", Values: values, Args: map[string]string{"origin": "home", "destination": "Sechseläutenplatz 1, Zürich", "arriveBy": "2027-01-02T14:00:00+01:00"}})
	if err != nil || len(res.Trips) != 1 || res.Trips[0].Board != "Bern" || res.Trips[0].BoardAt != clock(1798884660) || res.Trips[0].Platform != "4" {
		t.Fatal(err, res.Trips)
	}
	// The platform belongs to the first stop, not to the front door.
	if j := res.Card.Blocks[0].(*widget.Trips).Trips[0]; j.Board != "Bern" || j.BoardAt != clock(1798884660) {
		t.Fatal("card hides the way to the stop", j)
	}
}

func TestOJP(t *testing.T) {
	mock(t, func(req *http.Request) string {
		body, _ := io.ReadAll(req.Body)
		if req.URL.Host != "api.opentransportdata.swiss" || req.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("unexpected OJP request")
		}
		start, end := "<OJP><OJPResponse><ServiceDelivery>", "</ServiceDelivery></OJPResponse></OJP>"
		if strings.Contains(string(body), "InitialInput") {
			name := "Bern"
			if strings.Contains(string(body), "Thun") {
				name = "Thun"
			}
			return start + "<OJPLocationInformationDelivery><PlaceResult><Place><StopPlace><StopPlaceRef>ch:1:sloid:1</StopPlaceRef><StopPlaceName><Text>" + name + "</Text></StopPlaceName></StopPlace></Place></PlaceResult></OJPLocationInformationDelivery>" + end
		}
		return start + `<OJPTripDelivery><TripResult><Trip><Leg><TimedLeg><LegBoard><PlannedQuay><Text>2</Text></PlannedQuay><EstimatedQuay><Text>5</Text></EstimatedQuay><ServiceDeparture><TimetabledTime>2027-01-02T10:00:00Z</TimetabledTime></ServiceDeparture></LegBoard><LegAlight><ServiceArrival><TimetabledTime>2027-01-02T10:20:00Z</TimetabledTime></ServiceArrival></LegAlight><Service><PublishedLineName><Text>IC 6</Text></PublishedLineName><Cancelled>true</Cancelled></Service></TimedLeg></Leg></Trip></TripResult></OJPTripDelivery>` + end
	})
	trips, e := ojpTrips(t.Context(), "fixture", "Bern", "Thun", time.Now(), false)
	if e != nil || len(trips) != 1 || trips[0].Platform != "5" || !trips[0].Cancelled {
		t.Fatal(trips, e)
	}
}

func TestTickets(t *testing.T) {
	data := "++ Abschnitt 1: Billett 1\nFictional Person\n01.01.1900\nSparbillett\nBern\nvia Olten\nZürich HB\n2. Klasse, einfache Fahrt\nCHF 22.00\nGültig:\nNur gültig für: IC1\nBern ab 07.05.2027 16:12\n++ Abschnitt 2: Billett 2\nSpartageskarte\n2. Klasse\nCHF 51.00\nGültig: 08.05.2027 00:00"
	tickets := ParseTickets(data)
	raw, _ := json.Marshal(tickets)
	if len(tickets) != 2 || tickets[0].Destination != "Zürich HB" || tickets[0].Departure == "" || tickets[1].Departure != "" || strings.Contains(string(raw), "Person") || strings.Contains(string(raw), "1900") {
		t.Fatal(string(raw))
	}
	rides := ParseTickets("Ihre Fahrten vom 03.02.2027\nReise von Bern\nnach Thun\nReise von Thun\nnach Bern")
	if len(rides) != 2 || rides[1].Departure != "" {
		t.Fatal(rides)
	}
	legs := ParseTickets("(IC 6)\nBern Fr., 07.05.2027 ab 16:12 Uhr Gleis 3\nThun Fr., 07.05.2027 an 16:36 Uhr")
	if len(legs) != 1 || legs[0].Origin != "Bern" {
		t.Fatal(legs)
	}
}

func TestPublicExamples(t *testing.T) {
	if os.Getenv("WADDLEBY_PUBLIC_EXAMPLES") != "yes" {
		t.Skip("optional public endpoint checks")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for _, v := range []struct {
		id, tool string
		fields   map[string]any
		args     map[string]string
	}{
		{"weather", "get_forecast", map[string]any{"point": "46.95,7.44", "warnings": true}, nil},
		{"maps", "resolve_place", nil, map[string]string{"query": "Bern Bahnhof"}},
		{"sbb", "find_journeys", nil, map[string]string{"origin": "Bern", "destination": "Zürich HB"}},
		{"holidays", "list_holidays", map[string]any{"region": "CH-BE"}, map[string]string{"date": "2027-01-01"}},
	} {
		res, err := Adapters[v.id].Execute(ctx, Request{Now: time.Now().In(swiss), Tool: v.tool, Values: v.fields, Args: v.args})
		t.Log(v.id, len(res.Hours), len(res.Trips), len(res.Facts), len(res.Places))
		if err != nil || len(res.Hours)+len(res.Trips)+len(res.Facts)+len(res.Places) == 0 {
			t.Error(v.id, err)
		}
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

func TestParseFeed(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	rss := `<?xml version="1.0" encoding="ISO-8859-1"?><!DOCTYPE rss [<!ENTITY x SYSTEM "file:///etc/passwd">]><rss version="2.0"><channel><title>Harbour &amp; Lake</title><link>https://example.org</link>
<item><title>F\xe4hre &lt;b&gt;resumes&lt;/b&gt; [service](https://evil.example)</title><link>https://example.org/ferry?utm_source=rss&amp;id=4</link><guid>a1</guid><pubDate>Sat, 02 Jan 2027 09:00:00 +0100</pubDate><description>&lt;p&gt;Boats &amp;amp; trains&lt;/p&gt;</description></item>
<item><title>Old</title><link>https://example.org/old</link><pubDate>Fri, 01 Dec 2026 09:00:00 +0100</pubDate></item>
<item><title>Script</title><link>javascript:alert(1)</link><pubDate>Sat, 02 Jan 2027 09:00:00 +0100</pubDate></item></channel></rss>`
	rows, err := parseFeed([]byte(strings.ReplaceAll(rss, "\\xe4", "\xe4")), "example.org", now)
	if err != nil || len(rows) != 1 || rows[0].Feed != "Harbour & Lake" || rows[0].Link != "https://example.org/ferry?id=4" || rows[0].Title != "Fähre resumes (service)(https://evil.example)" || rows[0].Summary != "Boats & trains" {
		t.Fatalf("%+v %v", rows, err)
	}
	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><title>Notes</title><entry><id>tag:1</id><title>Release 2</title><link rel="self" href="https://example.org/self"/><link rel="alternate" href="https://example.org/two"/><updated>2027-01-02T08:00:00Z</updated></entry></feed>`
	rows, err = parseFeed([]byte(atom), "example.org", now)
	if err != nil || len(rows) != 1 || rows[0].Link != "https://example.org/two" {
		t.Fatalf("%+v %v", rows, err)
	}
	if _, err := parseFeed([]byte("<html><body>Sign in</body></html>"), "example.org", now); err == nil {
		t.Fatal("accepted a web page")
	}
}

func TestArticlesCard(t *testing.T) {
	r := Request{Now: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC), Args: map[string]string{"query": "ferry"}}
	if articlesCard(r, nil) != nil {
		t.Error("card without articles")
	}
	w := articlesCard(r, []Article{{Title: "Boats resume", Feed: "Harbour", Link: "https://example.org/ferry", Published: "2027-01-02T08:00:00Z"}, {Title: "Undated", Feed: "Lake", Link: "https://example.org/lake"}})
	if err := w.Clean(); err != nil {
		t.Fatal(err)
	}
	items := w.Blocks[0].(*widget.List).Items
	if w.Summary != "2 articles about ferry" || len(items) != 2 || items[0].Value == nil || items[1].Value != nil || items[0].Link == nil || items[0].Link.URL != "https://example.org/ferry" {
		t.Fatalf("%+v %+v", w, items)
	}
}
