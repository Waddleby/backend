package daily

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"waddleby.local/waddleby/agenttools"
)

var swiss, _ = time.LoadLocation("Europe/Zurich")

const localLayout = "2006-01-02 15:04"

func departureTime(raw string) (time.Time, error) {
	t, e := time.ParseInLocation(localLayout, raw, swiss)
	// A bare clock cannot identify a departure in the repeated autumn hour.
	if e != nil || raw != t.Format(localLayout) || raw == t.Add(time.Hour).Format(localLayout) || raw == t.Add(-time.Hour).Format(localLayout) {
		return time.Time{}, ErrInvalid
	}
	return t, nil
}

type Trip struct {
	Cancelled   bool   `json:"cancelled,omitzero"`
	Origin      string `json:"origin"`
	Destination string `json:"destination"`
	Departure   string `json:"departure"`
	Arrival     string `json:"arrival"`
	Expected    string `json:"expected,omitempty"`
	Platform    string `json:"platform,omitempty"`
	Train       string `json:"train"`
	Transfers   int    `json:"transfers"`
	Delay       *int   `json:"delayMinutes,omitempty"`
	Warning     string `json:"warning,omitempty"`
	// Where the first ride starts, when the way there is part of the journey.
	Board   string `json:"board,omitempty"`
	BoardAt string `json:"boardAt,omitempty"`
}
type station struct {
	Station struct {
		Name string `json:"name"`
	} `json:"station"`
	Departure int64  `json:"departureTimestamp"`
	Arrival   int64  `json:"arrivalTimestamp"`
	Platform  string `json:"platform"`
	Delay     *int   `json:"delay"`
	Prognosis struct {
		Platform  string `json:"platform"`
		Arrival   string `json:"arrival"`
		Departure string `json:"departure"`
	} `json:"prognosis"`
}
type connection struct {
	From      station  `json:"from"`
	To        station  `json:"to"`
	Products  []string `json:"products"`
	Transfers int      `json:"transfers"`
	Sections  []struct {
		Departure station `json:"departure"`
		Arrival   station `json:"arrival"`
		Journey   *struct {
			Category string `json:"category"`
			Number   string `json:"number"`
		} `json:"journey"`
	} `json:"sections"`
}

func clock(sec int64) string { return time.Unix(sec, 0).In(swiss).Format(time.RFC3339) }
func prediction(raw string, base int64, delay *int) int64 {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05-0700"} {
		if t, e := time.Parse(layout, raw); e == nil {
			return t.Unix()
		}
	}
	if delay != nil {
		return base + int64(*delay)*60
	}
	return 0
}
func (c connection) trip() (Trip, error) {
	if c.From.Departure <= 0 || c.To.Arrival <= c.From.Departure || !safe(c.From.Station.Name) || !safe(c.To.Station.Name) {
		return Trip{}, ErrUnavailable
	}
	t := Trip{Origin: c.From.Station.Name, Destination: c.To.Station.Name, Departure: clock(c.From.Departure), Arrival: clock(c.To.Arrival), Platform: cmp.Or(c.From.Prognosis.Platform, c.From.Platform), Train: strings.Join(c.Products, " → "), Transfers: c.Transfers, Delay: c.From.Delay}
	if !safe(t.Train) {
		return Trip{}, ErrUnavailable
	}
	if sec := prediction(c.To.Prognosis.Arrival, c.To.Arrival, c.To.Delay); sec != 0 {
		t.Expected = clock(sec)
	}
	var last int64
	for _, leg := range c.Sections {
		if leg.Journey == nil {
			continue
		}
		if last == 0 && t.Board == "" && leg.Departure.Station.Name != t.Origin && safe(leg.Departure.Station.Name) {
			t.Board, t.BoardAt = leg.Departure.Station.Name, clock(leg.Departure.Departure)
			t.Platform = cmp.Or(leg.Departure.Prognosis.Platform, leg.Departure.Platform)
		}
		dep := prediction(leg.Departure.Prognosis.Departure, leg.Departure.Departure, leg.Departure.Delay)
		if last > 0 && dep > 0 && last >= dep {
			t.Warning = "Transfer at risk. Check the connection in SBB Mobile."
		}
		last = prediction(leg.Arrival.Prognosis.Arrival, leg.Arrival.Arrival, leg.Arrival.Delay)
	}
	return t, nil
}

