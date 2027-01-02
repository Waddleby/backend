package chat

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/content"
)

// Only owner-approved context is preloaded. Other notes remain available
// through scoped recall. The display path is never used for filesystem I/O.
type profileEntry struct {
	File string `json:"file,omitempty"`
	Text string `json:"text"`
	// When the owner last reworded the note, and how many messages they have
	// sent in this conversation since. Earlier ones may state the old version.
	Corrected string `json:"corrected,omitempty"`
	Since     int    `json:"ownerMessagesSince,omitzero"`
}

// One correction as seen from conversation $1 at sequence $2.
const noteCorrection = `m.corrected_at,CASE WHEN m.corrected_at IS NULL THEN 0 ELSE (SELECT count(*) FROM messages said JOIN chat_entries e ON e.message_id=said.id
      WHERE said.topic_id=$1 AND said.author='owner' AND said.erased_at IS NULL AND said.created_at>m.corrected_at
      AND NOT e.private_input AND NOT e.memory_command AND e.seq<$2) END`

func correctedOn(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

const maxCorrected = 2048

// corrections accompanies the replayed conversation. A reworded note leaves
// older messages in place, so every prompt that contains them also needs the
// current wording, newest first. The old wording is never stored or repeated.
func (j *Job) corrections(ctx context.Context, tx pgx.Tx) (entries []profileEntry, missing *missingCorrections, err error) {
	if currentOnly(j.owner) {
		return nil, nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT m.ref::text,m.revision,m.content_key,m.area,m.area IN ('',topic_area($1)),`+noteCorrection+`
      FROM memory_records m JOIN topics t ON m.book=t.id
      WHERE m.corrected_at IS NOT NULL AND t.state='active' AND (t.is_chat OR t.id=$1 AND t.in_workspace)
      AND (m.lesson<>'episode' OR t.id=$1) AND NOT m.disputed AND m.after_seq<$2
      AND (m.expires_at IS NULL OR m.expires_at>now())
      AND m.ref<>ALL(coalesce($3::uuid[],'{}'))
      ORDER BY m.corrected_at DESC,m.ref`, j.topic, j.seq, j.profileRefs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	remaining := maxCorrected
	var left missingCorrections
	for rows.Next() {
		var ref, area string
		var here bool
		var revision int64
		var at *time.Time
		var e profileEntry
		if err := rows.Scan(&ref, &revision, &e.Text, &area, &here, &at, &e.Since); err != nil {
			return nil, nil, err
		}
		if !here {
			// Main Chat covers every area, but learns only that there is one.
			if j.main && !slices.Contains(left.Areas, area) {
				left.Areas = append(left.Areas, area)
			}
			continue
		}
		if err := content.Memory.Load(&e.Text); err != nil {
			return nil, nil, err
		}
		if len(e.Text) > remaining {
			left.More++
			continue
		}
		remaining -= len(e.Text)
		e.Corrected = correctedOn(at)
		entries = append(entries, e)
		j.profileRefs = append(j.profileRefs, ref)
		j.profileVersions = append(j.profileVersions, fmt.Sprintf("Corrected note · r%d", revision))
	}
	if left.More > 0 || len(left.Areas) > 0 {
		missing = &left
	}
	return entries, missing, rows.Err()
}

// missingCorrections tells the model that a note it cannot see was reworded.
type missingCorrections struct {
	More  int      `json:"notShown,omitzero"`
	Areas []string `json:"areas,omitempty"`
}

func (j *Job) profile(ctx context.Context, tx pgx.Tx) ([]profileEntry, error) {
	j.profileRefs = nil
	j.profileVersions = nil
	if !j.interactive || j.task != "" || j.file != nil || j.scheduled || j.event || j.private != nil || j.research || currentOnly(j.owner) {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT t.is_chat,m.ref::text,m.revision,m.category,m.content_key,`+noteCorrection+`
      FROM memory_records m JOIN topics t ON m.book=t.id
      WHERE t.state='active' AND (t.is_chat OR t.id=$1 AND t.in_workspace)
      AND m.lesson<>'episode' AND m.origin='owner' AND NOT m.disputed AND m.after_seq<$2
      AND (m.expires_at IS NULL OR m.expires_at>now())
      AND (m.area='' OR m.area=topic_area($1))
      AND (m.category='communication' OR m.category IN ('identity','conventions')
           OR (m.category IN ('about','core') AND t.id=$1))
      ORDER BY m.category='identity' DESC,m.category='communication' DESC,t.is_chat,m.observed_at DESC,m.id`, j.topic, j.seq)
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
		var at *time.Time
		var since int
		if err := rows.Scan(&global, &ref, &revision, &category, &text, &at, &since); err != nil {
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
		entries = append(entries, profileEntry{File: file, Text: text, Corrected: correctedOn(at), Since: since})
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
// preference must also invalidate a response recovered after a restart. The
// turn then starts over with the current notes. Tasks and scheduled turns never
// load the assistant's name, so only their notes count.
func (j *Job) checkProfile(ctx context.Context, tx pgx.Tx) error {
	if j.identityRev == 0 && len(j.profileRefs) == 0 {
		return nil
	}
	var valid bool
	err := tx.QueryRow(ctx, `SELECT ($4 OR identity_rev=$1) AND NOT EXISTS (
      SELECT FROM unnest($2::uuid[]) used(ref) LEFT JOIN memory_records m ON used.ref=m.ref
      WHERE m.ref IS NULL OR m.disputed OR m.expires_at<=now()
      OR (m.area<>'' AND m.area IS DISTINCT FROM topic_area($3))) FROM chat_automation`, j.identityRev, j.profileRefs, j.topic, j.task != "" || j.scheduled).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errNewInput
	}
	return nil
}

// The fixed choices of the reply style form in the apps.
var replyChoices = map[string][]string{
	"Base style and tone: ": {"Professional.", "Friendly.", "Candid.", "Quirky.", "Efficient.", "Cynical."},
	"Warmth: ":              {"More.", "Less."},
	"Enthusiasm: ":          {"More.", "Less."},
	"Emoji: ":               {"More.", "Less."},
	"Visual answers: ":      {"Simple."},
	"Headings and lists: ":  {"More.", "Less."},
	"Start replies with: ":  {"The answer.", "A recommendation.", "What changed.", "The trade-offs."},
	"Level of detail: ":     {"Brief.", "Summary and next steps.", "Detailed."},
}

// ownFields returns the fields of a profile form that hold the owner's own
// words. The apps save a form as one note. Any other note is not a form.
func ownFields(body string) (fields []string, form bool) {
	labels := []string{"My full name is ", "Call me ", "My occupation is ", "My home base is "}
	rest, style := strings.CutPrefix(body, "Written replies\n")
	last := "More about me: "
	if style {
		labels, last = nil, "Reply instructions: "
	}
	for rest != "" {
		// The last field can have several lines.
		if strings.HasPrefix(rest, last) {
			return append(fields, last), true
		}
		line, next, _ := strings.Cut(rest, "\n")
		rest = next
		if at := strings.Index(line, ": "); style && at >= 0 && slices.Contains(replyChoices[line[:at+2]], line[at+2:]) {
			continue
		}
		at := slices.IndexFunc(labels, func(l string) bool { return strings.HasPrefix(line, l) })
		if at < 0 {
			return nil, false
		}
		fields = append(fields, labels[at])
	}
	return fields, true
}

// onlyReplyChoices reports a style note without a word of the owner's own.
// The apps remove it when every choice returns to its default.
func onlyReplyChoices(body string) bool {
	fields, form := ownFields(body)
	return form && len(fields) == 0
}

// clearsProfileField reports an edit that removes a whole field the owner had
// written. The rest of the form stays, but that is forgetting all the same.
func clearsProfileField(old, next string) bool {
	before, form := ownFields(old)
	after, still := ownFields(next)
	return form && still && slices.ContainsFunc(before, func(f string) bool { return !slices.Contains(after, f) })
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
