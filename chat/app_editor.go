package chat

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/sandbox"
)

func (c WorkChange) appOption(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || !ValidID(c.Target) || c.Rev < 1 || c.Title != "" || c.Answer != "" || c.At != "" || c.Cooldown != "" || c.Restore != 0 || c.Booking != nil || !slices.Contains([]string{"pin", "unpin", "notify", "silent"}, c.Status) {
		return ErrWorkInvalid
	}
	tag, e := tx.Exec(ctx, `UPDATE chat_documents d SET
 pinned_app=CASE WHEN $3 IN ('pin','unpin') THEN $3='pin' ELSE pinned_app END,
 app_alerts=CASE WHEN $3 IN ('notify','silent') THEN $3='notify' ELSE app_alerts END
 FROM topics t WHERE d.id=$1 AND d.rev=$2 AND is_program AND t.id=d.topic_id AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)`, c.Target, c.Rev, c.Status)
	if e == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return e
}

// Editing is a read-only dry run, never a way to replay an app grant.
// The only guest inputs are an empty state and inert example collections.
var previewSlot = make(chan struct{}, 1)

func (s *Store) previewProgram(ctx context.Context, c WorkChange) (Page, error) {
	if c.Mode != ProtocolMode || !ValidID(c.Target) || c.Rev < 1 || c.Title != "" || c.Status != "" || c.At != "" || c.Cooldown != "" || c.Restore != 0 || c.Booking != nil || len(c.Answer) > 16000 {
		return Page{}, ErrWorkInvalid
	}
	p, err := sandbox.Parse(c.Answer)
	if err != nil {
		return Page{}, ErrWorkInvalid
	}
	var ok, current bool
	err = s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_documents d JOIN topics t ON t.id=d.topic_id WHERE d.id=$1 AND d.rev=$2 AND d.is_program AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)), EXISTS(SELECT FROM topics WHERE id=$3 AND is_chat)`, c.Target, c.Rev, c.ChatID).Scan(&ok, &current)
	if err != nil {
		return Page{}, err
	}
	if !current {
		return Page{}, ErrChanged
	}
	if !ok {
		return Page{}, ErrWorkChanged
	}
	select {
	case previewSlot <- struct{}{}:
		defer func() { <-previewSlot }()
	default:
		return Page{}, ErrWorkBusy
	}
	env := sandbox.Environment{Preview: true, Input: map[string]string{}, State: map[string]any{}, Sources: []any{}, Tasks: []map[string]string{}, Commitments: []map[string]string{}, Files: []map[string]string{}, Now: time.Now().UTC().Format(time.RFC3339)}
	for range p.Files {
		env.Files = append(env.Files, map[string]string{"name": "", "text": ""})
	}
	for range p.Reads {
		env.Sources = append(env.Sources, map[string]any{})
	}
	result, err := p.Run(ctx, env)
	if err != nil {
		return Page{}, ErrWorkInvalid
	}
	return Page{ChatID: c.ChatID, Mode: c.Mode, Messages: []Message{}, AppPreview: result.HTML}, nil
}
