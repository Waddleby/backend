package chat

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// The worker resolves a contiguous phrase from the actual owner message.
// A model-supplied ID, a forwarded note and a keyword in an attachment are
// never authority to open another project's data. A caller says "the lamp"
// and means the project "New reading lamp", so a call also takes a full title.
func (j *Job) consult(ctx context.Context, tx pgx.Tx, attempt, phrase, section, compare string, shift int) (turn.SnapshotPage, error) {
	var page turn.SnapshotPage
	if !j.main || phrase == "" || !slices.Contains(turn.SectionsFor(j.call != ""), section) {
		return page, ErrWorkInvalid
	}
	if section == "impact" {
		if compare != "" || shift < -3660 || shift > 3660 {
			return page, ErrWorkInvalid
		}
		// Persist only the signed offset, not the owner's question. Recompute
		// this exact projection at commit and when opening the receipt.
		section += "/" + strconv.Itoa(shift)
	} else if shift != 0 {
		return page, ErrWorkInvalid
	}
	names := []string{phrase}
	if compare != "" {
		if len(compare) > 160 || strings.TrimSpace(compare) == "" || strings.ContainsRune(compare, 0) {
			return page, ErrWorkInvalid
		}
		names = append(names, compare)
	}
	var ids []string
	allTitles := true
	for _, name := range names {
		var matches []string
		var full bool
		err := tx.QueryRow(ctx, `WITH term AS (SELECT trim(regexp_replace(lower($1::text),'[^[:alnum:]]+',' ','g')) AS words)
        , matched AS (SELECT t.id,t.name FROM topics t,term,messages m
          WHERE m.id=$2 AND m.author='owner' AND m.erased_at IS NULL AND m.topic_id=$3
          AND t.state='active' AND t.in_workspace AND NOT t.is_chat
          AND words<>'' AND ($4 AND lower(t.name)=lower(trim($1)) OR strpos(' '||regexp_replace(lower(m.body),'[^[:alnum:]]+',' ','g')||' ',' '||words||' ')>0)
          AND strpos(' '||regexp_replace(lower(t.name),'[^[:alnum:]]+',' ','g')||' ',' '||words||' ')>0 LIMIT 2)
        SELECT ARRAY(SELECT id::text FROM matched),EXISTS(SELECT FROM matched WHERE lower(name)=lower(trim($1)))`, name, j.id, j.topic, j.call != "").Scan(&matches, &full)
		if err != nil {
			return page, err
		}
		if len(matches) != 1 {
			return page, nil
		}
		if slices.Contains(ids, matches[0]) {
			return page, nil
		}
		ids = append(ids, matches[0])
		allTitles = allTitles && full
	}
	// A date comparison may span several calls when the owner supplies
	// full titles. Keep partial matches and other sections pair-scoped.
	var extra bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM topic_consults
        WHERE attempt=$1 AND NOT (topic_id=ANY($2::uuid[]))
        AND (NOT $3 OR sections-'dates'<>'{}'::jsonb))`, attempt, ids, section == "dates" && allTitles).Scan(&extra); err != nil {
		return page, err
	}
	if extra {
		return page, ErrWorkChanged
	}
	for _, id := range ids {
		fact, signature, err := projectFact(ctx, tx, id, section)
		if err != nil {
			return page, err
		}
		var stamp time.Time
		err = tx.QueryRow(ctx, `INSERT INTO topic_consults(attempt,topic_id,sections)
        VALUES ($1,$2,jsonb_build_object($3::text,$4::text)) ON CONFLICT(attempt,topic_id) DO UPDATE
        SET sections=topic_consults.sections||excluded.sections
        WHERE topic_consults.topic_id=excluded.topic_id
          AND coalesce(topic_consults.sections->>$3,$4)=$4 RETURNING observed_at`, attempt, id, section, signature).Scan(&stamp)
		if errors.Is(err, pgx.ErrNoRows) {
			return page, ErrWorkChanged
		}
		if err != nil {
			return page, err
		}
		fact.Date = stamp.UTC().Format(time.RFC3339)
		if section == turn.ImagesSection {
			images, err := j.savedImages(ctx, tx, id, "")
			if err != nil {
				return page, err
			}
			if len(images.Hits) > 0 {
				fact.Excerpt = images.Hits[0].Excerpt
			}
		}
		page.Hits = append(page.Hits, fact)
	}
	page.Total = len(ids)
	return page, nil
}

// Only structured fields leave the project. Never return transcript, notebook,
// connector data, file text or line-item notes through this path.
func projectFact(ctx context.Context, tx pgx.Tx, id, section string) (turn.ContextHit, string, error) {
	hit := turn.ContextHit{Kind: "project", Status: "current"}
	var title string
	var floor int64
	err := tx.QueryRow(ctx, `SELECT name,coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics t ON b.chat_id=t.id
        WHERE b.chat_id=$1 OR t.is_chat),0) FROM topics WHERE id=$1 AND state='active' AND in_workspace AND NOT is_chat`, id).Scan(&title, &floor)
	if errors.Is(err, pgx.ErrNoRows) {
		return hit, "", ErrWorkChanged
	}
	if err != nil {
		return hit, "", err
	}
	hit.Title = title
	section, offset, _ := strings.Cut(section, "/")
	switch section {
	case "impact":
		days, err := strconv.Atoi(offset)
		if err != nil || days < -3660 || days > 3660 {
			return hit, "", ErrWorkInvalid
		}
		hit.Excerpt, err = projectImpact(ctx, tx, id, days)
		if err != nil {
			return hit, "", err
		}
	case "dates", "budget":
		l, _, err := loadLimits(ctx, tx, id)
		if err != nil {
			return hit, "", err
		}
		if section == "dates" {
			hit.Excerpt = "No project dates set."
			if l.Start != "" {
				hit.Excerpt = fmt.Sprintf("Planned dates %s – %s.", l.Start, l.End)
			}
			break
		}
		b, err := loadBudget(ctx, tx, id)
		if err != nil {
			return hit, "", err
		}
		b.summarize(&l)
		var parts []string
		if l.Budget != "" {
			parts = append(parts, fmt.Sprintf("Limit %s %s (%s)", l.Currency, l.Budget, l.Basis))
		} else {
			parts = append(parts, "No budget limit set")
		}
		parts = append(parts, fmt.Sprintf("People %d", b.People))
		if len(b.Items) == 0 {
			parts = append(parts, "No recorded costs")
		}
		for _, v := range b.Totals {
			line := fmt.Sprintf("%s forecast %s (%s per person)", v.Currency, v.Forecast, v.PerPerson)
			if v.Remaining != "" {
				line += " remaining " + v.Remaining + " total"
			}
			parts = append(parts, line)
		}
		hit.Excerpt = strings.Join(parts, " · ")
	case "progress":
		var done, all int
		err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state='done'),count(*) FROM chat_tasks
            WHERE topic_id=$1 AND state<>'cancelled'`, id).Scan(&done, &all)
		if err != nil {
			return hit, "", err
		}
		hit.Excerpt = fmt.Sprintf("%d of %d tasks complete.", done, all)
	case "history":
		// Give Main Chat landmarks, never another topic's prose or private reasons.
		var events []string
		err := tx.QueryRow(ctx, `SELECT ARRAY(
            SELECT to_char(observed_at AT TIME ZONE 'UTC','YYYY-MM-DD')||' '||kind||' · '||left(title,100)||' ('||state||')'
            FROM owner_evidence WHERE topic_id=$1 AND seq>$2 AND
            (source LIKE 'change/%' OR source LIKE 'document/%' OR source LIKE 'edition/%'
             OR source LIKE 'option/%' OR source LIKE 'quote/%')
            ORDER BY observed_at DESC,source LIMIT 6)`, id, floor).Scan(&events)
		if err != nil {
			return hit, "", err
		}
		hit.Excerpt = "No visible history."
		if len(events) > 0 {
			hit.Excerpt = strings.Join(events, "\n")
		}
	case "selections":
		var picks []string
		err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT l.title||' — '||o.label FROM shortlists l
            JOIN shortlist_options o ON o.list_id=l.id AND o.state='selected'
            JOIN messages m ON m.id=l.message_id JOIN chat_entries e ON e.message_id=m.id
            WHERE l.topic_id=$1 AND m.erased_at IS NULL AND NOT e.private_input AND e.seq>$2
            ORDER BY l.observed_at DESC,l.id LIMIT 5)`, id, floor).Scan(&picks)
		if err != nil {
			return hit, "", err
		}
		hit.Excerpt = "No current selection."
		if len(picks) > 0 {
			hit.Excerpt = "Recent selections (no booking implied) · " + strings.Join(picks, " · ")
		}
	case turn.ImagesSection:
		// The receipt says how many there are. savedImages adds the rest.
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM chat_files f JOIN messages m ON m.id=f.message_id JOIN chat_entries e ON e.message_id=m.id
 WHERE f.topic_id=$1 AND f.kind='image' AND m.author='owner' AND m.erased_at IS NULL AND NOT e.private_input AND e.seq>$2`, id, floor).Scan(&n); err != nil {
			return hit, "", err
		}
		hit.Excerpt = "No saved images."
		if n > 0 {
			hit.Excerpt = fmt.Sprintf("Saved images: %d.", n)
		}
	case turn.ResearchSection:
		if hit.Excerpt, err = projectReports(ctx, tx, id, floor); err != nil {
			return hit, "", err
		}
	default:
		return hit, "", ErrWorkInvalid
	}
	sig := sha256.Sum256(fmt.Appendf(nil, "%d\x00%s\x00%s", floor, title, hit.Excerpt))
	return hit, fmt.Sprintf("%x", sig), nil
}

