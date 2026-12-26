package chat

import (
	"context"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const codeSource = "login_code"

type mailCode struct{ resource, sender, code string }

// LoginCodes tells the gateway what to do with login codes in mail.
func (s *Store) LoginCodes(ctx context.Context) (string, error) {
	var v string
	err := s.db.QueryRow(ctx, "SELECT login_codes FROM attention_settings").Scan(&v)
	return v, err
}

// chooseCodes is for the owner's own command. No model tool reaches it, so a
// mail cannot talk Pip into reading codes.
func (c WorkChange) chooseCodes(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target != "" || c.Rev < 1 || c.Title != "" || c.At != "" || c.Answer != "" || !slices.Contains([]string{"hide", "notify", "show"}, c.Status) {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, "UPDATE attention_settings SET login_codes=$2,rev=rev+1 WHERE rev=$1", c.Rev, c.Status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	if c.Status != "notify" {
		_, err = tx.Exec(ctx, "DELETE FROM login_codes")
	}
	return err
}

var codeShape = regexp.MustCompile(`^[A-Za-z0-9-]{4,24}$`)

// tellCodes shows a new code to the owner at once, at any hour, because it
// soon expires. The message itself never has the code, so no later prompt can
// quote it. A muted sender records no event and gets no message.
func (s *Store) tellCodes(ctx context.Context, tx pgx.Tx, c *pollClaim, codes []mailCode, now time.Time) error {
	var mode string
	if err := tx.QueryRow(ctx, "SELECT login_codes FROM attention_settings").Scan(&mode); err != nil || mode != "notify" {
		return err
	}
	for _, v := range codes {
		if !codeShape.MatchString(v.code) {
			continue
		}
		var id, main, source, resource, address, stored string
		if err := tx.QueryRow(ctx, `SELECT e.id::text,(SELECT id::text FROM topics WHERE is_chat),`+eventAddress+`
 FROM connector_events e WHERE e.connector=$1 AND e.account=$2 AND e.resource_id=$3 ORDER BY e.received_at DESC LIMIT 1`, c.id, c.principal, v.resource).Scan(&id, &main, &source, &resource, &address, &stored); err != nil {
			return err
		}
		sender := "an unknown sender"
		if signInSender.MatchString(v.sender) {
			sender = v.sender
		}
		body := "Login code from " + sender + ". Never share it, even if someone asks."
		if link := eventLink(source, resource, address, stored); link != "" {
			body += "\n\n" + link
		}
		mid := newID()
		if _, err := appendMessage(ctx, tx, main, mid, body, nil, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO login_codes(message_id,code) VALUES($1,$2)", mid, v.code); err != nil {
			return err
		}
		// A watch or commitment the owner set up still gets its own review.
		tag, err := tx.Exec(ctx, `UPDATE connector_events SET triage='local',state='delivered',reason=$2,body='',finished_at=now(),notice_at=$3,counted=false,topic_id=$4,message_id=$5,
 explanation='This email had a login code, so I sent it to you directly.' WHERE id=$1 AND id IN (SELECT e.id`+unclaimedMail+`)`, id, codeSource, now, main, mid)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if err := recordNotice(ctx, tx, id, "event", "delivered", codeSource, &mid); err != nil {
				return err
			}
		}
		if err := queueAlert(ctx, tx, mid, "urgent"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) expireCodes(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `WITH gone AS (DELETE FROM login_codes WHERE expires_at<=now() RETURNING message_id)
 DELETE FROM chat_push WHERE message_id IN (SELECT message_id FROM gone)`)
	return err
}
