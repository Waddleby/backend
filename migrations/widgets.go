package migrations

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/widget"
)

// panel is a card as it was stored before migration 167.
type panel struct {
	agenttools.Panel `json:",embed"`
	Weather          *widget.Forecast         `json:"weather"`
	Route            *widget.Route            `json:"route"`
	Journeys         *widget.Trips            `json:"journeys"`
	Thread           *agenttools.CodingThread `json:"thread"`
	Pictures         *widget.Pictures         `json:"pictures"`
}

// convert uses the functions that make new cards, so an old one keeps all of
// its data. Anything it does not know becomes a title with its rows.
func (p panel) convert() *widget.Widget {
	var w *widget.Widget
	switch {
	case p.Weather != nil:
		w = widget.ForForecast(*p.Weather)
	case p.Route != nil:
		w = widget.ForRoute(*p.Route)
	case p.Journeys != nil:
		w = widget.ForTrips(*p.Journeys)
	case p.Thread != nil:
		w = p.Thread.Widget()
	case p.Pictures != nil:
		w = widget.ForPictures(strings.TrimPrefix(p.Title, "Images from "), *p.Pictures)
	case p.Panel.Valid():
		w = p.Panel.Widget()
	}
	if w != nil && w.Clean() == nil {
		return w
	}
	facts := &widget.Facts{}
	for _, r := range p.Rows {
		facts.Items = append(facts.Items, widget.Fact{Label: r.Label, Text: cmp.Or(r.Detail, "–")})
	}
	w = &widget.Widget{Key: "old/" + p.Kind + ":" + p.Title, Symbol: "list", Title: p.Title, Summary: p.Title, Blocks: widget.Blocks{facts}}
	if w.Clean() != nil {
		return nil
	}
	return w
}

func convertPanels(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, "SELECT message_id::text,panel FROM assistant.chat_panels ORDER BY message_id")
	if err != nil {
		return err
	}
	type stored struct {
		ID  string
		Raw []byte
	}
	panels, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stored])
	if err != nil {
		return err
	}
	for _, s := range panels {
		var p panel
		if err := json.Unmarshal(s.Raw, &p); err != nil {
			return fmt.Errorf("card of message %s: %w", s.ID, err)
		}
		w := p.convert()
		if w == nil {
			continue // the words of the reply stand on their own
		}
		body, err := json.Marshal(w)
		if err != nil {
			return err
		}
		var account, thread string
		if p.Thread != nil {
			account, _, _ = strings.Cut(w.Key, "/")
			thread = p.Thread.ID
		}
		if _, err := tx.Exec(ctx, "INSERT INTO assistant.chat_widgets(message_id,body,connector,thread) VALUES($1,$2,nullif($3,''),nullif($4,''))", s.ID, body, account, thread); err != nil {
			return err
		}
	}
	return nil
}
