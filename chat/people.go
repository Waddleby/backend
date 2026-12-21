package chat

import (
	"context"
	"encoding/json/v2"
	"strings"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

type PersonProfile struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Organization string       `json:"organization,omitempty"`
	Identities   []string     `json:"identities"`
	Note         string       `json:"note,omitempty"`
	Rev          int64        `json:"rev"`
	Activity     []PersonFact `json:"activity"`
}
type PersonFact struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// Resolve every observation through today's confirmed account bindings.
// A topic-local manual separation wins over a directory link. Invitations
// establish neither attendance nor authorship of a promise.
const peopleStart = `(WITH aliases AS MATERIALIZED (
 SELECT p.*,md5('contact/'||person)::uuid AS id FROM people_projection p
), persons AS (
 SELECT id,min(label) AS name,max(organization) AS organization,
 array_agg(DISTINCT concat_ws(' · ',CASE WHEN guest<>'' THEN 'Calendar' WHEN connector LIKE 'google_%' THEN 'Gmail' ELSE split_part(connector,'_',1) END,reference)) AS identities
 FROM aliases GROUP BY id `
const peopleRows = peopleStart + `ORDER BY min(label),id LIMIT 80` + peopleEnd
const peopleEnd = `
), visible_topics AS (
 SELECT t.id,t.name,t.is_chat,greatest(coalesce(cm.context_floor,0),coalesce(
   (SELECT b.context_floor FROM chat_memory b JOIN topics main ON main.id=b.chat_id WHERE main.is_chat),0)) AS floor
 FROM topics t LEFT JOIN chat_memory cm ON cm.chat_id=t.id
 WHERE t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
), activity AS MATERIALIZED (
 SELECT p.id,r.observed AS stamp,'Conversation' AS kind,concat_ws(' · ',to_char(r.observed AT TIME ZONE 'UTC','YYYY-MM-DD'),CASE WHEN t.is_chat THEN 'Main Chat' ELSE t.name END,r.display_label,coalesce(nullif(issue.label,''),issue.ref),left(r.summary,240)) AS detail
 FROM visible_reports r LEFT JOIN known_nodes issue ON issue.id=r.issue JOIN known_nodes n ON n.id=r.person AND n.linked
 JOIN aliases p ON p.connector=n.connector AND p.principal=n.account AND p.reference=lower(n.ref) AND p.guest=''
 JOIN visible_topics t ON t.id=r.topic_id LEFT JOIN messages m ON m.id=r.message_id AND m.topic_id=t.id
 LEFT JOIN chat_entries e ON e.message_id=m.id
 WHERE NOT r.duplicate AND m.erased_at IS NULL AND
 (e.seq>t.floor OR r.message_id IS NULL AND t.floor=0)
 UNION ALL
 SELECT p.id,c.updated_at,CASE c.waiting_on WHEN 'owner' THEN 'You owe' WHEN 'other' THEN 'Waiting for' ELSE 'Follow-up' END,
 concat_ws(' · ',CASE WHEN t.is_chat THEN 'Main Chat' ELSE t.name END,c.title,nullif(c.next_step,''))
 FROM chat_commitments c JOIN visible_topics t ON t.id=c.topic_id
 JOIN messages m ON m.id=c.origin AND m.topic_id=t.id AND m.erased_at IS NULL
 JOIN chat_entries e ON e.message_id=m.id AND e.seq>t.floor
 JOIN aliases p ON p.connector=c.source AND p.principal=c.account AND p.reference=lower(c.cue) AND p.guest=''
 WHERE c.state IN ('waiting','due') AND NOT EXISTS(SELECT FROM matter_nodes n WHERE n.topic_id=t.id AND n.connector=p.connector AND n.account=p.principal AND n.ref=p.reference AND n.independent)
 UNION ALL
 SELECT p.id,now(),'Invitation',left(entries.observation->>'state',300)
 FROM ` + calendarResources + ` JOIN aliases p ON p.connector=entries.source AND p.principal=entries.account AND p.guest<>'' AND (entries.observation->'meeting'->'contacts') ? p.guest
 UNION ALL
 SELECT p.id,h.occurred,'Invited · recap',to_char(h.occurred AT TIME ZONE 'UTC','YYYY-MM-DD')||' · '||left(h.notes->>'summary',200)
 FROM meeting_history h JOIN chat_schedule_runs sr ON sr.id=h.run_id AND sr.outcome='delivered'
 JOIN chat_schedules s ON s.id=sr.schedule_id JOIN aliases p ON p.guest<>'' AND (s.assistant_check->'contacts') ? p.guest
 JOIN messages m ON m.id=sr.message_id AND m.erased_at IS NULL
 JOIN visible_topics t ON t.id=m.topic_id AND s.topic_id=t.id
 JOIN chat_entries e ON e.message_id=m.id AND e.seq>t.floor
 WHERE h.occurred>now()-interval '90 days'
)
SELECT jsonb_agg(jsonb_build_object('id',p.id,'name',p.name,'organization',p.organization,'identities',p.identities,'rev',coalesce(n.rev,1),'note',coalesce(n.note,''),
 'activity',coalesce((SELECT jsonb_agg(jsonb_build_object('kind',x.kind,'detail',x.detail) ORDER BY x.rank,x.stamp DESC,x.detail) FROM
 (SELECT a.*,CASE WHEN kind IN ('Waiting for','You owe','Follow-up') THEN 0 ELSE 1 END rank FROM activity a WHERE a.id=p.id ORDER BY rank,stamp DESC,detail LIMIT 12) x),'[]'))
 ORDER BY p.name,p.id)
 FROM persons p LEFT JOIN contact_notes n ON n.id=p.id)`

