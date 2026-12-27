package agenttools

import (
	"encoding/json/jsontext"
	"regexp"
)

// The worker names the cards of one turn.
var cardName = regexp.MustCompile(`^card-[1-9]$`)

// ReadTool describes a read of a built-in connector. A field ending in ! is
// required.
type ReadTool struct{ Name, Description, Fields string }

var WeatherTools = []ReadTool{
	{"get_forecast", "Temperature, rain chance and gusts for one day (YYYY-MM-DD, default today, up to a week ahead). Uses the saved place, or place (a name, or latitude,longitude) for somewhere else. If the owner asked about weather, show its view with show_card.", "date place"},
}

var MapTools = []ReadTool{
	{"calculate_route", "Distance and time from origin (default the saved place) to destination. Both accept a name, an address or latitude,longitude. Omit destination for the saved route. Mode is walking, cycling, driving or transit. Transit gives only an estimate, never lines or stops. If the owner asked for a route, show its view with show_card.", "origin destination mode"},
	{"resolve_place", "Look up addresses, towns and places. Confirm ambiguous results. Never include private notes. If the owner asked where something is or for places to go, show its view with show_card.", "query!"},
}

// Forecast, Route and Journeys fill a card with a provider's answer. The model picks a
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

// Journeys are the next connections between two stops.
type Journeys struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	Zone     string    `json:"zone"`
	Provider string    `json:"provider"`
	Trips    []Journey `json:"trips"`
}

type Journey struct {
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

// PictureLimit is what one card holds.
const PictureLimit = 6

// Pictures are files the server already keeps. An image the owner sent has no
// link. One from the web names its page.
type Pictures struct {
	Items []Picture `json:"items"`
}

type Picture struct {
	File    jsontext.Value `json:"file"`
	Caption string         `json:"caption,omitempty"`
	Link    string         `json:"link,omitempty"`
}
