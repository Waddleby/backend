package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

func promotable(s string) bool {
	return agenttools.StandingPreference(s) &&
		!strings.ContainsAny(strings.TrimSuffix(strings.TrimSpace(s), "."), ".!?") && !currentOnly(s)
}

// If an archived project has no Dreamer batch, saved notes remain a
// separate source. Only a revision-bound read may reveal their text.
func queueSavedNotes(ctx context.Context, tx pgx.Tx, topic string) error {
	var refs []string
	rows, err := tx.Query(ctx, `SELECT ref::text,content_key FROM memory_records m WHERE book=$1 AND area=''
          AND NOT disputed AND origin IN ('owner','assistant','inferred') AND (expires_at IS NULL OR expires_at>now())
          AND NOT EXISTS(SELECT FROM reflection_sources WHERE source=m.ref)
          AND NOT EXISTS(SELECT FROM memory_withdrawn WHERE source=m.ref)
          ORDER BY observed_at DESC LIMIT 32`, topic)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ref, body string
		if err = rows.Scan(&ref, &body); err != nil {
			rows.Close()
			return err
		}
		if err = content.Memory.Load(&body); err != nil {
			rows.Close()
			return err
		}
		if promotable(body) {
			refs = append(refs, ref)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for batch := range slices.Chunk(refs, 3) {
		id := newID()
		if _, err = tx.Exec(ctx, `INSERT INTO agent_jobs(id,job_key,topic_id,kind,objective,refs,expires_at)
            VALUES($1,$2,$3,'reflection','Review durable preferences in the archived project notes.',$4,now()+interval '1 day')`, id, "reflection:"+id, topic, batch); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO reflection_sources(source,job_id,topic_id)
          SELECT unnest($1::uuid[]),$2,$3`, batch, id, topic); err != nil {
			return err
		}
	}
	return nil
}

type reflectionSource struct {
	ID       string `json:"id"`
	Text     string `json:"text,omitempty"`
	Category string `json:"category,omitempty"`
}

func (j *Job) reflectionSources(ctx context.Context, tx pgx.Tx) ([]reflectionSource, error) {
	rows, err := tx.Query(ctx, `SELECT n.ref::text,'',n.category
    FROM reflection_sources r JOIN memory_records n ON n.ref=r.source AND n.book=r.topic_id
    JOIN topics t ON t.id=r.topic_id AND t.state='archived'
    WHERE r.job_id=$1 AND r.topic_id=$2 AND n.area='' AND NOT n.disputed
    AND (n.expires_at IS NULL OR n.expires_at>now())
    AND NOT EXISTS(SELECT FROM memory_withdrawn WHERE source=r.source)
    ORDER BY r.source`, j.id, j.topic)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[reflectionSource])
}

func (j *Job) reflect(ctx context.Context, tx pgx.Tx, final string) error {
	var answer struct {
		Candidates []struct {
			Fact     string   `json:"fact"`
			Sources  []string `json:"sources"`
			Category string   `json:"category"`
		} `json:"candidates"`
	}
	if json.Unmarshal([]byte(final), &answer, json.RejectUnknownMembers(true)) != nil || answer.Candidates == nil || len(answer.Candidates) > 8 {
		return ErrWorkInvalid
	}
	sources, err := j.reflectionSources(ctx, tx)
	if err != nil {
		return err
	}
	var main string
	if err = tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		return err
	}
	m, err := readMemory(ctx, tx, main)
	if err != nil {
		return err
	}
	for _, c := range answer.Candidates {
		if !promotable(c.Fact) || !slices.Contains(noteCategories, c.Category) || c.Category == "identity" || c.Category == "project" || c.Category == "example_prefer" || c.Category == "example_avoid" || len(c.Sources) < 1 || len(c.Sources) > 8 {
			continue
		}
		// Generated generalizations across projects are always withheld
		// until confirmed. One exact, current owner quotation is enough
		// for a tentative inference in a low-risk category.
		verified, exact, local, other := true, true, false, false
		for k, id := range c.Sources {
			if !ValidID(id) || slices.Contains(c.Sources[:k], id) {
				verified = false
				break
			}
			here := slices.ContainsFunc(sources, func(s reflectionSource) bool { return s.ID == id })
			var value string
			err = tx.QueryRow(ctx, `SELECT n.content_key FROM memory_records n JOIN memory_reads r USING(ref)
                  WHERE r.attempt=$1 AND n.ref=$2 AND r.opened AND NOT n.disputed AND (n.expires_at IS NULL OR n.expires_at>now())
                  AND (($6 AND n.book=$3) OR (NOT $6 AND n.book=$4 AND n.category=$5 AND n.source_topic<>$3 AND n.origin='inferred'))`,
				j.attempt, id, j.topic, main, c.Category, here).Scan(&value)
			if errors.Is(err, pgx.ErrNoRows) {
				verified = false
				break
			}
			if err != nil {
				return err
			}
			if err = content.Memory.Load(&value); err != nil {
				return err
			}
			if !promotable(value) {
				verified = false
				break
			}
			local = local || here
			other = other || !here
			exact = exact && strings.EqualFold(value, c.Fact)
		}
		if !verified || !local || !exact && !other {
			continue
		}
		if declined, err := declinedBefore(ctx, tx, c.Sources); err != nil {
			return err
		} else if declined {
			continue
		}
		// A single statement is tentative and expires. A potentially
		// contradictory preference is held for the owner to review.
		collision := slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Category == c.Category })
		expires := time.Now().AddDate(0, 3, 0)
		change := MemoryChange{ChatID: main, ID: newID(), Version: m.Version, Action: "add", Body: c.Fact, Category: c.Category, sourceTopic: j.topic, origin: "inferred", expires: &expires, sources: c.Sources}
		if collision || !exact || !agenttools.MemorySubject(c.Category) || c.Category == "general" {
			change.origin = "suggestion"
		}
		err = m.apply(ctx, tx, change)
		if errors.Is(err, ErrMemoryDuplicate) || errors.Is(err, ErrMemoryFull) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}
