package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

type KnowledgeEdge struct {
	ID         string    `json:"id"`
	Topic      string    `json:"topicId"`
	Src        string    `json:"src"`
	Subject    string    `json:"subject"`
	Relation   string    `json:"relation"`
	Dst        string    `json:"dst"`
	Object     string    `json:"object"`
	Proof      string    `json:"proof"`
	Observed   time.Time `json:"observed"`
	Certainty  string    `json:"certainty"`
	Correction string    `json:"correction,omitempty"`
	Hidden     bool      `json:"hidden,omitzero"`
	Rev        int64     `json:"rev"`
}

const knowledgeRows = `(SELECT jsonb_agg(edges ORDER BY observed DESC,id) FROM
 (SELECT * FROM knowledge_edges ORDER BY observed DESC,id LIMIT 120) edges)`

func knowledgeContext(ctx context.Context, tx pgx.Tx, topic string) ([]string, error) {
	var facts []string
	err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT left(CASE WHEN correction<>'' THEN 'Owner correction · '||correction
 ELSE certainty||' · '||subject||' → '||relation||' → '||object||' · '||proof END,360)
 FROM knowledge_edges WHERE "topicId"=$1 AND NOT hidden ORDER BY (correction<>'') DESC,observed DESC,id LIMIT 10)`, topic).Scan(&facts)
	return facts, err
}
func (c WorkChange) changeRelationship(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || !ValidID(c.Target) || c.Title != "" || c.At != "" || c.Restore != 0 || c.Cooldown != "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	if c.Status == "correct" {
		if !agenttools.Text(c.Answer, 240) {
			return ErrWorkInvalid
		}
	} else if (c.Status != "hide" && c.Status != "undo") || c.Answer != "" {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO relationship_feedback(id,correction,hidden,rev)
 SELECT id,$3,$4,rev+1 FROM knowledge_edges WHERE id=$1 AND rev=$2
 ON CONFLICT(id) DO UPDATE SET correction=excluded.correction,hidden=excluded.hidden,rev=excluded.rev
 WHERE relationship_feedback.rev=$2`, c.Target, c.Rev, c.Answer, c.Status == "hide")
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}