// projectReports returns the newest public reports. They came from the web
// and hold no private text of the project. The verdict stands at the top.
func projectReports(ctx context.Context, tx pgx.Tx, id string, floor int64) (string, error) {
	var running bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id
 WHERE s.topic_id=$1 AND s.kind='research' AND r.outcome='running')`, id).Scan(&running); err != nil {
		return "", err
	}
	rows, err := tx.Query(ctx, `SELECT to_char(observed_at AT TIME ZONE 'UTC','YYYY-MM-DD'),title,body FROM owner_evidence
 WHERE topic_id=$1 AND kind='research' AND seq>$2 ORDER BY observed_at DESC,source LIMIT 2`, id, floor)
	if err != nil {
		return "", err
	}
	reports, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Date, Title, Body string }])
	if err != nil {
		return "", err
	}
	var parts []string
	if running {
		parts = append(parts, "Another search is still running.")
	}
	for i, r := range reports {
		label, limit := "Newest report", 3000
		if i > 0 {
			label, limit = "Earlier report, superseded where it differs", 800
		}
		parts = append(parts, fmt.Sprintf("%s (%s) on %s:\n%s", label, r.Date, r.Title, excerptAt(r.Body, 1, limit)))
	}
	if len(reports) == 0 {
		parts = append(parts, "No finished research.")
	}
	return strings.Join(parts, "\n\n"), nil
}

// Recompute on commit (including recovery) and when opening Sources checked.
func checkedConsult(ctx context.Context, tx pgx.Tx, attempt string, receipt *Evidence) ([]string, error) {
	rows, err := tx.Query(ctx, "SELECT topic_id::text,sections,observed_at FROM topic_consults WHERE attempt=$1 ORDER BY topic_id", attempt)
	if err != nil {
		return nil, err
	}
	type consultation struct {
		ID       string
		Sections map[string]string
		Stamp    time.Time
	}
	checks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[consultation])
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, check := range checks {
		id, sections, stamp := check.ID, check.Sections, check.Stamp
		ids = append(ids, id)
		for _, name := range slices.Sorted(maps.Keys(sections)) {
			expected := sections[name]
			hit, sig, err := projectFact(ctx, tx, id, name)
			if err != nil && !errors.Is(err, ErrWorkChanged) {
				return nil, err
			}
			if err != nil || sig != expected {
				if receipt == nil {
					return nil, errNewInput
				}
				receipt.Unavailable++
			} else if receipt != nil {
				hit.Date = stamp.UTC().Format(time.RFC3339)
				receipt.Items = append(receipt.Items, hit)
			}
		}
	}
	return ids, nil
}
