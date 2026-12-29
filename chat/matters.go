package chat

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/turn"
)

// A cluster is a presentation key, never a connector route or write target.
type MatterNode struct {
	Linked      bool     `json:"linked,omitzero"`
	Priority    bool     `json:"priority,omitzero"`
	Promises    []string `json:"promises,omitempty"`
	Related     []string `json:"related,omitempty"`
	ID          string   `json:"id"`
	Topic       string   `json:"topicId"`
	Cluster     string   `json:"cluster"`
	Kind        string   `json:"kind"`
	Ref         string   `json:"ref"`
	Label       string   `json:"label"`
	Source      string   `json:"source"`
	Rev         int64    `json:"rev"`
	Independent bool     `json:"independent"`
}
type Report struct {
	ID        string    `json:"id"`
	Issue     string    `json:"issue,omitempty"`
	Person    string    `json:"person,omitempty"`
	Phase     string    `json:"phase"`
	Summary   string    `json:"summary"`
	At        time.Time `json:"at"`
	Duplicate bool      `json:"duplicate"`
}

const recentReports = `SELECT * FROM visible_reports ORDER BY observed DESC,event_id LIMIT 120`
const matterRows = `(WITH recent AS MATERIALIZED (` + recentReports + `), nodes AS (
 SELECT n.id,n.topic_id "topicId",n.cluster,n.kind,n.ref,n.label,n.rev,n.independent,n.linked,
 EXISTS(SELECT FROM adaptations d WHERE d.kind='priority' AND d.positive AND d.subject=lower(n.ref) AND (d.connector='' OR d.connector=n.connector AND d.principal=n.account)) AS priority,
 ARRAY(SELECT c.title FROM chat_commitments c WHERE c.topic_id=n.topic_id AND c.state IN ('waiting','due') AND n.kind='person'
 AND ((c.source=n.connector AND c.account=n.account AND lower(c.cue)=lower(n.ref)) OR EXISTS(SELECT FROM recent x WHERE x.person=n.id AND x.message_id=c.origin)) ORDER BY c.due_at LIMIT 6) AS promises,
 ARRAY(SELECT DISTINCT coalesce(nullif(peer.label,''),peer.ref) FROM recent x JOIN recent y ON y.issue=x.issue AND y.topic_id=x.topic_id
 JOIN known_nodes peer ON peer.id=y.person WHERE x.person=n.id AND peer.cluster<>n.cluster AND peer.label<>'' GROUP BY peer.id,peer.label,peer.ref HAVING count(DISTINCT x.event_id)>1 LIMIT 6) AS related,
 concat_ws(' · ',split_part(n.connector,'_',1),nullif(a.display_label,'')) AS source
 FROM known_nodes n JOIN connector_accounts a ON a.id=n.connector AND a.account=n.account
 WHERE n.id IN (SELECT issue FROM recent UNION SELECT person FROM recent)
) SELECT jsonb_agg(nodes ORDER BY kind,ref,id) FROM nodes)`

const reportRows = `(SELECT jsonb_agg(jsonb_build_object('id',event_id,'issue',issue,'person',person,'phase',phase,'summary',summary,
 'at',date_trunc('second',observed),'duplicate',duplicate) ORDER BY observed DESC,event_id)
 FROM (` + recentReports + `) recent)`

var repoRef = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)
var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var githubSubject = regexp.MustCompile(`^https://api\.github\.com/repos/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(?:(?:pulls|issues)/([1-9][0-9]*)$)?`)
var linearURL = regexp.MustCompile(`https://linear\.app/([a-zA-Z0-9_-]+)/issue/([A-Z][A-Z0-9]*-[1-9][0-9]*)\b`)
var slackThread = regexp.MustCompile(`^Slack ([A-Z0-9]+) · [^·\n]*?(?:reply to ([0-9.]+) )?from [UWB][A-Z0-9]+ at ([0-9.]+) · `)
var discordMessage = regexp.MustCompile(`^Discord (?:message|edit) · message ([0-9]+) · from `)
var slackAuthor = regexp.MustCompile(`^Slack [A-Z0-9]+ · [^·\n]+ from ([UWB][A-Z0-9]+) at [0-9.]+ · `)
var discordAuthor = regexp.MustCompile(`^Discord [^·\n]+ · message [0-9]+ · from ([0-9]+)(?:\n| · )`)

func issueRef(s string) string {
	key := referencedIssue(s)
	if key == "" || len(key) > 60 {
		return ""
	}
	ref := key
	for _, m := range linearURL.FindAllStringSubmatch(s, -1) {
		next := strings.ToLower(m[1]) + "/" + m[2]
		if ref != key && ref != next {
			return ""
		}
		ref = next
	}
	return ref
}

