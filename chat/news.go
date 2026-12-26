package chat

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	newsSection = "News"
	// More than fits a brief, so a focus has something to choose from.
	newsChoice = 16
	newsLimit  = 6
	// The objective a model gets when a focus has to choose.
	selectArticles = "Select articles."
)

func (c *pollClaim) storeArticles(ctx context.Context, tx pgx.Tx, now time.Time) error {
	for _, a := range c.cursor.Articles {
		at, err := time.Parse(time.RFC3339, a.Published)
		if err != nil || a.ID == "" || a.Title == "" || a.Link == "" {
			return ErrWorkInvalid
		}
		if _, err := tx.Exec(ctx, `INSERT INTO feed_articles(account,id,feed,title,link,published,seen_at) VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT(account,id) DO UPDATE SET title=excluded.title,link=excluded.link`, c.principal, a.ID, a.Feed, a.Title, a.Link, at, now); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, "DELETE FROM feed_articles WHERE published<$1::timestamptz-interval '14 days'", now)
	return err
}

// addNews offers articles of the last two days from feeds that are still
// connected. A brief skips those it already showed.
func (b *MessageBrief) addNews(ctx context.Context, tx pgx.Tx, p BriefPlan, now time.Time) error {
	limit := newsLimit
	if p.newsOnly() {
		limit = newsChoice
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (published,title) f.title||' · '||f.feed,f.link FROM feed_articles f
 JOIN mcp_polls p ON p.principal=f.account AND p.route=p.connector AND p.route LIKE 'feeds\_%' AND p.last_success IS NOT NULL
 WHERE f.published>$1::timestamptz-interval '48 hours' AND ($2='' OR mcp_area(p.route,p.principal) IN ('',$2))
 ORDER BY published DESC,title LIMIT $3`, now, p.Area, limit)
	if err != nil {
		return err
	}
	var text, link string
	_, err = pgx.ForEachRow(rows, []any{&text, &link}, func() error {
		b.note(newsSection, text+" [Open in browser]("+link+")")
		return nil
	})
	return err
}

func (p BriefPlan) newsOnly() bool { return len(p.Sections) == 1 && p.Sections[0] == "news" }

// trimNews keeps the newest when no focus made a choice.
func (b *MessageBrief) trimNews() {
	for i := range b.Sections {
		if b.Sections[i].Title == newsSection {
			b.Sections[i].Items = slices.Clip(b.Sections[i].Items[:min(len(b.Sections[i].Items), newsLimit)])
		}
	}
}
