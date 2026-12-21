package chat

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

// Lists carry metadata only. A document remains readable through its
// original chat message even after it falls out of the recent list.
type Document struct {
	PinnedApp    bool         `json:"pinnedApp,omitzero"`
	AppAlerts    bool         `json:"appAlerts,omitzero"`
	Interactive  bool         `json:"interactive,omitzero"`
	Program      *ProgramView `json:"program,omitempty"`
	Tables       []Sheet      `json:"tables,omitempty"`
	EditableBody string       `json:"editableBody,omitempty"`
	Added        []string     `json:"addedLinks,omitempty"`
	Removed      []string     `json:"removedLinks,omitempty"`
	Updating     bool         `json:"updating,omitzero"`
	Research     bool         `json:"research,omitzero"`
	Following    bool         `json:"following"`
	Checked      *time.Time   `json:"checked,omitempty"`
	Source       string       `json:"source,omitempty"`
	Evidence     string       `json:"sourceId,omitempty"`
	Links        []string     `json:"links,omitempty"`
	Outdated     bool         `json:"outdated,omitzero"`
	Rev          int64        `json:"rev"`
	Current      int64        `json:"current,omitempty"`
	Saved        *time.Time   `json:"saved,omitempty"`
	ID           string       `json:"id"`
	Topic        string       `json:"topicId"`
	Title        string       `json:"title"`
	Body         string       `json:"body,omitempty"`
}

const pendingEdit = `EXISTS(SELECT FROM document_updates q LEFT JOIN chat_schedules s ON s.id=q.schedule_id
 WHERE q.document_id=d.id AND (q.schedule_id IS NULL OR s.due_at IS NOT NULL
 OR EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.outcome='running')))`
const researchDocument = "EXISTS(SELECT FROM research_editions ed WHERE ed.document_id=d.id)"
const documentInfo = "jsonb_build_object('pinnedApp',d.pinned_app,'appAlerts',d.app_alerts,'interactive',d.is_program,'id',d.id,'topicId',d.topic_id,'title',d.title,'rev',d.rev,'outdated',d.outdated,'updating'," + pendingEdit + ",'research'," + researchDocument + ",'following',d.following,'source',d.source_kind,'saved',date_trunc('second',coalesce(d.updated_at,d.created_at)),'checked',date_trunc('second',d.checked_at))"

func (s *Store) DocumentAt(ctx context.Context, id string, rev int64) (Page, error) {
	if !ValidID(id) || rev < 0 {
		return Page{}, ErrWorkInvalid
	}
	var doc Document
	var previous, previousTitle *string
	var decision string
	p := Page{Messages: []Message{}, Mode: ProtocolMode, Document: &doc}
	err := s.db.QueryRow(ctx, `SELECT t.id::text,d.id::text,d.topic_id::text,coalesce(h.title,d.title),
 coalesce(h.content_key,d.content_key),
 coalesce(h.rev,d.rev),d.rev,coalesce(h.outdated,d.outdated),d.following,`+pendingEdit+`,`+researchDocument+`,
 CASE WHEN h.rev IS NULL THEN date_trunc('second',d.checked_at) END,coalesce(h.source_kind,d.source_kind),
 coalesce(CASE WHEN h.rev IS NULL THEN d.source_id ELSE h.source_id END::text,''),date_trunc('second',coalesce(h.saved_at,d.updated_at,d.created_at))
 ,coalesce(h.decision,d.decision),d.pinned_app,d.app_alerts
 ,(SELECT prior.title FROM document_history prior WHERE prior.document_id=d.id AND prior.rev=coalesce(h.rev,d.rev)-1)
 ,(SELECT prior.content_key FROM document_history prior WHERE prior.document_id=d.id AND prior.rev=coalesce(h.rev,d.rev)-1)
 FROM chat_documents d LEFT JOIN document_history h ON h.document_id=d.id AND h.rev=$2
 CROSS JOIN topics t WHERE t.is_chat AND d.id=$1 AND ($2=0 OR $2=d.rev OR h.rev IS NOT NULL)`, id, rev).Scan(&p.ChatID, &doc.ID, &doc.Topic, &doc.Title, &doc.Body, &doc.Rev, &doc.Current, &doc.Outdated, &doc.Following, &doc.Updating, &doc.Research, &doc.Checked, &doc.Source, &doc.Evidence, &doc.Saved, &decision, &doc.PinnedApp, &doc.AppAlerts, &previousTitle, &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return Page{}, ErrWorkChanged
	}
	if err != nil {
		return Page{}, err
	}
	if err = loadMarkdown(content.Document, doc.Title, &doc.Body); err != nil {
		return Page{}, err
	}
	if err = s.programView(ctx, &doc); err != nil {
		return Page{}, err
	}
	doc.Tables = documentTables(doc.Body)
	if decision != "" {
		doc.EditableBody = doc.Body
		doc.Body = "## Latest project decision\n\n" + decision + "\n\n" + doc.Body
	}
	doc.Links = documentLinks(doc.Body)
	if previous != nil {
		if err := loadMarkdown(content.Document, *previousTitle, previous); err != nil {
			return Page{}, err
		}
		before := documentLinks(*previous)
		for _, link := range doc.Links {
			if !slices.Contains(before, link) {
				doc.Added = append(doc.Added, link)
			}
		}
		for _, link := range before {
			if !slices.Contains(doc.Links, link) {
				doc.Removed = append(doc.Removed, link)
			}
		}
	}
	return p, err
}