func authorRef(source, text, sender string) string {
	switch agenttools.Provider(source) {
	case "google":
		return sender
	case "slack":
		if m := slackAuthor.FindStringSubmatch(text); m != nil {
			return m[1]
		}
	case "discord":
		if m := discordAuthor.FindStringSubmatch(text); m != nil {
			return m[1]
		}
	}
	return ""
}

func (j *Job) matterNode(ctx context.Context, tx pgx.Tx, item wakeItem, topic, kind, ref string) (string, string, error) {
	if ref == "" {
		return "", "", nil
	}
	var id, cluster string
	// Only an exact tenant-qualified URL links across accounts automatically.
	err := tx.QueryRow(ctx, `INSERT INTO matter_nodes(topic_id,connector,account,kind,ref,cluster)
 VALUES($1,$2,$3,$4,$5,coalesce((SELECT min(cluster::text)::uuid FROM matter_nodes WHERE topic_id=$1 AND kind=$4 AND ref=$5 AND NOT independent AND $6
 HAVING count(DISTINCT cluster)=1),gen_random_uuid()))
 ON CONFLICT(topic_id,connector,account,kind,ref) DO UPDATE SET rev=matter_nodes.rev RETURNING id::text,cluster::text`, topic, item.connector, item.account, kind, ref, kind == "issue" && strings.Contains(ref, "/") && !strings.Contains(ref, "#")).Scan(&id, &cluster)
	return id, cluster, err
}

