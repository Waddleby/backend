package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/content"
)

func readIdentity(key string) (Identity, error) {
	if err := content.Identity.Load(&key); err != nil {
		return Identity{}, err
	}
	name, color, ok := strings.Cut(key, "\nColor: ")
	if !ok || !strings.HasPrefix(name, "Name: ") || !strings.HasSuffix(color, "\n") {
		return Identity{}, errors.New("invalid identity file")
	}
	return Identity{Name: strings.TrimPrefix(name, "Name: "), Color: strings.TrimSuffix(color, "\n")}, nil
}

func markdown(title, body string) []byte { return []byte("# " + title + "\n\n" + body) }

func loadMarkdown(kind content.Kind, title string, text *string) error {
	b, err := kind.Read(*text)
	if err != nil {
		return err
	}
	body, ok := strings.CutPrefix(string(b), "# "+title+"\n\n")
	if !ok {
		return errors.New("owner file title does not match the index")
	}
	*text = body
	return nil
}

// Resolve the file after applying topic visibility and version checks.
// Historical receipts include the decision prefix in their signature.
func evidenceText(kind, title, value string) (string, error) {
	if kind == "calls" {
		return callText(value)
	}
	at := strings.LastIndex(value, "\n") + 1
	body := value[at:]
	if err := loadMarkdown(content.Document, title, &body); err != nil {
		return "", err
	}
	return value[:at] + body, nil
}

func putDocument(ctx context.Context, tx pgx.Tx, title, body string) (string, error) {
	return content.Document.Put(ctx, tx, markdown(title, body))
}

func (s *Store) collectContent(ctx context.Context) error {
	now := time.Now().Unix()
	due := s.nextCollection.Load()
	if due > now || !s.nextCollection.CompareAndSwap(due, now+300) {
		return nil
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM meeting_history h WHERE h.occurred<now()-interval '90 days' OR EXISTS(
 SELECT FROM chat_schedule_runs r JOIN messages m ON r.message_id=m.id WHERE r.id=h.run_id AND m.erased_at IS NOT NULL)`); err != nil {
			return err
		}
		return content.Collect(ctx, tx)
	})
}
