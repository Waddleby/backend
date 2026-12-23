package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Area briefs fail closed. Only a confirmed project relationship on the
// current calendar account can classify an event. A clash stays unassigned.
type calendarLink struct {
	Link
	Area string `json:"area"`
}

func calendarLinks(ctx context.Context, tx pgx.Tx) ([]calendarLink, error) {
	var links []calendarLink
	err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+linkFields+`||jsonb_build_object('area',CASE WHEN t.context_state='confirmed' THEN t.context_area ELSE '' END))
 FROM active_context_links l JOIN topics t ON t.id=l.topic_id
 WHERE l.connector='google' AND l.kind='project' AND NOT t.is_chat`).Scan(&links)
	return links, err
}

func calendarArea(links []calendarLink, id, title string) string {
	area := ""
	for _, l := range links {
		if l.Area == "" || !l.matches(id, title) {
			continue
		}
		if area != "" && area != l.Area {
			return ""
		}
		area = l.Area
	}
	return area
}
func matchesAccountCalendar(links []calendarLink, area, assigned, id, title string) bool {
	if assigned != "" {
		return area == "" || assigned == area
	}
	return calendarMatches(links, area, id, title)
}
func calendarMatches(links []calendarLink, area, id, title string) bool {
	if area == "" {
		return true
	}
	matched := false
	for _, l := range links {
		if !l.matches(id, title) {
			continue
		}
		if l.Area != area {
			return false
		}
		matched = true
	}
	return matched
}

// Only already published notices can appear. Keep raw events, draft
// bodies and held notices out of a second conversation.
func recentUpdates(ctx context.Context, tx pgx.Tx, topic, area string, now time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT CASE WHEN t.is_chat THEN '' ELSE t.name||' · ' END||left(split_part(m.body,E'\n\n',1),320),`+eventAddress+`
 FROM connector_events e JOIN messages m ON m.id=e.message_id JOIN topics t ON t.id=m.topic_id
 JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 JOIN wake_status v ON v.id=e.id AND v.reason=''
 WHERE e.state='delivered' AND m.erased_at IS NULL AND m.created_at>=$1 AND m.created_at<=$2
 AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND ($3='' OR t.id::text=$3) AND ($4='' OR notice_delivery_area(e.id,t.id,e.notice_area)=$4) AND attention_allowed(notice_delivery_area(e.id,t.id,e.notice_area),$5::text::timestamp,e.important)
 AND NOT EXISTS(SELECT FROM chat_briefs b WHERE b.message_id=m.id)
 AND NOT EXISTS(SELECT FROM chat_requests r WHERE r.message_id=m.id)
 ORDER BY m.created_at DESC,m.id LIMIT 5`, now.Add(-24*time.Hour), now, topic, area, wall(now))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var text, source, resource, address, stored string
		err := row.Scan(&text, &source, &resource, &address, &stored)
		return withLink(text, eventLink(source, resource, address, stored)), err
	})
}