func rail(ctx context.Context, r Request) (Result, error) {
	out := r.result("transport.opendata.ch · opentransportdata.swiss")
	if r.Tool == "list_tickets" {
		return out, nil
	}
	from, to := cmp.Or(r.Args["origin"], r.get("origin")), cmp.Or(r.Args["destination"], r.get("destination"))
	if from == "home" && r.get("home") != "" {
		from = r.get("home")
	}
	at := r.Now.In(swiss)
	watch := r.Tool == "check_journeys"
	if watch {
		if r.Watch == nil {
			return out, nil
		}
		dep, e := time.Parse(time.RFC3339, r.Watch.Departure)
		end, f := time.Parse(time.RFC3339, r.Watch.Arrival)
		if e != nil || f != nil {
			return Result{}, ErrInvalid
		}
		if !at.Before(end) || dep.After(at.Add(24*time.Hour)) {
			return out, nil
		}
		from, to = r.Watch.Origin, r.Watch.Destination
		dep = dep.In(swiss)
		at = dep
	} else {
		if from == "" || to == "" || r.Args["departAt"] != "" && r.Args["arriveBy"] != "" {
			return Result{}, ErrInvalid
		}
		if raw := cmp.Or(r.Args["departAt"], r.Args["arriveBy"]); raw != "" {
			t, e := time.Parse(time.RFC3339, raw)
			if e != nil {
				return Result{}, ErrInvalid
			}
			at = t.In(swiss)
			if r.Args["arriveBy"] != "" {
				at = at.Add(-time.Duration(r.number("buffer", 10)) * time.Minute)
			}
		}
	}
	if key := r.Secrets["ojp"]; key != "" {
		trips, e := ojpTrips(ctx, key, from, to, at, r.Args["arriveBy"] != "")
		if e != nil {
			return Result{}, e
		}
		out.Source = "opentransportdata.swiss · OJP 2.0"
		out.Trips = trips
		out.Card = journeysCard("opentransportdata.swiss", trips)
		if watch {
			out.monitor(r, at)
		}
		return out, nil
	}
	q := url.Values{"from": {from}, "to": {to}, "date": {at.Format(time.DateOnly)}, "time": {at.Format("15:04")}, "walkingSpeed": {strconv.Itoa(r.number("walking", 5))}, "limit": {"5"}}
	if r.Args["arriveBy"] != "" {
		q.Set("isArrivalTime", "1")
	}
	var data struct {
		Connections []connection `json:"connections"`
	}
	if err := get(ctx, "https://transport.opendata.ch/v1/connections", q, "", &data); err != nil || data.Connections == nil {
		return Result{}, ErrUnavailable
	}
	for _, c := range data.Connections {
		t, err := c.trip()
		if err != nil {
			continue
		}
		if r.Args["arriveBy"] != "" && c.To.Arrival > at.Unix() {
			continue
		}
		out.Trips = append(out.Trips, t)
	}
	out.Card = journeysCard("transport.opendata.ch", out.Trips)
	if watch {
		out.monitor(r, at)
	}
	return out, nil
}

