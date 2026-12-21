package chat

import (
	"context"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Suggested labels appear only in the owner's editor. No transcripts,
// contacts or model-generated explanations are copied into the profile.
type TopicContext struct {
	Area           string `json:"area,omitempty"`
	Responsibility string `json:"responsibility,omitempty"`
	State          string `json:"state"`
}

const ownerContext = `CASE WHEN context_state<>'' THEN jsonb_build_object('state',context_state,'area',context_area,'responsibility',context_role) END`
const promptContext = `CASE WHEN context_state='confirmed' THEN ` + ownerContext + ` WHEN context_state<>'' THEN jsonb_build_object('state',context_state) END`

func setTopicContext(ctx context.Context, tx pgx.Tx, id string, rev int64, area, role, action string) error {
	if !ValidID(id) || rev < 1 {
		return ErrWorkInvalid
	}
	state := "confirmed"
	switch action {
	case "clear":
		if area != "" || role != "" {
			return ErrWorkInvalid
		}
		state = "cleared"
	case "save", "suggest":
		if !agenttools.ValidContext(area, role) {
			return ErrWorkInvalid
		}
		if action == "suggest" {
			state = "suggested"
		}
	default:
		return ErrWorkInvalid
	}
	if state == "confirmed" {
		if _, err := tx.Exec(ctx, `UPDATE attention_settings SET areas=jsonb_set(areas,ARRAY[$1::text],'{"mode":"anytime"}'),rev=rev+1 WHERE NOT areas ? $1`, area); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE topics SET context_state=$3,context_area=$4,context_role=$5,work_rev=work_rev+1
 WHERE id=$1 AND work_rev=$2 AND state='active' AND NOT is_chat AND in_workspace AND codex_visible
 AND ($3<>'suggested' OR context_state='')`, id, rev, state, area, role)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (j *Job) classifyTopic(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, id string, rev int64) error {
	if !j.interactive || j.scheduled || j.event || j.callback != "" || j.task != "" || j.file != nil || currentOnly(j.owner) || id == "" || !j.main && j.topic != id {
		return ErrWorkInvalid
	}
	var prior []string
	if !j.main {
		for _, line := range j.history {
			if line.Author == "owner" {
				prior = append(prior, line.Body)
			}
		}
	}
	if !p.ContextEvidence(j.owner, prior) {
		return ErrWorkInvalid
	}
	return setTopicContext(ctx, tx, id, rev, p.Area, p.Responsibility, p.State)
}
