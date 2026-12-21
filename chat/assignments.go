package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type Assignment struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
	Due    string `json:"due,omitempty"`
}
type workSignal struct {
	Ref    string    `json:"ref,omitempty"`
	Title  string    `json:"title"`
	Due    string    `json:"due,omitempty"`
	Closed bool      `json:"closed,omitempty"`
	Seen   time.Time `json:"seen"`
}

const assignmentRows = `(SELECT jsonb_agg(x ORDER BY x.due,x.title,x.id) FROM (
 SELECT id,title,due,source FROM commitment_assignments WHERE commitment IS NULL
 ORDER BY due,title,id LIMIT 100) x)`

// A full Tasks snapshot replaces the previous one only after the last page.
// Linear and GitHub send deltas. Never join or mark work done by title.
func (c *pollClaim) storeWork(ctx context.Context, tx pgx.Tx, now time.Time) (bool, error) {
	if c.source.Service != "tasks" && c.source.Service != "linear" && c.source.Service != "github" {
		return false, nil
	}
	m := map[string]workSignal{}
	if c.last != nil && c.source.Service != "tasks" {
		if err := tx.QueryRow(ctx, "SELECT assignments FROM mcp_polls WHERE route=$1 AND lease=$2", c.source.ID, c.lease).Scan(&m); err != nil {
			return false, err
		}
	}
	for id, s := range m {
		if now.Sub(s.Seen) > 14*24*time.Hour {
			delete(m, id)
		}
	}
	for id, s := range c.cursor.Work {
		if s.Closed {
			delete(m, id)
		} else {
			m[id] = s
		}
	}
	tag, err := tx.Exec(ctx, "UPDATE mcp_polls SET assignments=$3 WHERE route=$1 AND lease=$2 AND assignments<>$3", c.source.ID, c.lease, m)
	return tag.RowsAffected() > 0, err
}
