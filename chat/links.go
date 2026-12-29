package chat

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

type Link struct {
	ID        string `json:"id"`
	Topic     string `json:"topicId"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Reference string `json:"reference"`
	Source    string `json:"source,omitempty"`
	Rev       int64  `json:"rev"`
	Inactive  bool   `json:"inactive,omitempty"`
}

type LinkEdit struct {
	Topic     string `json:"topicId"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Reference string `json:"reference"`
	Source    string `json:"source,omitempty"`
}

const linkFields = `jsonb_build_object('id',l.id,'topicId',l.topic_id,'kind',l.kind,'title',l.title,'reference',l.reference,'source',l.connector,'rev',l.revision)`
const visibleLinks = `(SELECT jsonb_agg(` + linkFields + `||jsonb_build_object('inactive',NOT EXISTS(SELECT FROM active_context_links a WHERE a.id=l.id)) ORDER BY lower(l.title),l.id) FROM context_links l)`

// Protect possible matches before any optional scorer. Final topic hints
// still require an exact match and the same source principal.
const linkedEvent = `EXISTS(SELECT FROM active_context_links l WHERE l.connector=e.connector AND l.account=e.account AND
 ((l.connector='homeassistant' AND l.reference=e.resource_id) OR (l.connector<>'homeassistant'
 AND strpos(lower(e.body||' '||e.resource_id),lower(l.reference))>0)))`

func (l Link) matches(id, text string) bool {
	if agenttools.Provider(l.Source) == "github" && strings.Contains(l.Reference, "/") {
		item := repositoryItem(id, text)
		repo, _, _ := strings.Cut(item, "#")
		repo, _, _ = strings.Cut(repo, "~")
		return strings.EqualFold(item, l.Reference) || strings.EqualFold(repo, l.Reference)
	}
	if l.Source == "homeassistant" {
		return l.Reference == id
	}
	if l.Source == "google" && agenttools.Mailbox(l.Reference) {
		if !strings.HasPrefix(id, "mail:") {
			return false
		}
		text = strings.TrimPrefix(text, "google · "+id+" · ")
		sender, _, _ := strings.Cut(text, " · ")
		return strings.EqualFold(l.Reference, sender)
	}
	return agenttools.ContainsReference(text, l.Reference) || agenttools.ContainsReference(id, l.Reference)
}

func (j *Job) contextLinks(ctx context.Context, tx pgx.Tx) ([]Link, error) {
	if !j.interactive || j.task != "" || j.callback != "" || currentOnly(j.owner) {
		return nil, nil
	}
	if err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+linkFields+` ORDER BY l.changed_at DESC,l.id) FROM active_context_links l
 WHERE l.topic_id=$1 OR l.topic_id=(SELECT id FROM topics WHERE is_chat)`, j.topic).Scan(&j.links); err != nil {
		return nil, err
	}
	var out []Link
	for _, l := range j.links {
		if l.Topic == j.topic && !j.main || agenttools.ContainsReference(j.owner, l.Title) || agenttools.ContainsReference(j.owner, l.Reference) {
			out = append(out, l)
			if len(out) == 10 {
				break
			}
		}
	}
	return out, nil
}

// Resolve room and person names against the existing read-only snapshot.
// The same entity must still pass all normal approval and freshness checks.
func (j *Job) searchAccounts(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	var out turn.SnapshotPage
	if q.Offset < 0 {
		return out, ErrWorkInvalid
	}
	found := false
	for _, a := range j.connectors {
		if agenttools.Provider(a.ID) != q.Source {
			continue
		}
		found = true
		cursor := q
		cursor.Offset = max(0, q.Offset-out.Total)
		page, err := j.searchAccount(a, cursor)
		if err != nil {
			return out, err
		}
		if page.Overview != nil {
			if out.Overview == nil {
				out.Overview = map[string]map[string]int{}
			}
			for domain, counts := range page.Overview {
				if out.Overview[domain] == nil {
					out.Overview[domain] = map[string]int{}
				}
				for key, count := range counts {
					out.Overview[domain][key] += count
				}
			}
		}
		if page.Classes != nil {
			if out.Classes == nil {
				out.Classes = map[string]int{}
			}
			for key, n := range page.Classes {
				out.Classes[key] += n
			}
		}
		for _, item := range page.Entities {
			if len(out.Entities) == 20 {
				break
			}
			if a.ID != q.Source {
				item.Integration = a.ID
			}
			out.Entities = append(out.Entities, item)
		}
		out.Total += page.Total
		out.Technical += page.Technical
	}
	if !found {
		return out, ErrWorkInvalid
	}
	if next := q.Offset + len(out.Entities); next < out.Total {
		out.Next = next
	}
	return out, nil
}