// These are references present in this version, never a claim of verification.
// Opening a document never fetches a URL.
var httpsLink = regexp.MustCompile(`https://[^[:space:]<>"\x60\[\]]+`)

func documentLinks(body string) []string {
	seen := map[string]bool{}
	var links []string
	for _, value := range httpsLink.FindAllString(body, -1) {
		value = strings.TrimRight(value, ",.;!?")
		for strings.HasSuffix(value, ")") && strings.Count(value, ")") > strings.Count(value, "(") {
			value = strings.TrimSuffix(value, ")")
		}
		u, err := url.Parse(value)
		if err != nil || len(value) > 2048 || u.Hostname() == "" || u.User != nil || seen[value] {
			continue
		}
		links = append(links, value)
		seen[value] = true
		if len(links) == 20 {
			break
		}
	}
	return links
}

// Caller owns the sync clock. Save exactly the version the editor saw and
// append on restore as well. Old links continue to open the current edition.
func reviseDocument(ctx context.Context, tx pgx.Tx, id, topic, message string, rev int64, title, body string) error {
	return saveEdition(ctx, tx, id, topic, message, rev, title, body, "topic", message)
}
func saveEdition(ctx context.Context, tx pgx.Tx, id, topic, message string, rev int64, title, body, kind, source string) error {
	key, err := putDocument(ctx, tx, title, body)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `WITH previous AS (
 INSERT INTO document_history(document_id,rev,title,content_key,message_id,saved_at,source_kind,source_id,outdated,decision)
 SELECT id,rev,title,content_key,message_id,coalesce(updated_at,created_at),source_kind,source_id,outdated,decision FROM chat_documents
 WHERE id=$1 AND topic_id=$2 AND rev=$3 RETURNING document_id)
 UPDATE chat_documents d SET pinned_app=d.pinned_app AND $10, app_alerts=false,is_program=$10,message_id=$4,title=$5,content_key=$9,body_bytes=octet_length($6::text),json_bytes=octet_length(to_jsonb($6::text)::text),rev=rev+1,updated_at=now(),source_kind=$7,source_id=$8,
 checked_at=CASE WHEN $7<>'restore' THEN now() END,outdated=($7='restore')
 FROM previous WHERE d.id=previous.document_id`, id, topic, rev, message, title, body, kind, source, key, isProgram(body))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if _, err = tx.Exec(ctx, "DELETE FROM program_runs WHERE document_id=$1", id); err != nil {
		return err
	}
	return detachDocument(ctx, tx, id)
}

func (c WorkChange) restoreDocument(ctx context.Context, tx pgx.Tx) error {
	if c.Cooldown != "" || c.Title != "" || c.At != "" || c.Status != "" || c.Answer != "" || c.fromProposal || c.Target == "" || c.Restore <= 0 || c.Restore >= c.Rev {
		return ErrWorkInvalid
	}
	var topic, title, body, message string
	err := tx.QueryRow(ctx, `SELECT d.topic_id::text,h.title,h.content_key,d.message_id::text FROM document_history h
 JOIN chat_documents d ON d.id=h.document_id WHERE d.id=$1 AND h.rev=$2 AND d.rev=$3`, c.Target, c.Restore, c.Rev).Scan(&topic, &title, &body, &message)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if err = activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	if err = loadMarkdown(content.Document, title, &body); err != nil {
		return err
	}
	return saveEdition(ctx, tx, c.Target, topic, message, c.Rev, title, body, "restore", message)
}

func (c WorkChange) editDocument(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Rev < 1 || c.At != "" || c.Cooldown != "" || c.Status != "" || !ValidID(c.Target) ||
		!(agenttools.Proposal{Tool: "save_document", Title: c.Title, Detail: c.Answer}).Valid() {
		return ErrWorkInvalid
	}
	var topic, message string
	err := tx.QueryRow(ctx, `SELECT topic_id::text,message_id::text FROM chat_documents
 WHERE id=$1 AND rev=$2 AND (title<>$3 OR content_key<>$4)`, c.Target, c.Rev, c.Title, content.Document.Key(markdown(c.Title, c.Answer))).Scan(&topic, &message)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if err = activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	return saveEdition(ctx, tx, c.Target, topic, message, c.Rev, c.Title, c.Answer, "owner", message)
}
