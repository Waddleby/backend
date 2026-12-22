package daily

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"
)

// A key selects the official transport service. Never send a failed query
// on to a different provider, even when that provider needs no credentials.
func ojp(ctx context.Context, key, operation, body string, out any) error {
	stamp := time.Now().UTC().Format(time.RFC3339)
	payload := fmt.Sprintf(`<OJP xmlns="http://www.vdv.de/ojp" xmlns:siri="http://www.siri.org.uk/siri" version="2.0"><OJPRequest><siri:ServiceRequest>
<siri:RequestTimestamp>%[1]s</siri:RequestTimestamp><siri:RequestorRef>Waddleby</siri:RequestorRef>
<OJP%[2]sRequest><siri:RequestTimestamp>%[1]s</siri:RequestTimestamp><siri:MessageIdentifier>%[3]s</siri:MessageIdentifier>%[4]s</OJP%[2]sRequest>
</siri:ServiceRequest></OJPRequest></OJP>`, stamp, operation, rand.Text(), body)
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.opentransportdata.swiss/ojp20", strings.NewReader(payload))
	if err != nil {
		return ErrInvalid
	}
	req.Header.Set("Content-Type", "application/xml")
	req.Header.Set("Authorization", "Bearer "+key)
	raw, err := request(req)
	if err != nil || xml.Unmarshal(raw, out) != nil {
		return ErrUnavailable
	}
	return nil
}

type stop struct {
	ID   string `xml:"StopPlaceRef"`
	Name string `xml:"StopPlaceName>Text"`
}

func ojpStop(ctx context.Context, key, name string) (stop, error) {
	var data struct {
		Stops []stop `xml:"OJPResponse>ServiceDelivery>OJPLocationInformationDelivery>PlaceResult>Place>StopPlace"`
	}
	body := "<InitialInput><Name>" + html.EscapeString(name) + "</Name></InitialInput><Restrictions><Type>stop</Type><NumberOfResults>5</NumberOfResults></Restrictions>"
	if err := ojp(ctx, key, "LocationInformation", body, &data); err != nil {
		return stop{}, err
	}
	var match stop
	for _, s := range data.Stops {
		if s.ID != "" && strings.EqualFold(s.Name, name) {
			if match.ID != "" && match.ID != s.ID {
				return stop{}, ErrInvalid
			}
			match = s
		}
	}
	if match.ID == "" {
		return stop{}, ErrInvalid
	}
	return match, nil
}

type ojpLeg struct {
	Dep       time.Time `xml:"LegBoard>ServiceDeparture>TimetabledTime"`
	Arr       time.Time `xml:"LegAlight>ServiceArrival>TimetabledTime"`
	ActualDep time.Time `xml:"LegBoard>ServiceDeparture>EstimatedTime"`
	ActualArr time.Time `xml:"LegAlight>ServiceArrival>EstimatedTime"`
	Planned   string    `xml:"LegBoard>PlannedQuay>Text"`
	Estimated string    `xml:"LegBoard>EstimatedQuay>Text"`
	Line      string    `xml:"Service>PublishedLineName>Text"`
	Number    string    `xml:"Service>TrainNumber"`
	Cancelled bool      `xml:"Service>Cancelled"`
}
type ojpRoute struct {
	Legs []ojpLeg `xml:"Leg>TimedLeg"`
}

func ojpTrips(ctx context.Context, key, from, to string, at time.Time, arrive bool) ([]Trip, error) {
	a, err := ojpStop(ctx, key, from)
	if err != nil {
		return nil, err
	}
	b, err := ojpStop(ctx, key, to)
	if err != nil {
		return nil, err
	}
	place := func(s stop, stamp bool) string {
		part := "<PlaceRef><StopPlaceRef>" + html.EscapeString(s.ID) + "</StopPlaceRef><Name><Text>" + html.EscapeString(s.Name) + "</Text></Name></PlaceRef>"
		if stamp {
			part += "<DepArrTime>" + at.UTC().Format(time.RFC3339) + "</DepArrTime>"
		}
		return part
	}
	body := "<Origin>" + place(a, !arrive) + "</Origin><Destination>" + place(b, arrive) + "</Destination><Params><NumberOfResults>5</NumberOfResults><UseRealtimeData>explanatory</UseRealtimeData></Params>"
	var data struct {
		Routes []ojpRoute `xml:"OJPResponse>ServiceDelivery>OJPTripDelivery>TripResult>Trip"`
	}
	if err := ojp(ctx, key, "Trip", body, &data); err != nil {
		return nil, err
	}
	var trips []Trip
	for _, v := range data.Routes {
		if len(v.Legs) == 0 {
			continue
		}
		first, last := v.Legs[0], v.Legs[len(v.Legs)-1]
		if first.Dep.IsZero() || !last.Arr.After(first.Dep) || arrive && last.Arr.After(at) {
			continue
		}
		trip := Trip{Origin: a.Name, Destination: b.Name, Departure: clock(first.Dep.Unix()), Arrival: clock(last.Arr.Unix()), Platform: first.Planned, Transfers: len(v.Legs) - 1}
		if first.Estimated != "" {
			trip.Platform = first.Estimated
		}
		if !first.ActualDep.IsZero() {
			delay := int(first.ActualDep.Sub(first.Dep).Minutes())
			trip.Delay = &delay
		}
		if !last.ActualArr.IsZero() {
			trip.Expected = clock(last.ActualArr.Unix())
		}
		names := []string{}
		var prev time.Time
		for _, l := range v.Legs {
			line := l.Line
			if line == "" {
				line = l.Number
			}
			if line != "" {
				names = append(names, line)
			}
			if !prev.IsZero() && !l.ActualDep.IsZero() && !prev.Before(l.ActualDep) {
				trip.Warning = "Transfer at risk. Check SBB Mobile."
			}
			if l.Cancelled {
				trip.Cancelled = true
			}
			prev = l.ActualArr
		}
		if trip.Cancelled {
			trip.Warning = "Cancelled service reported by opentransportdata.swiss."
		}
		trip.Train = strings.Join(names, " → ")
		if safe(trip.Train) {
			trips = append(trips, trip)
		}
	}
	if len(trips) == 0 {
		return nil, ErrUnavailable
	}
	return trips, nil
}
