package widget

import (
	"errors"
	"fmt"
	"time"
)

// Forecast and Trips have a layout of their own, because it carries meaning:
// the range of a temperature, and choosing a train.

type Forecast struct {
	Place     string  `json:"place"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Zone      string  `json:"zone"`
	// Apple's data needs its mark and a link to its sources beside it.
	Provider string         `json:"provider"`
	Now      *Weather       `json:"now,omitempty"`
	Hours    []Weather      `json:"hours,omitempty"`
	Days     []WeatherDay   `json:"days,omitempty"`
	Alerts   []WeatherAlert `json:"alerts,omitempty"`
}

type Weather struct {
	At      string  `json:"at"`
	Celsius float64 `json:"celsius"`
	Sky     string  `json:"sky"`
	Rain    int     `json:"rainPercent"`
	Wind    float64 `json:"windKmh"`
	Night   bool    `json:"night,omitzero"`
}

type WeatherDay struct {
	Date string  `json:"date"`
	Low  float64 `json:"low"`
	High float64 `json:"high"`
	Sky  string  `json:"sky"`
	Rain int     `json:"rainPercent"`
}

type WeatherAlert struct {
	Title string `json:"title"`
	Until string `json:"until,omitempty"`
	// Set by the provider. Apple requires a link to the full alert.
	Link string `json:"link,omitempty"`
}

// Trips are the next connections between two stops.
type Trips struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Zone     string `json:"zone"`
	Provider string `json:"provider"`
	Trips    []Trip `json:"trips"`
}

type Trip struct {
	Departure string `json:"departure"`
	Arrival   string `json:"arrival"`
	// The arrival with today's delays.
	Expected string `json:"expected,omitempty"`
	Platform string `json:"platform,omitempty"`
	// Where and when the first ride starts, if there is a way to walk first.
	Board     string `json:"board,omitempty"`
	BoardAt   string `json:"boardAt,omitempty"`
	Line      string `json:"line,omitempty"`
	Transfers int    `json:"transfers"`
	Delay     int    `json:"delayMinutes,omitzero"`
	Cancelled bool   `json:"cancelled,omitzero"`
	Warning   string `json:"warning,omitempty"`
}

func (*Forecast) kind() string { return "forecast" }
func (f *Forecast) clean() error {
	if f.Place = line(f.Place, 200); f.Place == "" || !onEarth(f.Latitude, f.Longitude) || f.Now == nil && len(f.Hours) == 0 && len(f.Days) == 0 {
		return errors.New("incomplete forecast")
	}
	for i := range f.Alerts {
		a := &f.Alerts[i]
		a.Title = line(a.Title, 200)
		if link := Web("", a.Link); a.Link != "" && link.clean() != nil {
			a.Link = ""
		}
	}
	return nil
}
func (f *Forecast) lines(*time.Location) (out []string) {
	if f.Now != nil {
		out = append(out, fmt.Sprintf("Now %.0f °C", f.Now.Celsius))
	}
	for _, a := range f.Alerts {
		out = append(out, "Warning: "+a.Title)
	}
	for _, d := range f.Days {
		out = append(out, fmt.Sprintf("%s %.0f to %.0f °C, rain %d%%", d.Date, d.Low, d.High, d.Rain))
	}
	return out
}

func (*Trips) kind() string { return "trips" }
func (t *Trips) clean() error {
	if t.From, t.To = line(t.From, 200), line(t.To, 200); t.From == "" || t.To == "" || len(t.Trips) == 0 {
		return errors.New("incomplete trips")
	}
	t.Trips = t.Trips[:min(len(t.Trips), maxItems)]
	for _, v := range t.Trips {
		for _, at := range []string{v.Departure, v.Arrival} {
			if _, err := time.Parse(time.RFC3339, at); err != nil {
				return err
			}
		}
	}
	return nil
}
func (t *Trips) lines(zone *time.Location) (out []string) {
	clock := func(at string) string { v, _ := time.Parse(time.RFC3339, at); return v.In(zone).Format("15:04") }
	for _, v := range t.Trips {
		state := ""
		if v.Cancelled {
			state = "cancelled"
		} else if v.Delay > 0 {
			state = fmt.Sprintf("%d min late", v.Delay)
		}
		out = append(out, Join(", ", clock(v.Departure)+" to "+clock(v.Arrival), v.Line, state))
	}
	return out
}
