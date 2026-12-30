package chat

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

const (
	formDeclined = "The owner declined the form, so nothing was sent. Don't prepare the same one again. If they said what to change, do that. Otherwise go on with the parts of the task that don't depend on it, and say in the report what they declined."
	askedAgain   = "The owner didn't answer in time. Nothing was sent, and the page is closed. Now they want to be asked again. Open the page again and check that price, time and conditions are still the same. Then ask again and say what is different."
)

// browserDecision is what the owner decided about one job. A form is kept as it
// stood on the page, without what they entered.
type browserDecision struct {
	// Kind is question, answer, signIn, approve, decline or site. The first is
	// Pip's and only marks that its words ask and find nothing.
	Kind string `json:"kind"`
	// Line says it in a few words for the card.
	Line     string                        `json:"line,omitempty"`
	Question string                        `json:"question,omitempty"`
	Site     string                        `json:"site,omitempty"`
	Button   string                        `json:"button,omitempty"`
	Details  []agenttools.BrowserFormEntry `json:"details,omitempty"`
	Summary  []string                      `json:"summary,omitempty"`
	// Unsure is set if nobody knows whether the form was sent.
	Unsure bool `json:"unsure,omitzero"`
}

// decideForm records what became of a form. The text for the thread has the site
// alone, because agents read it as the owner's words and a page wrote the rest.
func decideForm(ctx context.Context, tx pgx.Tx, id string, f *agenttools.BrowserForm, declined, unsure bool) error {
	d := browserDecision{Kind: "approve", Site: f.Site, Button: plainLine(f.Button, 200), Unsure: unsure}
	// A page decides how much stands in its form. The record only has to be readable.
	for _, v := range f.Details[:min(len(f.Details), 20)] {
		d.Details = append(d.Details, agenttools.BrowserFormEntry{Label: plainLine(v.Label, 120), Value: plainLine(v.Value, 300)})
	}
	for _, line := range f.Summary[:min(len(f.Summary), 6)] {
		d.Summary = append(d.Summary, plainLine(line, 200))
	}
	button := "“" + plainLine(f.Button, 60) + "”"
	d.Line = "You approved " + button
	text := "Approved the form on " + f.Site + "."
	switch {
	case declined:
		d.Kind, d.Line, text = "decline", "You declined "+button, "Declined the form on "+f.Site+"."
		if f.Opens {
			d.Line = "You declined " + f.Site
		}
	case f.Opens:
		d.Kind, d.Line, text = "site", "You allowed "+f.Site, "Allowed "+f.Site+"."
	case f.SignIn:
		d.Kind, d.Line, text = "signIn", "You signed in to "+f.Site, "Signed in to "+f.Site+"."
	}
	if unsure {
		d.Line += ", with an unclear result"
	}
	d.Line = clipRunes(d.Line, 160)
	return sayDecision(ctx, tx, id, "you", text, d)
}

// declinedLast reports whether the owner's no to a form is the last thing that
// happened to a job. Whatever comes later leaves a newer note.
func declinedLast(ctx context.Context, tx pgx.Tx, id string) (declined bool, err error) {
	// The note and the decision are from one transaction, so they have the same time.
	err = tx.QueryRow(ctx, `SELECT coalesce((SELECT max(at) FROM browser_notes WHERE run_id=$1)=
 (SELECT max(at) FROM browser_messages WHERE run_id=$1 AND decision->>'kind'='decline'),false)`, id).Scan(&declined)
	return declined, err
}

// plainLine is one line without anything that a page could hide in it.
func plainLine(s string, n int) string {
	return clipRunes(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " "), n)
}

func sayDecision(ctx context.Context, tx pgx.Tx, id, author, text string, d browserDecision) error {
	_, err := tx.Exec(ctx, "INSERT INTO browser_messages(run_id,author,body,decision) VALUES($1,$2,$3,$4)", id, author, clipBytes(strings.TrimSpace(text), 8192), d)
	return err
}

// answered is the decision behind an answer to a question.
func answered(question, text string, choices []string) browserDecision {
	line := "You answered “" + clipRunes(agenttools.OneLine(text), 120) + "”"
	if slices.Contains(choices, text) {
		line = "You chose " + clipRunes(agenttools.OneLine(text), 120)
	}
	return browserDecision{Kind: "answer", Line: line, Question: question}
}

