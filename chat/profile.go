package chat

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/content"
)

// Only owner-approved context is preloaded. Other notes remain available
// through scoped recall. The display path is never used for filesystem I/O.
type profileEntry struct {
	File string `json:"file"`
	Text string `json:"text"`
}

func (j *Job) profile(ctx context.Context, tx pgx.Tx) ([]profileEntry, error) {
	j.profileRefs = nil
	j.profileVersions = nil
	if (!j.interactive && j.callback == "") || j.task != "" || j.file != nil || j.scheduled || j.event || j.private != nil || j.research || currentOnly(j.owner) {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT t.is_chat,m.ref::text,m.revision,m.category,m.content_key
      FROM memory_records m JOIN topics t ON m.book=t.id
      WHERE t.state='active' AND (t.is_chat OR t.id=$1 AND t.in_workspace AND t.codex_visible)
      AND m.lesson<>'episode' AND m.origin='owner' AND NOT m.disputed AND m.after_seq<$2
      AND (m.expires_at IS NULL OR m.expires_at>now())
      AND (m.area='' OR m.area=topic_area($1))
      AND (m.category='communication' OR ($3 AND (m.category IN ('identity','conventions')
           OR (m.category IN ('about','core') AND t.id=$1))))
      ORDER BY m.category='identity' DESC,m.category='communication' DESC,t.is_chat,m.observed_at DESC,m.id`, j.topic, j.seq, j.callback == "")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	remaining := 3072
	var entries []profileEntry
	for rows.Next() {
		var global bool
		var ref, category, text string
		var revision int64
		if err := rows.Scan(&global, &ref, &revision, &category, &text); err != nil {
			return nil, err
		}
		if len(entries) >= 8 {
			break
		}
		if err := content.Memory.Load(&text); err != nil {
			return nil, err
		}
		if category == "communication" {
			text = writingGuidance(text)
		}
		if len(text) > remaining {
			continue
		}
		file := map[string]string{"identity": "IDENTITY.md", "communication": "SOUL.md", "about": "USER.md", "core": "MEMORY.md", "conventions": "AGENTS.md"}[category]
		if !global {
			file = "topic/" + file
		}
		entries = append(entries, profileEntry{file, text})
		j.profileRefs = append(j.profileRefs, ref)
		j.profileVersions = append(j.profileVersions, fmt.Sprintf("%s · r%d", file, revision))
		remaining -= len(text)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	past, err := j.episodes(ctx, tx, remaining, 8-len(entries))
	return append(entries, past...), err
}

// Check again under the commit lock. A corrected, expired or reclassified
// preference must also invalidate a response recovered after a restart.
func (j *Job) checkProfile(ctx context.Context, tx pgx.Tx) error {
	if j.identityRev == 0 && len(j.profileRefs) == 0 {
		return nil
	}
	var valid bool
	err := tx.QueryRow(ctx, `SELECT identity_rev=$1 AND NOT EXISTS (
      SELECT FROM unnest($2::uuid[]) used(ref) LEFT JOIN memory_records m ON used.ref=m.ref
      WHERE m.ref IS NULL OR m.disputed OR m.expires_at<=now()
      OR (m.area<>'' AND m.area IS DISTINCT FROM topic_area($3))) FROM chat_automation`, j.identityRev, j.profileRefs, j.topic).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrWorkChanged
	}
	return nil
}

// The label is a preference for ordering information, not an opening line.
// Keep the editable selection intact and leave free-form instructions alone.
func writingGuidance(text string) string {
	if !strings.HasPrefix(text, "Written replies\n") {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "Reply instructions:") {
			break
		}
		switch line {
		case "Start replies with: What changed.":
			lines[i] = "When an existing plan changes, explain the difference and its impact naturally before offering options. For new requests and ordinary conversation, respond directly. Avoid recurring headings or stock openings."
		case "Start replies with: A recommendation.":
			lines[i] = "When advice is requested, lead naturally with your recommendation."
		case "Start replies with: The trade-offs.":
			lines[i] = "When comparing options, explain the main trade-off early in the answer."
		case "Start replies with: The answer.":
			lines[i] = "Answer direct questions first, then add context as needed."
		}
	}
	return strings.Join(lines, "\n")
}
