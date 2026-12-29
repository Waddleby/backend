package chat

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

var noteCategories = agenttools.NoteCategories

var oneOff = regexp.MustCompile(`(?i)(?:^/private(?:\s|$)|\b(?:use |from |using |consider |based on )?only (?:this|my (?:last|current)) (?:message|question|prompt)\b|\b(?:this|current) message only\b|\bno (?:saved (?:information|data|context|memories)|memory|history)\b|\b(?:ignore|without|don.t (?:use|consult|look up|read|check|access)|do not (?:use|consult|look up|read|check|access)) (?:using |any |my |the |your |our |past |chat |saved |prior |personal )*(?:information|history|context|memory|memories|notes|preferences|profile|records)\b|nur diese nachricht|ohne erinnerungen)`)

func currentOnly(text string) bool { return oneOff.MatchString(strings.TrimSpace(text)) }

type memoryCommand struct {
	action, match, body string
	global              bool
}

func parseMemoryCommand(text string) (memoryCommand, bool) {
	text = strings.TrimSpace(text)
	c := memoryCommand{}
	if body, ok := memoryRequest(text); ok {
		c.action, c.body = "add", body
	} else {
		lower := strings.ToLower(text)
		for _, prefix := range []string{"/correct ", "/forget ", "forget that ", "please forget that "} {
			if !strings.HasPrefix(lower, prefix) || strings.HasSuffix(text, "?") && prefix[0] != '/' {
				continue
			}
			c.action = "forget"
			c.match = strings.TrimSpace(text[len(prefix):])
			if prefix == "/correct " {
				c.action = "edit"
				c.match, c.body, _ = strings.Cut(c.match, "=>")
				c.body = strings.TrimSpace(c.body)
			}
			break
		}
	}
	target := &c.match
	if c.action == "add" {
		target = &c.body
	}
	if strings.HasPrefix(*target, "--global ") {
		c.global = true
		*target = strings.TrimSpace(strings.TrimPrefix(*target, "--global "))
	}
	return c, c.action != ""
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

// A failed worker still has a notice and a place in the owner's list. Both
// describe work on the withdrawn note.
func revokeStaleJobs(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT j.id::text FROM agent_jobs j WHERE j.parent_id IS NULL AND j.state<>'cancelled' AND (j.state<>'failed' OR j.kind='worker')
       AND EXISTS(SELECT FROM unnest(j.refs) r WHERE NOT EXISTS
          (SELECT FROM memory_records m WHERE m.ref=r AND NOT m.disputed AND (m.expires_at IS NULL OR m.expires_at>now())))`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return cancelTrees(ctx, tx, ids)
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

// A typo must not delete an arbitrary record. Ambiguous matching defaults
// are withheld until the owner confirms or edits the intended one.
// An ambiguous correction suspends every dependent inference, including a
// global fact promoted from a topic. It never deletes a guessed match. The
// owner's intent decides about the conversation: a misquoted /forget hides it
// at once, even for a note already on hold. A misquoted /correct keeps it.
func suspendMatches(ctx context.Context, tx pgx.Tx, book, match string, forget bool) (bool, error) {
	m, err := readMemory(ctx, tx, book)
	if err != nil {
		return false, err
	}
	var refs []string
	for _, n := range m.Notes {
		if strings.Contains(strings.ToLower(n.Body), strings.ToLower(match)) {
			refs = append(refs, n.Ref)
		}
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE affected(ref) AS (
        SELECT ref FROM memory_records WHERE book=$1 AND ref=ANY($2::uuid[])
        UNION SELECT n.ref FROM memory_records n JOIN affected a ON n.sources @> ARRAY[a.ref]
    ), held AS (UPDATE memory_records SET disputed=true WHERE (NOT disputed OR $3) AND ref IN(SELECT ref FROM affected) RETURNING book,reach)
    SELECT DISTINCT unnest(CASE WHEN $3 THEN book||reach ELSE ARRAY[book] END)::text,(SELECT head FROM sync_clock) FROM held`, book, refs, forget)
	if err != nil {
		return false, err
	}
	type target struct {
		Book string
		Head int64
	}
	books, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return false, err
	}
	for _, b := range books {
		if err = markMemoryChange(ctx, tx, b.Book, b.Head, forget); err != nil {
			return false, err
		}
	}
	if forget && len(books) > 0 {
		if err = dropSuggestions(ctx, tx, book, nil, false); err != nil {
			return false, err
		}
	}
	return len(books) > 0, revokeStaleJobs(ctx, tx)
}

// corrected finds reworded notes on the subject of an old wording. The old
// text itself is not stored.
func (m *MemorySnapshot) corrected(match string) []string {
	var bodies, similar []string
	for _, n := range m.Notes {
		if n.Corrected != nil {
			bodies = append(bodies, n.Body)
		}
	}
	for _, found := range agenttools.MatchNotes(match, bodies) {
		if len(similar) < 3 {
			similar = append(similar, agenttools.OneLine(bodies[found.Index]))
		}
	}
	return similar
}

func (c memoryCommand) commit(ctx context.Context, tx pgx.Tx, book, conversation, id string) (*MemorySnapshot, error) {
	m, err := readMemory(ctx, tx, book)
	if err != nil {
		return nil, err
	}
	change := MemoryChange{ChatID: book, ID: id, Action: c.action, Version: m.Version, Body: c.body, sources: []string{id}}
	reply := "Saved to memory. You can edit or forget it in Memory."
	if c.global {
		reply = "Saved to your global memory."
	} else if !m.global {
		reply = "Saved to this topic."
	}
	if c.action != "add" {
		match := strings.TrimSpace(c.match)
		i := slices.IndexFunc(m.Notes, func(n Note) bool { return strings.EqualFold(n.Body, match) || n.ID == match })
		if i < 0 || c.action == "edit" && c.body == "" {
			reply = "I couldn’t identify one exact note. Open Memory and choose the note to edit or forget."
			if len(match) >= 3 && i < 0 {
				held, e := suspendMatches(ctx, tx, book, match, c.action == "forget")
				if e != nil {
					return nil, e
				}
				if !held && c.action == "forget" {
					if similar := m.corrected(match); len(similar) > 0 {
						reply = "No note says that any more, so nothing is hidden. You changed this one:\n\n- " + strings.Join(similar, "\n- ") + "\n\nForget it with /forget and its current text, or in Memory. That also hides earlier messages, which may still have the old wording."
					}
				}
				if held {
					reply = "I’ve paused use of the matching notes. Choose the one to edit or forget in Memory, then confirm any others you want to keep."
					if c.action == "forget" {
						reply += " I also no longer use our earlier messages, documents and meeting notes" + map[bool]string{true: " in any topic", false: " in this topic"}[m.global] + ". Confirming a note does not bring them back."
					}
					m, err = readMemory(ctx, tx, book)
					if err != nil {
						return nil, err
					}
				}
			}
			_, err = appendMessage(ctx, tx, conversation, newID(), reply, nil, &id)
			return m, err
		}
		change.ID = m.Notes[i].ID
		reply = "Updated the note in Memory."
		if c.action == "forget" {
			reply = "Forgot the note and its derived memories. Earlier messages, documents and meeting notes stay here, but I no longer use them."
		}
	}
	err = m.apply(ctx, tx, change)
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
	count := err == nil && change.Action == "add"
	msg, err := appendMessage(ctx, tx, conversation, newID(), reply, nil, &id)
	if err == nil && count {
		if err := recordMemoryReceipt(ctx, tx, msg.ID, book, change.ID); err != nil {
			return nil, err
		}
		return readMemory(ctx, tx, book)
	}
	return m, err
}