func (j *Job) recordReport(ctx context.Context, tx pgx.Tx, topic string, item wakeItem, d decision, canFold bool) (bool, error) {
	if item.Observed == nil || strings.TrimSpace(d.Summary) == "" {
		return false, nil
	}
	var withdrawn bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM matter_withdrawals w JOIN connector_events e ON e.connector=w.connector WHERE e.id=$1 AND e.received_at<=w.withdrawn_at)`, item.ID).Scan(&withdrawn); err != nil || withdrawn {
		return false, err
	}
	var sender string
	if strings.HasPrefix(item.Resource, "mail:") {
		if err := tx.QueryRow(ctx, "SELECT coalesce(mail_sender,'') FROM connector_events WHERE id=$1", item.ID).Scan(&sender); err != nil {
			return false, err
		}
	}
	actor := authorRef(item.connector, item.Text, sender)
	key := issueRef(item.Text)
	// Keep a standalone problem addressable even before it has a ticket.
	if key == "" && !issueKey.MatchString(item.Text) && actor != "" && d.Phase != "" {
		if m := slackThread.FindStringSubmatch(item.Text); m != nil {
			stamp := m[2]
			if stamp == "" {
				stamp = m[3]
			}
			key = m[1] + " · " + stamp
		} else if m := discordMessage.FindStringSubmatch(item.Text); m != nil {
			key = "Message " + m[1]
		}
	}
	if key == "" && agenttools.Provider(item.connector) == "github" && strings.HasPrefix(item.Resource, "notification:") && !issueKey.MatchString(item.Text) {
		if repo, _, ok := strings.Cut(item.Text, " · "); ok && repoRef.MatchString(repo) {
			key = repo
		}
	}
	if key == "" && actor == "" {
		return false, nil
	}
	issue, cluster, err := j.matterNode(ctx, tx, item, topic, "issue", key)
	if err != nil {
		return false, err
	}
	person, _, err := j.matterNode(ctx, tx, item, topic, "person", actor)
	if err != nil {
		return false, err
	}
	phase := d.Phase
	switch phase {
	case "blocked", "merged", "deployed", "verified", "reopened", "resolved":
	default:
		phase = "reported"
	}
	text := strings.Join(strings.Fields(d.Summary), " ")
	duplicate := false
	if canFold && issue != "" && (phase != "reported" || d.Phase == "reported") {
		// A reopening between two resolutions breaks the sequence.
		err = tx.QueryRow(ctx, `SELECT coalesce((SELECT r.phase=$2 AND r.summary=$3 AND r.observed BETWEEN $4::timestamptz-interval '24 hours' AND $4
 FROM visible_reports r JOIN matter_nodes n ON r.issue=n.id WHERE n.cluster=$1 AND NOT r.duplicate
 ORDER BY r.observed DESC,r.event_id LIMIT 1),false)`, cluster, phase, text, item.Observed).Scan(&duplicate)
		if err != nil {
			return false, err
		}
	}
	requestsReply := !d.Historical && d.Fulfilled == "" && person != "" && (strings.HasPrefix(item.Resource, "mail:") || strings.HasPrefix(item.Resource, "slack:")) && agenttools.Text(d.ReplyQuote, 240) && len(strings.Fields(d.ReplyQuote)) >= 3 && agenttools.Quotes(item.Text, d.ReplyQuote)
	_, err = tx.Exec(ctx, `INSERT INTO matter_reports(event_id,issue,person,phase,summary,observed,duplicate,requests_reply)
 VALUES($1,nullif($2,'')::uuid,nullif($3,'')::uuid,$4,left($5,1024),$6,$7,$8)`, item.ID, issue, person, phase, text, item.Observed, duplicate, requestsReply)
	return duplicate, err
}

const presentNode = `EXISTS(SELECT FROM visible_reports v WHERE v.issue=n.id OR v.person=n.id)`

func (c WorkChange) changeNode(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Rev < 1 || c.Cooldown != "" || c.At != "" || c.Restore != 0 || c.Booking != nil {
		return ErrWorkInvalid
	}
	var topic, kind, cluster string
	err := tx.QueryRow(ctx, `SELECT topic_id::text,kind,cluster::text FROM matter_nodes n WHERE n.id=$1 AND rev=$2 AND `+presentNode, c.Target, c.Rev).Scan(&topic, &kind, &cluster)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	switch c.Status {
	case "label":
		if c.Answer != "" || len([]rune(c.Title)) > 100 || strings.ContainsAny(c.Title, "\x00\n\r") {
			return ErrWorkInvalid
		}
		_, err = tx.Exec(ctx, "UPDATE matter_nodes SET label=$2,rev=rev+1 WHERE id=$1", c.Target, strings.TrimSpace(c.Title))
	case "separate":
		if c.Title != "" || c.Answer != "" {
			return ErrWorkInvalid
		}
		_, err = tx.Exec(ctx, "UPDATE matter_nodes SET cluster=gen_random_uuid(), independent=true,rev=rev+1 WHERE id=$1", c.Target)
	case "link":
		if c.Title != "" || !ValidID(c.Answer) || c.Answer == c.Target {
			return ErrWorkInvalid
		}
		var dest string
		err = tx.QueryRow(ctx, `SELECT cluster::text FROM matter_nodes n WHERE n.id=$1 AND topic_id=$2 AND kind=$3 AND cluster<>$4 AND `+presentNode, c.Answer, topic, kind, cluster).Scan(&dest)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE matter_nodes SET cluster=$2,independent=false,rev=rev+1 WHERE id=$1", c.Target, dest)
	default:
		return ErrWorkInvalid
	}
	return err
}

// Historical reports alone cannot close commitments or authorize another read.
func matterContext(ctx context.Context, tx pgx.Tx, topic string) ([]string, error) {
	var out []string
	err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT concat_ws(' · ',i.ref,nullif(i.label,''),p.ref,nullif(p.label,''),
 (SELECT left(string_agg(DISTINCT coalesce(nullif(a.label,''),a.ref),', ' ORDER BY coalesce(nullif(a.label,''),a.ref)),180) FROM known_nodes a
 WHERE a.cluster IN (p.cluster,i.cluster) AND a.id IS DISTINCT FROM p.id AND a.id IS DISTINCT FROM i.id AND EXISTS(SELECT FROM visible_reports v WHERE v.person=a.id OR v.issue=a.id)),
 split_part(r.connector,'_',1),to_char(r.observed AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI UTC'),r.phase,left(r.summary,240))
 FROM visible_reports r LEFT JOIN known_nodes i ON i.id=r.issue LEFT JOIN known_nodes p ON p.id=r.person
 WHERE r.topic_id=$1 AND NOT r.duplicate ORDER BY r.observed DESC,r.event_id LIMIT 8)`, topic).Scan(&out)
	return out, err
}

// narrowHome waits for the next session after the owner shared fewer devices.
// Only that session knows which ones are hidden now, and it withdraws their
// updates before anything else. Until then nothing from home is checked. A
// check that already runs starts over, because it can name a hidden device.
func (s *Store) narrowHome(ctx context.Context) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, "UPDATE connector_accounts SET resources='[]',read_at=NULL WHERE id='homeassistant'"); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, "UPDATE connector_events SET state='queued',started_at=NULL,busy_delay=0,retry_at=NULL,held_at=now() WHERE connector='homeassistant' AND state IN ('queued','running')")
		return true, err
	})
}