func (j *Job) searchAccount(a connector.Account, q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	if len(j.links) == 0 {
		return a.Search(q)
	}
	names := map[string][]string{}
	for _, l := range j.links {
		if l.Source != a.ID {
			continue
		}
		if a.ID == "homeassistant" {
			names[l.Reference] = append(names[l.Reference], l.Title)
			continue
		}
		for _, r := range a.Resources {
			if l.matches(r.ID, r.State) {
				names[r.ID] = append(names[r.ID], l.Title)
			}
		}
	}
	return a.SearchNamed(q, names)
}

type linkHint struct {
	Area           string `json:"area,omitempty"`
	Responsibility string `json:"responsibility,omitempty"`
	Kind           string `json:"kind"`
	Title          string `json:"name"`
	Topic          string `json:"topicId,omitempty"`
}

// A source change can nominate a topic but cannot add or alter a link.
// Only matching labels leave the server. Never forward a contact address.
func (j *Job) eventLinks(ctx context.Context, tx pgx.Tx, topics map[string]int64) error {
	seen := map[[2]string]bool{}
	for _, item := range j.events {
		key := [2]string{item.connector, item.account}
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := j.accountLinks(ctx, tx, item.connector, item.account, topics); err != nil {
			return err
		}
	}
	return nil
}

func (j *Job) accountLinks(ctx context.Context, tx pgx.Tx, source, account string, topics map[string]int64) error {
	var context connector.AccountContext
	var label string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT owner_context FROM connector_accounts WHERE id=$1 AND account=$2),'{}'),coalesce((SELECT display_label FROM connector_accounts WHERE id=$1 AND account=$2),'')`, source, account).Scan(&context, &label); err != nil {
		return err
	}
	var learned []string
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT subject FROM adaptations WHERE kind='priority' AND positive AND (connector='' OR connector=$1 AND principal=$2) ORDER BY pinned DESC,changed_at DESC LIMIT 64)`, source, account).Scan(&learned); err != nil {
		return err
	}
	context.People = append(slices.Clone(context.People), learned...)
	var all []struct {
		Link
		Area string `json:"area"`
		Role string `json:"role"`
	}
	if err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+linkFields+`||jsonb_build_object('area',CASE WHEN t.context_state='confirmed' THEN t.context_area ELSE '' END,'role',CASE WHEN t.context_state='confirmed' THEN t.context_role ELSE '' END) ORDER BY l.changed_at DESC,l.id)
 FROM active_context_links l JOIN topics t ON t.id=l.topic_id WHERE l.connector=$1 AND l.account=$2`, source, account).Scan(&all); err != nil {
		return err
	}
	for i := range j.events {
		item := &j.events[i]
		if item.connector != source || item.account != account {
			continue
		}
		var err error
		item.AccountArea, item.noArea, err = sourceArea(ctx, tx, source, account, *item, context.Area)
		if err != nil {
			return err
		}
		item.AccountLabel = label
		for _, l := range all {
			if !l.matches(item.Resource, item.Text) {
				continue
			}
			hint := linkHint{Kind: l.Kind, Title: l.Title, Area: l.Area, Responsibility: l.Role}
			if l.Topic != j.topic && topics[l.Topic] != 0 {
				hint.Topic = l.Topic
			}
			item.Links = append(item.Links, hint)
			j.links = append(j.links, l.Link)
			if len(item.Links) >= 4 {
				break
			}
		}
		if err := j.matterHints(ctx, tx, item, topics); err != nil {
			return err
		}
		people, projects := context.Matches(item.Resource, item.Text)
		for _, person := range people {
			if len(item.Links) >= 6 {
				break
			}
			if strings.Contains(person, "@") {
				person = "Priority contact"
			}
			item.Links = append(item.Links, linkHint{Kind: "person", Title: person})
		}
		for _, project := range projects {
			if len(item.Links) >= 8 {
				break
			}
			item.Links = append(item.Links, linkHint{Kind: "project", Title: project})
		}

	}
	return nil
}

