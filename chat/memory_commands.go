package chat

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

var noteCategories = agenttools.NoteCategories

var oneOff = regexp.MustCompile(`(?i)(?:\b(?:use |from |using |consider |based on )?only (?:this|my (?:last|current)) (?:message|question|prompt)\b|\b(?:this|current) message only\b|\bno (?:saved (?:information|data|context|memories)|memory|history)\b|\b(?:ignore|without|don.t (?:use|consult|look up|read|check|access)|do not (?:use|consult|look up|read|check|access)) (?:using |any |my |the |your |our |past |chat |saved |prior |personal )*(?:information|history|context|memory|memories|notes|preferences|profile|records)\b|nur diese nachricht|ohne erinnerungen)`)

func currentOnly(text string) bool { return oneOff.MatchString(strings.TrimSpace(text)) }

// Changing or forgetting a note needs the one the owner picks in Memory. Pip
// has no tool for it, so a typed request gets this answer instead of a promise.
var memoryScreen = regexp.MustCompile(`(?i)^\s*(?:/(?:correct|forget)(?:\s|$)|(?:please\s+)?forget that\s)`)

func asksMemoryScreen(text string) bool {
	text = strings.TrimSpace(text)
	return memoryScreen.MatchString(text) && (text[0] == '/' || !strings.HasSuffix(text, "?"))
}

// The source identity survives erasure, the text doesn't. Follow only edges
// from a revision to its derivatives. Never traverse sibling facts. The result
// names the other notebooks that the withdrawn wording had reached.
func withdraw(ctx context.Context, tx pgx.Tx, refs []string, editedBook string, head int64, cut bool) ([]string, error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE affected(ref) AS (
        SELECT unnest($1::uuid[]) UNION SELECT n.ref FROM memory_records n JOIN affected a ON n.sources @> ARRAY[a.ref]
    ), removed AS (DELETE FROM memory_records WHERE ref IN(SELECT ref FROM affected)
        RETURNING book,ref,sources,reach),
    suppressed AS (INSERT INTO memory_withdrawn(source)
        SELECT ref FROM removed UNION SELECT unnest(sources) FROM removed WHERE ref=ANY($1::uuid[]) ON CONFLICT DO NOTHING)
    SELECT book::text,bool_or(changed) FROM (
        SELECT book,true AS changed FROM removed UNION ALL SELECT unnest(reach),false FROM removed) reached
    WHERE book::text<>$2 GROUP BY book`, refs, editedBook)
	if err != nil {
		return nil, err
	}
	type target struct {
		Book    string
		Changed bool
	}
	books, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return nil, err
	}
	var reached []string
	for _, b := range books {
		reached = append(reached, b.Book)
		if b.Changed || cut {
			if err := markMemoryChange(ctx, tx, b.Book, head, cut); err != nil {
				return nil, err
			}
		}
	}
	return reached, revokeStaleJobs(ctx, tx)
}

// Expiry is enforced during lookup even when the worker is stopped.
// This sweep removes stale text and any dependent grants after restart.
func (s *Store) expireMemory(ctx context.Context) error {
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM memory_records WHERE expires_at<=now())").Scan(&due); err != nil || !due {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var refs []string
		var head int64
		if err := tx.QueryRow(ctx, `SELECT head, ARRAY(SELECT ref::text FROM memory_records WHERE expires_at<=now()) FROM sync_clock`).Scan(&head, &refs); err != nil || len(refs) == 0 {
			return false, err
		}
		// A fact that ran its course was never wrong. Only an owner who
		// forgets a note cuts earlier exchanges out of later prompts.
		_, err := withdraw(ctx, tx, refs, "", head, false)
		return true, err
	})
}

func revokeStaleJobs(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT j.id::text FROM agent_jobs j WHERE j.state NOT IN ('cancelled','failed')
       AND EXISTS(SELECT FROM unnest(j.refs) r WHERE NOT EXISTS
          (SELECT FROM memory_records m WHERE m.ref=r AND NOT m.disputed AND (m.expires_at IS NULL OR m.expires_at>now())))`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return cancelJobs(ctx, tx, ids)
}

func markMemoryChange(ctx context.Context, tx pgx.Tx, book string, head int64, cut bool) error {
	if cut {
		if err := hideHistory(ctx, tx, book, head); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE chat_memory SET version=version+1 WHERE chat_id=$1`, book); err != nil {
		return err
	}
	// The first change seals the boundary even if another edit follows it.
	_, err := tx.Exec(ctx, `UPDATE chat_entries SET steer_until=$2
        WHERE (EXISTS(SELECT FROM messages WHERE id=message_id AND topic_id=$1) OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat))
        AND state IN ('queued','running') AND steer_until IS NULL`, book, head)
	return err
}

// rememberNote keeps the owner's exact words, without a model.
func rememberNote(ctx context.Context, tx pgx.Tx, book, conversation, id, body string) (*MemorySnapshot, error) {
	m, err := readMemory(ctx, tx, book)
	if err != nil {
		return nil, err
	}
	reply := "Saved to memory. You can edit or forget it in Memory."
	if !m.global {
		reply = "Saved to this topic."
	}
	err = m.apply(ctx, tx, MemoryChange{ChatID: book, ID: id, Action: "add", Version: m.Version, Body: body, sources: []string{id}})
	switch {
	case err == nil:
	case errors.Is(err, ErrMemoryDuplicate):
		reply = "That’s already in memory."
	case errors.Is(err, ErrMemoryFull):
		reply = "Memory is full. Remove a note in Memory, then try again."
	case errors.Is(err, ErrMemoryInvalid):
		reply = "I couldn’t save that. Give me a short note of up to 1,024 UTF-8 bytes."
	default:
		return nil, err
	}
	saved := err == nil
	msg, err := appendMessage(ctx, tx, conversation, newID(), reply, nil, &id)
	if err != nil || !saved {
		return m, err
	}
	if err := recordMemoryReceipt(ctx, tx, msg.ID, book, id); err != nil {
		return nil, err
	}
	return readMemory(ctx, tx, book)
}