// Exclude earlier reports immediately, including delayed classifier results.
// A subsequent grant starts a new history, even if it reuses the same slot.
func (s *Store) WithdrawReports(ctx context.Context, route string) error {
	id, product, _ := strings.Cut(route, ".")
	if id == "" {
		return nil
	}
	if provider, _, _ := strings.Cut(id, "_"); provider == "homeassistant" && product == turn.HomeShared {
		return s.narrowHome(ctx)
	}
	records := map[string]string{"gmail": "mail:", "calendar": "calendar:", "tasks": "task:", "drive": "drive:"}[product]
	if product != "" && product != "gmail" {
		if records == "" {
			return nil
		}
		return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			return true, withdrawEvents(ctx, tx, id, records, "")
		})
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		// Revoke the lease in the same transaction so an in-flight snapshot
		// cannot repopulate the brief or wake a disconnected account.
		if provider, _, ok := strings.Cut(id, "_"); ok && daily.Known(provider) {
			if _, err := tx.Exec(ctx, "DELETE FROM mcp_polls WHERE route=$1", route); err != nil {
				return false, err
			}
			if _, err := tx.Exec(ctx, "UPDATE connector_accounts SET resources='[]' WHERE id=$1", id); err != nil {
				return false, err
			}
		}
		if provider, _, _ := strings.Cut(id, "_"); provider == "homeassistant" {
			// The live snapshot and waiting changes can name a device the owner
			// no longer shares. The next session sends what is still allowed.
			id = provider
			if _, err := tx.Exec(ctx, "UPDATE connector_accounts SET resources='[]' WHERE id=$1", id); err != nil {
				return false, err
			}
		}
		if agenttools.CodingAccount(id) {
			if err := withdrawCoding(ctx, tx, id); err != nil {
				return false, err
			}
		}
		if err := withdrawEvents(ctx, tx, id, records, ""); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, `INSERT INTO matter_withdrawals VALUES($1,clock_timestamp())
 ON CONFLICT(connector) DO UPDATE SET withdrawn_at=excluded.withdrawn_at`, id)
		if err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `DELETE FROM matter_nodes WHERE connector=$1`, id)
		return true, err
	})
}

// withdrawEvents forgets every update of an account that the owner has not seen
// yet, also one that is being checked or waits for a brief. records limits it to
// one kind, such as "mail:". keep names a principal whose updates stay. devices
// limits it to single records.
func withdrawEvents(ctx context.Context, tx pgx.Tx, id, records, keep string, devices ...string) error {
	_, err := tx.Exec(ctx, `WITH gone AS (
 UPDATE connector_events e SET state='silent',reason='withdrawn',body='',finished_at=now()
 WHERE connector=$1 AND starts_with(resource_id,$2) AND account<>$3 AND ($4::text[] IS NULL OR resource_id=ANY($4)) AND (state IN ('queued','running') OR EXISTS(SELECT FROM brief_items b WHERE b.source_id=e.id AND b.kind='event')) RETURNING id
 ), briefs AS (DELETE FROM brief_items WHERE kind='event' AND source_id IN(SELECT id FROM gone))
 UPDATE notice_decisions SET outcome='withdrawn',reason='withdrawn' WHERE released_at IS NULL AND source_id IN(SELECT id FROM gone)`, id, records, keep, devices)
	return err
}

// Only the owner's labels may influence future routing. Look up a sender
// from the trusted envelope, never from a name mentioned in message text.
func (j *Job) matterHints(ctx context.Context, tx pgx.Tx, item *wakeItem, topics map[string]int64) error {
	// Preview-only observations have no persisted sender to bind.
	if !ValidID(item.ID) {
		return nil
	}
	actor := authorRef(item.connector, item.Text, "")
	issue := issueRef(item.Text)
	if actor == "" && issue == "" && !strings.HasPrefix(item.Resource, "mail:") {
		return nil
	}
	var hints []linkHint
	err := tx.QueryRow(ctx, `SELECT jsonb_agg(h) FROM (
 SELECT DISTINCT CASE n.kind WHEN 'issue' THEN 'project' ELSE 'person' END kind, a.label name,
 CASE WHEN n.topic_id<>$1 THEN n.topic_id END "topicId"
 FROM known_nodes n JOIN known_nodes a USING(cluster)
 WHERE n.connector=$2 AND n.account=$3 AND a.label<>''
 AND ((n.kind='person' AND n.ref=coalesce(nullif($4,''),(SELECT mail_sender FROM connector_events WHERE id=$5)))
 OR (n.kind='issue' AND n.ref=$6))
 AND EXISTS(SELECT FROM visible_reports v WHERE v.issue=n.id OR v.person=n.id)
 AND EXISTS(SELECT FROM visible_reports v WHERE v.issue=a.id OR v.person=a.id)
 ORDER BY 1,2,3 LIMIT 2) h`, j.topic, item.connector, item.account, actor, item.ID, issue).Scan(&hints)
	if err != nil {
		return err
	}
	for _, h := range hints {
		if h.Topic == "" || topics[h.Topic] != 0 {
			item.Links = append(item.Links, h)
		}
	}
	return nil
}