func (j *Job) currentLinks(ctx context.Context, tx pgx.Tx) error {
	if j.event {
		// Re-match even when this attempt had no links. A new link or a
		// correction in flight can change whether a notification is warranted.
		latest := Job{topic: j.topic, events: slices.Clone(j.events)}
		for i := range latest.events {
			latest.events[i].Links = nil
		}
		// Use the set of topics actually referenced in the hints, even
		// when the final prompt budget shortened the separate topic list.
		hinted := map[string]int64{}
		for _, item := range j.events {
			for _, h := range item.Links {
				if h.Topic != "" {
					hinted[h.Topic] = 1
				}
			}
		}
		if err := latest.eventLinks(ctx, tx, hinted); err != nil {
			return err
		}
		for i, item := range latest.events {
			if j.events[i].AccountArea != item.AccountArea || j.events[i].noArea != item.noArea || j.events[i].AccountLabel != item.AccountLabel || !slices.Equal(j.events[i].Links, item.Links) {
				return errNewInput
			}
		}
	}
	if len(j.links) == 0 {
		return nil
	}
	ids := make([]string, len(j.links))
	revs := make([]int64, len(j.links))
	for i, l := range j.links {
		ids[i], revs[i] = l.ID, l.Rev
	}
	var stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM unnest($1::uuid[],$2::bigint[]) AS seen(id,revision)
 LEFT JOIN active_context_links l USING(id,revision) WHERE l.id IS NULL)`, ids, revs).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return errNewInput
	}
	return nil
}

func (j *Job) saveLink(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, topic, origin string, revs map[string]int64) error {
	if !j.interactive || j.task != "" || j.event || j.callback != "" || currentOnly(j.owner) || !p.LinkEvidence(j.owner) {
		return ErrWorkInvalid
	}
	if p.Target != "" {
		if revs[p.Target] == 0 || !j.main && p.Target != j.topic {
			return ErrWorkInvalid
		}
		topic = p.Target
	}
	if err := activeRevision(ctx, tx, topic, revs[topic]); err != nil {
		return err
	}
	var principal string
	if p.Integration != "" {
		for _, a := range j.connectors {
			if a.ID != p.Integration {
				continue
			}
			if a.ID == "homeassistant" && !slices.ContainsFunc(a.Resources, func(r connector.Resource) bool { return r.ID == p.Reference }) {
				return ErrWorkInvalid
			}
			principal = a.User
		}
		if principal == "" {
			return ErrWorkInvalid
		}
	}
	return (LinkEdit{Topic: topic, Kind: p.Relation, Title: p.Title, Reference: p.Reference, Source: p.Integration}).write(ctx, tx, "", 0, origin, principal)
}

func (l LinkEdit) write(ctx context.Context, tx pgx.Tx, id string, rev int64, origin, principal string) error {
	if !ValidID(l.Topic) || !(agenttools.Proposal{Tool: "link_context", Title: l.Title, Reference: l.Reference, Relation: l.Kind, Integration: l.Source}).Valid() {
		return ErrWorkInvalid
	}
	if err := activeTopic(ctx, tx, l.Topic); err != nil {
		return err
	}
	var user string
	if l.Source != "" {
		err := tx.QueryRow(ctx, `SELECT account FROM connector_accounts WHERE id=$1 AND seen_at>now()-interval '90 seconds'
      AND ($1<>'homeassistant' OR resources @> jsonb_build_array(jsonb_build_object('id',$2::text)))`, l.Source, l.Reference).Scan(&user)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && principal != "" && user != principal {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
	}
	if id == "" {
		if rev != 0 {
			return ErrWorkInvalid
		}
		_, err := tx.Exec(ctx, `INSERT INTO context_links(topic_id,kind,title,reference,connector,account,origin)
     VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,'')::uuid) ON CONFLICT DO NOTHING`, l.Topic, l.Kind, l.Title, l.Reference, l.Source, user, origin)
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE context_links SET title=$1,reference=$2,revision=revision+1,changed_at=now()
   WHERE id=$3 AND revision=$4 AND topic_id=$5 AND kind=$6 AND connector=$7 AND account=$8`, l.Title, l.Reference, id, rev, l.Topic, l.Kind, l.Source, user)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	return err
}

func (c WorkChange) editLink(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.At != "" || c.Title != "" || c.Answer != "" || c.Status != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	if c.Action == "forget_link" && c.Link == nil && c.Target != "" && c.Rev > 0 {
		tag, err := tx.Exec(ctx, "DELETE FROM context_links WHERE id=$1 AND revision=$2", c.Target, c.Rev)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrWorkChanged
		}
		return err
	}
	if c.Action != "save_link" || c.Link == nil {
		return ErrWorkInvalid
	}
	return c.Link.write(ctx, tx, c.Target, c.Rev, "", "")
}
