package chat

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// savedImages finds images the owner sent in one conversation, newest first.
// The model reads when they came and the words around them. Only the app gets
// the files, on a card that the model shows by name. A term that fits no image
// is ignored, because most images come without a description.
func (j *Job) savedImages(ctx context.Context, tx pgx.Tx, topic, term string) (turn.SnapshotPage, error) {
	var page turn.SnapshotPage
	zone, err := time.LoadLocation(j.zone)
	if err != nil {
		zone = time.UTC
	}
	rows, err := tx.Query(ctx, `SELECT CASE WHEN t.is_chat THEN 'Main Chat' ELSE t.name END,f.created_at,f.name,m.body,`+fileInfo+`
 FROM chat_files f JOIN messages m ON m.id=f.message_id JOIN chat_entries e ON e.message_id=m.id JOIN topics t ON t.id=f.topic_id
 WHERE f.topic_id=$1 AND f.kind='image' AND f.preview_size>0 AND m.author='owner' AND m.erased_at IS NULL AND NOT e.private_input AND e.seq<$2
 AND t.state='active' AND (t.is_chat OR t.in_workspace)
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics c ON c.id=b.chat_id WHERE c.is_chat OR c.id=$1),0)
 ORDER BY f.created_at DESC,f.message_id,f.position LIMIT 60`, topic, j.seq)
	if err != nil {
		return page, err
	}
	type image struct {
		Topic      string
		At         time.Time
		Name, Said string
		File       jsontext.Value
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[image])
	if err != nil || len(all) == 0 {
		return page, err
	}
	var fitting []image
	for _, v := range all {
		if term != "" && agenttools.SharesWord(term, v.Said+" "+v.Name) {
			fitting = append(fitting, v)
		}
	}
	found := all
	if len(fitting) > 0 {
		found = fitting
	}
	found = found[:min(len(found), agenttools.PictureLimit)]
	card := &agenttools.Panel{Kind: "pictures", Title: excerptAt("Images from "+found[0].Topic, 1, 96), Pictures: &agenttools.Pictures{}}
	var lines []string
	for i, v := range found {
		at := v.At.In(zone)
		card.Rows = append(card.Rows, agenttools.PanelRow{Label: fmt.Sprintf("Image %d", i+1), Detail: at.Format("2 January 2006, 15:04")})
		card.Pictures.Items = append(card.Pictures.Items, agenttools.Picture{File: v.File, Caption: "Sent " + at.Format("2 January 2006, 15:04")})
		line := fmt.Sprintf("Image %d, sent %s", i+1, at.Format("2006-01-02 15:04"))
		if said := strings.Join(strings.Fields(v.Said), " "); said != "" {
			line += " with the words “" + excerptAt(said, 1, 120) + "”"
		}
		lines = append(lines, line)
	}
	if len(all) > len(found) {
		lines = append(lines, fmt.Sprintf("%d more are in the conversation.", len(all)-len(found)))
	}
	if term != "" && len(fitting) == 0 {
		lines = append(lines, "None came with these words, so these are the newest.")
	}
	if view := j.holdCard(card); view != "" {
		lines = append(lines, "To show them use show_card with target "+view+".")
	}
	page.Total = len(found)
	page.Hits = []turn.ContextHit{{Kind: "images", Status: "saved", Title: found[0].Topic, Date: found[0].At.UTC().Format(time.RFC3339), Excerpt: strings.Join(lines, "\n")}}
	return page, nil
}
