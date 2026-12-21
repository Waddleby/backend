package chat

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// SignalRef identifies the source the owner saw when arming a plan.
// A connector revision is opaque and changes on account replacement.
type SignalRef struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Version string `json:"version"`
}

type SignalSource struct {
	SignalRef
	Main  bool   `json:"main,omitzero"`
	Title string `json:"title"`
	Topic string `json:"topicId,omitempty"`
}
type PlanSignal struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Matched     bool   `json:"matched"`
	Unavailable bool   `json:"unavailable"`
}

const visibleSources = `(SELECT jsonb_agg(jsonb_build_object('kind',kind,'id',reference,'version',version,
 'title',title,'topicId',topic_id) ORDER BY kind,title,reference)
 FROM plan_sources WHERE selectable)`

// Only a match crosses the boundary. In particular the public research
// question never interpolates a watch value, connector body or resource ID.
func armSignal(ctx context.Context, tx pgx.Tx, task string, ref *SignalRef) error {
	if _, err := tx.Exec(ctx, "DELETE FROM task_signals WHERE task_id=$1", task); err != nil {
		return err
	}
	if ref == nil {
		return nil
	}
	if !agenttools.Text(ref.ID, 240) || !agenttools.Text(ref.Version, 64) {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO task_signals(task_id,kind,reference,title,binding,baseline)
  SELECT t.id,s.kind,s.reference,s.title,s.binding,s.version FROM plan_sources s JOIN chat_tasks t ON t.id=$1
  WHERE s.selectable AND s.kind=$2 AND s.reference=$3 AND s.version=$4
  AND (s.topic_id IS NULL OR s.topic_id=t.topic_id OR
   (s.kind='homeassistant' AND EXISTS(SELECT FROM topics WHERE id=s.topic_id AND is_chat)))`,
		task, ref.Kind, ref.ID, ref.Version)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (j *Job) resolveSignal(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, message string) (*SignalRef, error) {
	kind, ref := p.Integration, p.Destination
	if kind == "" {
		return nil, nil
	}
	// Never resolve a model-supplied title against older objects. Titles
	// are aliases scoped to the single reply which creates the source.
	switch kind {
	case "monitor", "homeassistant":
		if kind == "monitor" {
			for _, m := range j.observedMonitors {
				if m.ID == ref && m.Status == "active" {
					return &SignalRef{kind, ref, strconv.FormatInt(m.Rev, 10)}, nil
				}
			}
		} else {
			for _, w := range j.observedWatches {
				if w.ID == ref {
					return &w.SignalRef, nil
				}
			}
		}
		rows, err := tx.Query(ctx, `SELECT s.reference,s.version FROM plan_sources s WHERE s.kind=$1 AND s.selectable AND lower(s.title)=lower($2)
 AND (s.kind='monitor' AND EXISTS(SELECT FROM chat_schedule_links l WHERE l.message_id=$3 AND l.schedule_id::text=s.reference)
 OR s.kind='homeassistant' AND EXISTS(SELECT FROM home_watches w WHERE w.message_id=$3 AND w.id::text=s.reference))`, kind, ref, message)
		if err != nil {
			return nil, err
		}
		src, err := pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (SignalRef, error) {
			v := SignalRef{Kind: kind}
			err := r.Scan(&v.ID, &v.Version)
			return v, err
		})
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
			return nil, ErrWorkInvalid
		}
		return &src, err
	case "github", "linear", "notion":
		for _, a := range j.connectors {
			if a.ID != kind {
				continue
			}
			for _, r := range a.Resources {
				if r.ID == ref && !r.Excluded && r.Version != "" && strings.TrimSpace(ref) == ref {
					return &SignalRef{kind, ref, fmt.Sprintf("%x", sha256.Sum256([]byte(a.User+"\x1f"+r.Version)))}, nil
				}
			}
		}
	}
	return nil, ErrWorkInvalid
}
