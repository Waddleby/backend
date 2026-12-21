package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type eventTarget struct {
	ID       string `json:"id"`
	Topic    string `json:"topicId"`
	Label    string `json:"goal"`
	Revision int64  `json:"revision"`
}

func eventWorkers(ctx context.Context, tx pgx.Tx, j *Job) ([]eventTarget, error) {
	rows, err := tx.Query(ctx, `SELECT a.id::text,a.topic_id::text,left(a.routing_label,120),a.revision
       FROM agent_jobs a JOIN topics t ON t.id=a.topic_id
       WHERE a.kind='worker' AND a.parent_id IS NULL AND a.state IN('running','waiting','queued','ready')
       AND a.routing_label<>'' AND a.expires_at>now() AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
       ORDER BY a.updated_at DESC,a.id LIMIT 8`)
	if err != nil {
		return nil, err
	}
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[eventTarget])
	if err != nil {
		return nil, err
	}
	var allowed []eventTarget
	j.routes = map[string]eventTarget{}
	for _, r := range targets {
		if r.Topic != j.topic && j.targets[r.Topic] == 0 {
			continue
		}
		j.routes[r.ID] = r
		allowed = append(allowed, r)
	}
	return allowed, nil
}

// Only the owner of a listed, still-current routing label may be woken.
// Normal quiet hours govern later delivery by the speaker, not this handoff.
func (j *Job) routeToWorker(ctx context.Context, tx pgx.Tx, d decision, body string) error {
	r, ok := j.routes[d.Worker]
	if !ok || r.Topic != d.Topic {
		return ErrWorkChanged
	}
	var current bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_jobs j WHERE id=$1 AND topic_id=$2 AND revision=$3 AND
       parent_id IS NULL AND state IN ('running','waiting','queued','ready') AND routing_label<>'' AND expires_at>now())`,
		r.ID, r.Topic, r.Revision).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrWorkChanged
	}
	if err := signalWorker(ctx, tx, r.ID, "event", body); err != nil {
		return err
	}
	// Subsequent events from this same accepted batch may use the same route.
	r.Revision++
	j.routes[r.ID] = r
	return nil
}
