package chat

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Mark the question itself. Its connector event can expire first.
const signInSource = "sign_in"

// A sign-in question may stay open for days if the owner missed it. It must
// not hold back updates or checks that wait for an answer in a conversation.
const blockingQuestion = `r.state='pending' AND r.proposal->>'tool'='ask_feedback' AND coalesce(r.proposal->>'source','')<>'` + signInSource + `'`

const (
	signInMine   = "Yes, that was me"
	signInOthers = "No, it wasn’t me"
)

var (
	signInSender = regexp.MustCompile(`^[\w.+=-]{1,64}@[\w-]+(?:\.[\w-]+){1,6}$`)
	mailReply    = regexp.MustCompile(`(?i)^\s*(?:re|fwd?|aw|wg|tr|rif)\s*:`)
	signInKinds  = []struct {
		what    string
		pattern *regexp.Regexp
	}{
		{"a password or recovery change", regexp.MustCompile(`(?i)password (?:was |has been )?(?:changed|reset|updated)\b|recovery (?:e-?mail|phone)(?: number)? (?:was |has been )?(?:changed|added|updated)|(?:passwort|kennwort) wurde (?:geändert|zurückgesetzt)|mot de passe a été (?:modifié|changé|réinitialisé)|password (?:è stata )?(?:modificata|cambiata)`)},
		{"a new sign-in", regexp.MustCompile(`(?i)\b(?:new|unusual|suspicious|unrecogni[sz]ed|unknown|blocked) (?:sign|log)[- ]?(?:in|on)s?(?: (?:to|from|on|at|for|with|via|detected|alert|notification|activity|attempt)\b|\s*(?:$|[:,.!(-]))` +
			`|\b(?:signed|logged) in (?:to .{1,40} )?(?:from|on|with) (?:a |an )?(?:new|unknown|unrecogni[sz]ed)\b|\b(?:sign|log)[- ]?in (?:attempt|from (?:a )?(?:new|unknown))\b|\bnew device (?:signed|logged|sign-?in|log-?in|added)\b` +
			`|\bneue[rs]? (?:anmeldung|login)\b|ungewöhnliche\p{L}* (?:anmeld|login)|anmeldeversuch|nouvelle connexion|connexion inhabituelle|tentative de connexion|nuovo accesso|accesso (?:sospetto|insolito)|tentativo di accesso|nuevo inicio de sesión|inicio de sesión (?:sospechoso|inusual)`)},
		{"a security alert", regexp.MustCompile(`(?i)^(?:critical )?security alert(?: for (?:\S+@\S+|your (?:linked )?(?:\S+ )?account))?$|^sicherheitswarnung(?: für .+)?$|^alerte de sécurité(?: .+)?$`)},
	}
)

// signInAlert recognizes a provider's own notice in the sender and subject.
// The wording only decides whether to ask. It never proves the mail is genuine.
func signInAlert(text string) (sender, what string) {
	from, subject, ok := strings.Cut(text, " · ")
	if !ok || !signInSender.MatchString(from) || mailReply.MatchString(subject) {
		return "", ""
	}
	for _, kind := range signInKinds {
		if kind.pattern.MatchString(strings.TrimSpace(subject)) {
			return from, kind.what
		}
	}
	return "", ""
}

type signInMail struct{ id, sender, what string }

// askSignIn replaces the model review of a sign-in notice. Anyone can send
// such a mail, so repeat neither its subject nor its links. Ask about each
// one: a second sign-in is not covered by the answer to the first.
func (s *Store) askSignIn(ctx context.Context, tx pgx.Tx, v signInMail, now time.Time) error {
	var main, label, source, resource, address, stored string
	if err := tx.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),coalesce((SELECT display_label FROM connector_accounts x WHERE x.id=e.connector AND x.account=e.account),''),`+eventAddress+`
 FROM connector_events e WHERE e.id=$1`, v.id).Scan(&main, &label, &source, &resource, &address, &stored); err != nil {
		return err
	}
	body := "A security email arrived in your "
	if label != "" {
		body += label + " "
	}
	body += "mailbox. Open it to check the details, but don’t use its links. The email could be fake."
	if link := eventLink(source, resource, address, stored); link != "" {
		body += "\n\n" + link
	}
	question := agenttools.Proposal{Tool: "ask_feedback", Source: signInSource, Detail: v.sender + " reported " + v.what + ". Was this you?", Choices: []string{signInMine, signInOthers}}
	mid := newID()
	if _, err := appendMessage(ctx, tx, main, mid, body, nil, nil); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev) VALUES($1,$2,$3,0)", main, mid, question); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE connector_events SET triage='local',state='delivered',reason=$2,body='',finished_at=now(),notice_at=$3,counted=false,topic_id=$4,message_id=$5,
 explanation='This email reports a sign-in or account change, so I asked you directly.' WHERE id=$1 AND state='queued'`, v.id, signInSource, now, main, mid); err != nil {
		return err
	}
	if err := recordNotice(ctx, tx, v.id, "event", "delivered", signInSource, &mid); err != nil {
		return err
	}
	// Work hours do not apply to account security. Quiet hours do.
	if s.schedule.quiet(now) {
		_, err := tx.Exec(ctx, "INSERT INTO attention_waiting(message_id,topic_id) VALUES($1,$2)", mid, main)
		return err
	}
	return queueAlert(ctx, tx, mid, "update")
}

// answerSignIn settles the two offered answers without a model turn. A typed
// answer returns false and continues the conversation as usual.
func answerSignIn(ctx context.Context, tx pgx.Tx, r Request, answer string) (bool, error) {
	if r.Proposal.Source != signInSource || answer != signInMine && answer != signInOthers {
		return false, nil
	}
	if answer == signInMine {
		return true, nil
	}
	// The answer keeps its own place in the conversation, ahead of the advice.
	if err := publishWork(ctx, tx); err != nil {
		return true, err
	}
	_, err := appendMessage(ctx, tx, r.Topic, newID(), `Secure that account now:

1. Open the service yourself, in its app or by typing its address. Don’t use links in the email.
2. Look for the sign-in under recent activity. If it isn’t there, the email was probably fake.
3. If it is there, change your password, sign out other devices and turn on two-step verification.
4. If you use the same password elsewhere, change it there too.`, nil, nil)
	return true, err
}
