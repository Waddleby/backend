package agenttools

import "regexp"

// The worker names the cards of one turn.
var cardName = regexp.MustCompile(`^card-[1-9][0-9]?$`)

// ReadTool describes a read of a built-in connector. A field ending in ! is
// required.
type ReadTool struct{ Name, Description, Fields string }

var WeatherTools = []ReadTool{
	{"get_forecast", "Temperature, rain chance and gusts for one day (YYYY-MM-DD, default today, up to a week ahead). Uses the saved place, or place (a name, or latitude,longitude) for somewhere else.", "date place"},
}

var MapTools = []ReadTool{
	{"calculate_route", "Distance and time from origin (default the saved place) to destination. Both accept a name, an address or latitude,longitude. Omit destination for the saved route. Mode is walking, cycling, driving or transit. Transit gives only an estimate, never lines or stops.", "origin destination mode"},
	{"resolve_place", "Look up addresses, towns and places. Confirm ambiguous results. Never include private notes.", "query!"},
}
