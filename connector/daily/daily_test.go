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
			return `{"hourly":{"time":[1798884000],"temperature_2m":[3],"precipitation_probability":[80],"wind_gusts_10m":[22]}}`
		case "feeds.meteoalarm.org":
			return `<feed><entry><polygon>46,7 48,7 48,8 46,8 46,7</polygon><event>Snow</event><severity>Moderate</severity><message_type>Alert</message_type><status>Actual</status><identifier>a</identifier><onset>2027-01-02T10:00:00Z</onset><expires>2027-01-02T12:00:00Z</expires></entry></feed>`
		case "api3.geo.admin.ch":
			return `{"results":[{"attrs":{"label":"<b>Bern</b>","lat":46.95,"lon":7.44,"origin":"gg25"}}]}`
		case "api.openrouteservice.org":
			if req.Header.Get("Authorization") != "fixture" || req.URL.Query().Get("start") != "7.440000,46.950000" {
				t.Fatal("wrong credential or coordinate order")
			}
			return `{"features":[{"properties":{"summary":{"duration":601,"distance":830}}}]}`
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
	places, err := Search(t.Context(), "Bern")
	if err != nil || len(places) != 1 || places[0].Name != "Bern" {
		t.Fatal(places, err)
	}
	r.Secrets = nil
	result, err = forecast(t.Context(), r)
	if err != nil || len(result.Facts) != 2 || !strings.Contains(result.Facts[0].Signal, "rain=true") {
		t.Fatal(err, result)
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
