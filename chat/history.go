package chat

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Context belongs to the attempt, not the whole job. A late lookup or an
// invented reference must not read another turn's evidence.
func (s *Store) contextPage(ctx context.Context, j *Job, attempt string, q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	var page turn.SnapshotPage
	kind := strings.TrimPrefix(q.Source, "context/")
	term := strings.TrimSpace(q.Query)
	section, project := strings.CutPrefix(kind, "project/")
	open := kind == "open"
	valid := turn.ContextSource(kind, j.main)
	switch {
	case project:
		valid = j.main && q.Since == "" && q.Offset == 0
	case kind == "briefs":
		valid = q.Since == "" && j.interactive && j.task == "" && j.callback == ""
	case kind == "skill":
		valid = q.Since == "" && q.Offset == 0
	case kind == "people":
		valid = j.main && j.interactive && j.callback == "" && j.task == "" && j.file == nil && !currentOnly(j.owner) && q.Since == "" && q.Offset == 0 && term != "" && agenttools.ContainsReference(j.owner, term)
	case kind == "today":
		valid = j.main && q.Since == ""
	case open:
		valid = valid && ValidID(term) && q.Offset == 0
	}
	if !valid || len(term) > 160 || strings.ContainsRune(term, 0) || q.Offset < 0 || q.Offset > 1000 {
		return page, ErrWorkInvalid
	}
	var since *time.Time
	if q.Since != "" {
		start, err := time.Parse(time.RFC3339, q.Since)
		if open || err != nil {
			return page, ErrWorkInvalid
		}
		since = &start
	}
	read, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	// Don't hold the global clock while searching old conversations. The
	// read set is pinned in the same transaction and checked under it at commit.
	err := pgx.BeginFunc(read, s.db, func(tx pgx.Tx) error {
		var active bool
		if j.side != "" {
			if err := j.active(read, tx); err != nil {
				return err
			}
			active = true
		} else if err := tx.QueryRow(read, `SELECT EXISTS(
            SELECT FROM inference_attempts a JOIN chat_entries e ON e.message_id=a.job_id
            WHERE a.id=$1 AND a.job_id=$2 AND a.lease_at=$3 AND a.outcome='pending'
              AND a.disposition='' AND e.state='running' AND e.claimed_at=a.lease_at
              AND e.conversation=$4 AND NOT e.private_input AND NOT e.memory_command
            FOR SHARE OF a,e)`, attempt, j.id, j.lease, j.topic).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrWorkChanged
		}

		if kind == "briefs" {
			var err error
			page, err = findBriefs(read, tx, j.topic, term, q.Offset)
			return err
		}
		if kind == "skill" {
			var err error
			page, err = readSkill(read, tx, j.topic, attempt, term)
			return err
		}
		if kind == "people" {
			var err error
			page, err = readContact(read, tx, attempt, term)
			return err
		}
		if kind == "today" {
			var err error
			page, err = s.readDay(read, tx, attempt, q)
			return err
		}
		if project {
			var err error
			page, err = j.consult(read, tx, attempt, term, section, q.CompareWith, q.ShiftEndDays)
			return err
		}

		// Keep a character position with the receipt, never a search term or
		// excerpt. Opening a long source must include the match we just showed.
		const projection = `SELECT x.source,x.signature,x.observed_at,x.kind,x.title,x.state,
             pos.excerpt_start,CASE WHEN x.kind IN ('documents','calls') THEN x.body ELSE substring(x.body FROM pos.excerpt_start FOR $4) END FROM owner_evidence x `
		const scope = ` WHERE x.seq<$2 AND (x.topic_id=$1 AND x.kind<>'topics' OR $5 AND x.kind='topics') `
		sql := projection + `CROSS JOIN LATERAL (
            SELECT greatest(1,strpos(lower(x.body),lower($3))-80) AS excerpt_start
          ) pos` + scope + `AND (x.kind=$6 OR $6='timeline' AND x.kind NOT IN ('topics','pictures') OR $6='changes' AND x.kind NOT IN ('conversation','topics','pictures'))
            AND ($7::timestamptz IS NULL OR x.observed_at >= $7)
            AND (x.kind IN ('documents','calls') OR $3='' OR strpos(lower(x.title||' '||x.body),lower($3))>0
            OR to_tsvector('simple',x.title||' '||x.body) @@ plainto_tsquery('simple',$3))
          ORDER BY (CASE WHEN $3<>'' AND strpos(lower(x.title),lower($3))>0 THEN 1 ELSE 0 END) DESC,x.observed_at DESC,x.source`
		args := []any{j.topic, j.seq, term, 320, j.main, kind, since}
		skip := q.Offset
		if open {
			sql = projection + `JOIN context_reads pos ON pos.signature=x.signature AND pos.source=x.source` +
				scope + `AND pos.attempt=$3 AND pos.ref=$6`
			args = []any{j.topic, j.seq, attempt, 1800, j.main, term}
		} else if term == "" || kind != "documents" && kind != "calls" && kind != "timeline" && kind != "changes" {
			// One lookahead row signals another page. Searches that may need
			// file contents must filter those contents before applying the offset.
			sql += " LIMIT 4 OFFSET $8"
			args = append(args, skip)
			skip = 0
		}
		rows, err := tx.Query(read, sql, args...)
		if err != nil {
			return err
		}
		type match struct {
			key                      string
			signature                []byte
			at                       time.Time
			start                    int
			kind, title, state, text string
		}
		defer rows.Close()
		query := strings.ToLower(term)
		var found []match
		for rows.Next() {
			var m match
			if err := rows.Scan(&m.key, &m.signature, &m.at, &m.kind, &m.title, &m.state, &m.start, &m.text); err != nil {
				return err
			}
			if m.kind == "documents" || m.kind == "calls" {
				body, err := evidenceText(m.kind, m.title, m.text)
				if err != nil {
					return err
				}
				limit := 1800
				if !open {
					limit = 320
				}
				if !open && term != "" {
					title := strings.ToLower(m.title)
					if len(found) == 0 && strings.Contains(title, query) {
						limit = 1200
					}
					lower := strings.ToLower(body)
					text := title + " " + lower
					if !strings.Contains(text, query) && !containsTerms(text, query) {
						continue
					}
					m.start = 1
					if at := strings.Index(lower, query); at > 0 {
						m.start = max(1, utf8.RuneCountInString(lower[:at])+1-80)
					}
				}
				m.text = excerptAt(body, m.start, limit)
			}
			if skip > 0 {
				skip--
				continue
			}
			found = append(found, m)
			if len(found) == 4 {
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if open && len(found) == 0 {
			return ErrWorkChanged
		}
		if len(found) > 3 {
			found = found[:3]
			page.Next = q.Offset + 3
		}
		for _, m := range found {
			var ref string
			err := tx.QueryRow(read, `INSERT INTO context_reads(attempt,source,signature,opened,excerpt_start)
                VALUES($1,$2,$3,$4,$5) ON CONFLICT(attempt,source) DO UPDATE
                SET opened=context_reads.opened OR excluded.opened, excerpt_start=excluded.excerpt_start
                WHERE context_reads.signature=excluded.signature
                RETURNING ref::text`, attempt, m.key, m.signature, open, m.start).Scan(&ref)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWorkChanged
			}
			if err != nil {
				return err
			}
			hit := turn.ContextHit{Ref: ref, Kind: m.kind, Date: m.at.UTC().Format(time.RFC3339), Title: m.title, Status: m.state, Excerpt: m.text}
			if open && m.kind == "pictures" {
				if hit.JPEG, err = openPicture(read, tx, m.key); err != nil {
					return err
				}
			}
			page.Hits = append(page.Hits, hit)
		}
		page.Total = len(found)
		return nil
	})
	if err != nil {
		return turn.SnapshotPage{}, err
	}
	return page, nil
}

func excerptAt(text string, start, limit int) string {
	// Offsets are one-based rune positions. Do not retain a whole transcript
	// through the short excerpt included in the response.
	first := max(0, start-1)
	begin, pos := len(text), 0
	for i := range text {
		if pos == first {
			begin = i
		}
		if pos == first+limit {
			return strings.Clone(text[begin:i])
		}
		pos++
	}
	return strings.Clone(text[begin:])
}

func containsTerms(text, query string) bool {
	split := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }
	missing := make(map[string]bool)
	for term := range strings.FieldsFuncSeq(query, split) {
		missing[term] = true
	}
	if len(missing) == 0 {
		return false
	}
	for word := range strings.FieldsFuncSeq(text, split) {
		delete(missing, word)
		if len(missing) == 0 {
			return true
		}
	}
	return false
}