// journeysCard lists the connections by departure. The rows describe them to a
// client that cannot draw the card.
func journeysCard(provider string, trips []Trip) *agenttools.Panel {
	if len(trips) == 0 {
		return nil
	}
	from, to := trips[0].Origin, trips[0].Destination
	list := &agenttools.Journeys{From: from, To: to, Zone: swiss.String(), Provider: provider}
	card := &agenttools.Panel{Kind: "journeys", Title: from + " to " + to, Journeys: list}
	for _, t := range trips {
		departure, e := time.Parse(time.RFC3339, t.Departure)
		arrival, f := time.Parse(time.RFC3339, t.Arrival)
		if e != nil || f != nil {
			continue
		}
		j := agenttools.Journey{Departure: t.Departure, Arrival: t.Arrival, Expected: t.Expected, Platform: t.Platform, Board: t.Board, BoardAt: t.BoardAt, Line: t.Train, Transfers: t.Transfers, Cancelled: t.Cancelled, Warning: t.Warning}
		if t.Delay != nil {
			j.Delay = *t.Delay
		}
		list.Trips = append(list.Trips, j)
		detail := "arrives " + arrival.In(swiss).Format("15:04")
		if t.Train != "" {
			detail += ", " + t.Train
		}
		if t.Cancelled {
			detail += ", cancelled"
		} else if j.Delay > 0 {
			detail += fmt.Sprintf(", %d min late", j.Delay)
		}
		card.Rows = append(card.Rows, agenttools.PanelRow{Label: departure.In(swiss).Format("15:04"), Detail: detail})
	}
	if len(card.Rows) == 0 {
		return nil
	}
	return card
}

func (out *Result) monitor(r Request, dep time.Time) {
	key := "journey:" + dep.Format(time.RFC3339)
	wanted := r.Watch.Train
	i := slices.IndexFunc(out.Trips, func(t Trip) bool {
		return t.Departure == dep.Format(time.RFC3339) && (wanted == "" || wanted == t.Train)
	})
	if i < 0 {
		out.Facts = append(out.Facts, Fact{key, "Watched journey could not be confirmed. Check SBB Mobile. Cancellation is unverified.", "unknown"})
		return
	}
	t := out.Trips[i]
	end, _ := time.Parse(time.RFC3339, cmp.Or(t.Expected, t.Arrival))
	if !end.After(r.Now) {
		return
	}
	status := "live timing unknown"
	if t.Delay != nil {
		status = fmt.Sprintf("departure delay %d min", *t.Delay)
	}
	if t.Warning != "" {
		status = t.Warning
	}
	platform := ""
	if t.Platform != "" {
		platform = " · platform " + t.Platform
	}
	eta := ""
	if t.Expected != "" {
		eta = " · ETA " + t.Expected[11:16]
	}
	signal := t.Train + platform + status + eta
	if t.Warning == "" && t.Delay != nil && *t.Delay >= 0 && *t.Delay < 3 && (t.Expected == "" || t.Expected == t.Arrival) {
		signal = t.Train + platform + "normal"
	}
	if dep.After(r.Now) && dep.Sub(r.Now) <= time.Duration(r.number("buffer", 10))*time.Minute {
		signal += " · departure soon"
		status += " · departure soon"
	}
	text := fmt.Sprintf("%s %s %s → %s%s · %s%s", dep.Format("02 Jan 15:04"), t.Train, t.Origin, t.Destination, platform, status, eta)
	if t.Warning != "" || t.Delay != nil && *t.Delay >= 5 {
		i := slices.IndexFunc(out.Trips, func(other Trip) bool {
			departure, _ := time.Parse(time.RFC3339, other.Departure)
			return !other.Cancelled && other.Warning == "" && other.Departure != t.Departure && departure.After(r.Now)
		})
		if i >= 0 {
			other := out.Trips[i]
			text += " · Alternative " + other.Train + " " + other.Departure[11:16] + " (check fare)"
		}
	}
	out.Facts = append(out.Facts, Fact{key, text, signal})
}

func ValidWatch(t *Trip, now time.Time) bool {
	if t == nil || t.Cancelled || !stationLabel(t.Origin) || !stationLabel(t.Destination) || !safe(t.Train) || len(t.Train) > 70 || len(t.Platform) > 16 || len(t.Warning) > 100 || len(t.Board) > 128 || len(t.BoardAt) > 40 || t.Transfers < 0 || t.Transfers > 20 {
		return false
	}
	dep, e := time.Parse(time.RFC3339, t.Departure)
	end, f := time.Parse(time.RFC3339, t.Arrival)
	if t.Expected != "" {
		if _, err := time.Parse(time.RFC3339, t.Expected); err != nil {
			return false
		}
	}
	return e == nil && f == nil && dep.After(now) && dep.Before(now.AddDate(0, 6, 1)) && end.After(dep) && end.Before(dep.Add(24*time.Hour))
}
