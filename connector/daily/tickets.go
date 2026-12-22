package daily

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Receipt layouts are based on the public Billett fixtures. Keep a strict
// projection: no customer, barcode, order reference, payment or raw message.
type Ticket struct {
	Product     string `json:"product"`
	Date        string `json:"date"`
	Origin      string `json:"origin,omitempty"`
	Destination string `json:"destination,omitempty"`
	Price       string `json:"price,omitempty"`
	Class       string `json:"class,omitempty"`
	Train       string `json:"train,omitempty"`
	Departure   string `json:"departure,omitempty"`
}

var ticketDate = regexp.MustCompile(`\b(\d\d\.\d\d\.\d{4})(?: +(\d\d:\d\d))?`)
var price = regexp.MustCompile(`(?i)\bCHF\s*([0-9]{1,5}[.,]\d\d)\b`)
var fare = regexp.MustCompile(`(?i)^(?:Sparbillett|Streckenbillett|Einzelbillett|(?:[[:alpha:]]+ )?(?:Spar)?Tageskarte(?: zum Halbtax)?|Supersaver Ticket|Point-to-Point Ticket|Saver Day Pass|Billet dégriffé|Billet de parcours|Carte journalière|Biglietto risparmio|Biglietto di percorso|City-Ticket|(?:Velo-)?Reservation)$`)
var bound = regexp.MustCompile(`(?i)(?:Nur gültig für|only valid for|valable uniquement pour|valido solo per):\s*([a-z]{1,6} ?\d{1,6})\b`)
var class = regexp.MustCompile(`(?i)^[12](?:\.|st|nd|e|a)? (?:klasse|class|classe)`)
var easy = regexp.MustCompile(`(?i)^Reise von (.+)\nnach (.+)$`)
var pdfLeg = regexp.MustCompile(`(?im)\(([a-z]{1,6} ?\d{1,6})\)\n(.+?) +\S{2}\., (\d\d\.\d\d\.\d{4}) +ab (\d\d:\d\d) Uhr[^\n]*\n(.+?) +\S{2}\., \d\d\.\d\d\.\d{4} +an \d\d:\d\d Uhr`)

func stationLabel(s string) bool {
	return safe(s) && len(s) <= 70 && !strings.ContainsAny(s, "@:/") && ticketDate.FindString(s) == ""
}
func (t *Ticket) stamp(raw, clock string) bool {
	d, e := time.ParseInLocation("02.01.2006", raw, swiss)
	if e != nil {
		return false
	}
	t.Date = d.Format(time.DateOnly)
	if t.Train != "" {
		dep, e := departureTime(t.Date + " " + clock)
		if e != nil {
			return false
		}
		t.Departure = dep.Format(time.RFC3339)
	}
	return true
}
func ParseTickets(text string) []Ticket {
	if len(text) > 256<<10 {
		return nil
	}
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if s := strings.Join(strings.Fields(line), " "); s != "" {
			lines = append(lines, s)
		}
	}
	var out []Ticket
	text = strings.Join(lines, "\n")
	for _, leg := range pdfLeg.FindAllStringSubmatch(text, 16) {
		t := Ticket{Product: "Itinerary", Train: leg[1], Origin: leg[2], Destination: leg[5]}
		if stationLabel(t.Origin) && stationLabel(t.Destination) && t.stamp(leg[3], leg[4]) {
			out = append(out, t)
		}
	}
	if len(out) > 0 {
		return out
	}
	var rideDate string
	for i, line := range lines {
		if len(out) == 16 {
			break
		}
		if strings.HasPrefix(line, "Ihre Fahrt vom ") || strings.HasPrefix(line, "Ihre Fahrten vom ") {
			rideDate = ticketDate.FindString(line)
			continue
		}
		if rideDate != "" && i+1 < len(lines) {
			if m := easy.FindStringSubmatch(line + "\n" + lines[i+1]); m != nil && stationLabel(m[1]) && stationLabel(m[2]) {
				t := Ticket{Product: "EasyRide", Origin: m[1], Destination: m[2]}
				if t.stamp(rideDate, "") {
					out = append(out, t)
				}
				continue
			}
		}
		if !fare.MatchString(line) {
			continue
		}
		t := Ticket{Product: line}
		j := i + 1
		for j < len(lines) && j < i+10 && !class.MatchString(lines[j]) && !price.MatchString(lines[j]) && !fare.MatchString(lines[j]) {
			j++
		}
		if j >= len(lines) || j >= i+10 {
			continue
		}
		route := lines[i+1 : j]
		for k, v := range route {
			if v == "Ihre Wahl:" {
				route = route[k+1:]
				break
			}
		}
		if len(route) >= 2 {
			t.Origin, t.Destination = route[0], route[len(route)-1]
			if !stationLabel(t.Origin) || !stationLabel(t.Destination) {
				continue
			}
		}
		if c := class.FindString(lines[j]); c != "" {
			t.Class = c
			j++
		}
		if j >= len(lines) {
			continue
		}
		m := price.FindStringSubmatch(lines[j])
		if m == nil {
			continue
		}
		t.Price = "CHF " + strings.ReplaceAll(m[1], ",", ".")
		tail := strings.Join(lines[j+1:min(j+7, len(lines))], "\n")
		if k := strings.Index(tail, "++ Abschnitt"); k >= 0 {
			tail = tail[:k]
		}
		if match := bound.FindStringSubmatch(tail); match != nil {
			t.Train = match[1]
		}
		stamp := ticketDate.FindStringSubmatch(tail)
		if stamp != nil && t.stamp(stamp[1], stamp[2]) {
			out = append(out, t)
		}
	}
	return out
}
func (t Ticket) Summary() string {
	parts := []string{t.Date, t.Product}
	if t.Origin != "" {
		parts = append(parts, fmt.Sprintf("%s → %s", t.Origin, t.Destination))
	}
	if t.Departure != "" {
		parts = append(parts, t.Train+" "+t.Departure[11:16])
	}
	if t.Price != "" {
		parts = append(parts, t.Price)
	}
	return strings.Join(parts, " · ")
}