func (c WorkChange) contactNote(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || !ValidID(c.Target) || c.Rev < 1 || c.Title != "" || c.Status != "" || c.At != "" || c.Restore != 0 || c.Cooldown != "" || c.Booking != nil || c.Answer != "" && !agenttools.Text(c.Answer, 320) {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO contact_notes(id,note,rev) SELECT $1,$2,$3::bigint+1 WHERE EXISTS(SELECT FROM people_projection WHERE md5('contact/'||person)::uuid=$1)
 AND coalesce((SELECT rev FROM contact_notes WHERE id=$1),1)=$3
 ON CONFLICT(id) DO UPDATE SET note=excluded.note,rev=excluded.rev WHERE contact_notes.rev=$3`, c.Target, c.Answer, c.Rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// Resolve the name against every confirmed identity, not just the first
// page of the directory. Never disclose aliases, notes or activity when
// the supplied name could refer to several people.
const personLookup = "SELECT " + peopleStart + `HAVING lower(CASE WHEN $2 THEN split_part(min(label),' ',1) ELSE min(label) END)=lower($1) LIMIT 2` + peopleEnd

func readContact(ctx context.Context, tx pgx.Tx, attempt, name string) (turn.SnapshotPage, error) {
	var page turn.SnapshotPage
	given := !strings.Contains(name, " ")
	var matches []PersonProfile
	if err := tx.QueryRow(ctx, personLookup, name, given).Scan(&matches); err != nil {
		return page, err
	}
	if len(matches) != 1 {
		return page, nil
	}
	p := matches[0]
	payload, err := contactExcerpt(p)
	if err != nil {
		return page, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO contact_reads(attempt,person,signature,given_name) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, attempt, p.ID, signature(p.Name, payload), given); err != nil {
		return page, err
	}
	page.Total = 1
	page.Hits = []turn.ContextHit{{Kind: "people", Title: p.Name, Status: "linked", Excerpt: payload}}
	return page, nil
}

func contactExcerpt(p PersonProfile) (string, error) {
	b, err := json.Marshal(struct {
		Organization string       `json:"organization,omitempty"`
		Note         string       `json:"note,omitempty"`
		Activity     []PersonFact `json:"recent,omitempty"`
	}{p.Organization, p.Note, p.Activity[:min(len(p.Activity), 6)]})
	return string(b), err
}

// Pin only the disclosed fields. Recheck both identity and ambiguity
// under the commit lock, including after a worker restart.
func (j *Job) checkContacts(ctx context.Context, tx pgx.Tx) error {
	if !j.main || !j.interactive || j.attempt == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT r.person::text,r.signature,r.given_name,coalesce(min(p.label),'') FROM contact_reads r LEFT JOIN people_projection p ON md5('contact/'||p.person)::uuid=r.person WHERE r.attempt=$1 GROUP BY r.person,r.signature,r.given_name`, j.attempt)
	if err != nil {
		return err
	}
	type receipt struct {
		ID, Hash string
		Given    bool
		Name     string
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[receipt])
	if err != nil {
		return err
	}
	for _, r := range receipts {
		if r.Given {
			r.Name, _, _ = strings.Cut(r.Name, " ")
		}
		if r.Name == "" {
			return errNewInput
		}
		var matches []PersonProfile
		if err := tx.QueryRow(ctx, personLookup, r.Name, r.Given).Scan(&matches); err != nil {
			return err
		}
		if len(matches) != 1 || matches[0].ID != r.ID {
			return errNewInput
		}
		payload, err := contactExcerpt(matches[0])
		if err != nil {
			return err
		}
		if signature(matches[0].Name, payload) != r.Hash {
			return errNewInput
		}
	}
	return nil
}
