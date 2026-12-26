package agenttools

import "regexp"

// The worker names the cards of one turn.
var cardName = regexp.MustCompile(`^card-[1-9]$`)

// Forecast and Route fill a card with a provider's answer. The model picks a
// card by its name and never supplies its content.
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

type RoutePoint struct {
	Name      string  `json:"name"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type Route struct {
	// Mode is walking, cycling, driving or transit. Transit has no line to
	// draw, only an estimated time.
	Mode     string       `json:"mode"`
	From     RoutePoint   `json:"from"`
	To       RoutePoint   `json:"to"`
	Meters   int          `json:"meters"`
	Seconds  int          `json:"seconds"`
	Provider string       `json:"provider"`
	Path     [][2]float64 `json:"path,omitempty"`
}