// DecideBrowser declines the form that waits, or asks again after nobody
// answered. Approving is ClaimForm, which needs the values as well.
func (s *Store) DecideBrowser(ctx context.Context, id string, data []byte) error {
	var in struct {
		Action string `json:"action"`
		Form   string `json:"form,omitempty"`
	}
	if json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil || !ValidID(id) || (in.Action == "decline") != ValidID(in.Form) || in.Action != "decline" && (in.Action != "again" || in.Form != "") {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		if in.Action == "again" {
			return true, resumeBrowser(ctx, tx, id, "again", askedAgain)
		}
		var form agenttools.BrowserForm
		err := tx.QueryRow(ctx, "SELECT form FROM browser_runs WHERE id=$1 AND state='waiting' AND waits_for='form' AND form->>'id'=$2 FOR UPDATE", id, in.Form).Scan(&form)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrWorkChanged
		}
		if err != nil {
			return false, err
		}
		if err = decideForm(ctx, tx, id, &form, true, false); err != nil {
			return false, err
		}
		return true, resumeBrowser(ctx, tx, id, "form", formDeclined)
	})
}

// lateBrowser parks the owner's jobs that nobody answered, and ends the others.
// A parked job keeps what it found. Its page closes, so an old form can't be sent.
func (s *Store) lateBrowser(ctx context.Context, tx pgx.Tx) (bool, error) {
	parked, err := tx.Exec(ctx, `UPDATE browser_runs SET waits_for='again',question=NULL,form=NULL,step='Request expired',rev=rev+1,updated_at=now()
 WHERE state='waiting' AND waits_for IN ('answer','form','window') AND asker='' AND updated_at<$1`, time.Now().Add(-browserPatience))
	if err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, "SELECT id::text FROM browser_runs WHERE state IN ('queued','waiting') AND updated_at<CASE waits_for WHEN 'again' THEN $2::timestamptz ELSE $1::timestamptz END", time.Now().Add(-browserPatience), time.Now().Add(-browserParked))
	if err != nil {
		return false, err
	}
	late, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, id := range late {
		if err := stopBrowser(ctx, tx, id); err != nil {
			return false, err
		}
	}
	return parked.RowsAffected() > 0 || len(late) > 0, nil
}

// pageTint is the color that stands out most on a page, darkened so that white
// and yellow words stay readable on it. It is empty for a page without one.
func pageTint(picture []byte) string {
	img, err := jpeg.Decode(bytes.NewReader(picture))
	if err != nil {
		return ""
	}
	type shade struct {
		n       int
		r, g, b float64
	}
	shades := map[int]*shade{}
	area, all := img.Bounds(), 0
	for y := area.Min.Y; y < area.Max.Y; y += max(1, area.Dy()/80) {
		for x := area.Min.X; x < area.Max.X; x += max(1, area.Dx()/128) {
			all++
			cr, cg, cb, _ := img.At(x, y).RGBA()
			r, g, b := float64(cr)/65535, float64(cg)/65535, float64(cb)/65535
			hi, lo := max(r, g, b), min(r, g, b)
			if hi < .15 || (hi-lo)/hi < .3 {
				continue
			}
			var hue float64
			switch hi {
			case r:
				hue = math.Mod((g-b)/(hi-lo)+6, 6)
			case g:
				hue = (b-r)/(hi-lo) + 2
			default:
				hue = (r-g)/(hi-lo) + 4
			}
			key := int(hue * 3)
			if shades[key] == nil {
				shades[key] = &shade{}
			}
			s := shades[key]
			s.n, s.r, s.g, s.b = s.n+1, s.r+r, s.g+g, s.b+b
		}
	}
	var best shade
	for _, s := range shades {
		if s.n > best.n || s.n == best.n && s.r < best.r {
			best = *s
		}
	}
	// A small logo doesn't give the page its color.
	if best.n*50 < all {
		return ""
	}
	n := float64(best.n)
	linear := func(c float64) float64 { return math.Pow(c, 2.2) }
	r, g, b := linear(best.r/n), linear(best.g/n), linear(best.b/n)
	// This light gives 7:1 with white and about 5:1 with yellow.
	if light := .2126*r + .7152*g + .0722*b; light > .09 {
		r, g, b = r*.09/light, g*.09/light, b*.09/light
	}
	plain := func(c float64) int { return int(math.Round(255 * math.Pow(c, 1/2.2))) }
	return fmt.Sprintf("#%02x%02x%02x", plain(r), plain(g), plain(b))
}
