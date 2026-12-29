package chat

import (
	"context"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/content"
)

// savedWishes returns what the owner saved about the language, length and tone
// of messages. A role does not search for a wish it has never seen. Only stated
// global notes count, never a guess, a suggestion or a note of a topic.
func (j *Job) savedWishes(ctx context.Context, tx pgx.Tx, categories ...string) ([]string, error) {
	j.wishRefs = nil
	rows, err := tx.Query(ctx, `SELECT m.ref::text,m.content_key FROM memory_records m JOIN topics t ON t.id=m.book
 WHERE t.is_chat AND m.category=ANY($2) AND m.origin IN ('owner','assistant') AND m.lesson<>'episode'
 AND NOT m.disputed AND (m.expires_at IS NULL OR m.expires_at>now()) AND (m.area='' OR m.area=topic_area($1))
 ORDER BY m.category='communication' DESC,m.observed_at DESC,m.id LIMIT 8`, j.topic, categories)
	if err != nil {
		return nil, err
	}
	var wishes []string
	var ref, text string
	remaining := 3072
	_, err = pgx.ForEachRow(rows, []any{&ref, &text}, func() error {
		if err := content.Memory.Load(&text); err != nil {
			return err
		}
		if text = writingGuidance(text); len(text) <= remaining {
			remaining -= len(text)
			wishes, j.wishRefs = append(wishes, text), append(j.wishRefs, ref)
		}
		return nil
	})
	return wishes, err
}

// messageWishes carry their own rule. The fixed instructions stay the same with
// and without them, so the provider can reuse its cache.
type messageWishes struct {
	Use   string   `json:"use"`
	Notes []string `json:"notes"`
}

const wishRule = "The owner saved these wishes about how messages to them read. Write every text the owner will read in the language, length and tone they ask for, also when the evidence is in another language. They decide nothing else: not whether or how urgently you report, not where it goes, not an exact reply such as NO_UPDATE, a verbatim quote or a draft for someone else. A short text still names the one fact and time that matter. Never mention the wishes."

// wishesForNotice leaves out delivery notes. They say when to interrupt, and a
// role that decides about that looks them up itself.
func (j *Job) wishesForNotice(ctx context.Context, tx pgx.Tx) (*messageWishes, error) {
	notes, err := j.savedWishes(ctx, tx, "communication")
	if err != nil || len(notes) == 0 {
		return nil, err
	}
	return &messageWishes{wishRule, notes}, nil
}
