// Package chat manages the single owner's permanent text conversation.
// Membership is explicit: demo records and voice transcripts never enter the feed.
package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"waddleby.local/waddleby/telemetry"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/migrations"
	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/widget"
)

type Store struct {
	Metrics       *telemetry.Metrics
	DiscardReview func(context.Context, string)
	// Approvals is missing on a server without linked accounts.
	Approvals      Approvals
	LinkedApps     func(context.Context) (*AppCatalog, error)
	Gateway        turn.Gateway
	nextCollection atomic.Int64
	pictureLimit   int64
	triage         TriageConfig
	pushEnabled    atomic.Bool
	db             *pgxpool.Pool
	schedule       SchedulePolicy
	changes        changes
	pollNow        chan struct{}
	lanes          chan struct{}
	lost           atomic.Int32 // Turns in a row whose outcome is unknown.
	restarted      sync.Map     // How often a browser job lost its agent.
}

// Tests raise this floor so a starved machine cannot end a healthy save.
var minSave time.Duration

// A finished result is saved even when its turn was cancelled meanwhile.
func saveContext(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), max(limit, minSave))
}

func NewStore(db *pgxpool.Pool, policy SchedulePolicy, notify func()) *Store {
	policy.saved = new(atomic.Pointer[quietHours])
	policy.options = new(atomic.Pointer[Options])
	return &Store{db: db, schedule: policy, changes: changes{signal: notify}, pollNow: make(chan struct{}, 1)}
}

// Watch must be called before the corresponding database read.
func (s *Store) Watch() <-chan struct{} { return s.changes.watch() }
func (s *Store) Invalidate()            { s.changes.local() }

type BriefLink struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}
type MessageAnchor struct {
	ID      string `json:"id"`
	Seq     int64  `json:"seq"`
	Request bool   `json:"request,omitzero"`
}

type Message struct {
	Call              *CallInfo      `json:"call,omitempty"`
	CallID            string         `json:"callId,omitempty"`
	MemoriesSaved     int            `json:"memoriesSaved,omitzero"`
	MemoriesSuggested int            `json:"memoriesSuggested,omitzero"`
	Brief             *MessageBrief  `json:"brief,omitempty"`
	Widget            *widget.Widget `json:"widget,omitempty"`
	// Jobs in the shared browser that stand under this message.
	Jobs []agenttools.BrowserWork `json:"jobs,omitempty"`
	// Browsed is the job in the shared browser that this message has the result of.
	// Its text is only a summary. Results since then use Session.
	Browsed *agenttools.BrowserWork `json:"browsed,omitempty"`
	// Session is the job in the shared browser that this message has the complete result of.
	Session       *agenttools.BrowserWork  `json:"session,omitempty"`
	LoginCode     *LoginCode               `json:"loginCode,omitempty"`
	Quote         *Quote                   `json:"quote,omitempty"`
	SteeredInto   string                   `json:"steeredInto,omitempty"`
	Destinations  map[string]MessageAnchor `json:"destinations,omitempty"`
	ForwardedFrom *MessageAnchor           `json:"forwardedFrom,omitempty"`
	Sources       bool                     `json:"hasSources,omitzero"`
	Rev           int64                    `json:"rev"`
	CanRetry      bool                     `json:"canRetry,omitzero"`
	Retrying      bool                     `json:"retrying,omitzero"`
	Records       []RecordLink             `json:"records,omitempty"`
	File          *ChatFile                `json:"file,omitempty"`
	MoreImages    []ChatFile               `json:"moreImages,omitempty"`
	Documents     []Document               `json:"documents,omitempty"`
	BriefLinks    []BriefLink              `json:"briefLinks,omitempty"`
	FromMainChat  bool                     `json:"fromMainChat,omitzero"`
	Prompts       []Prompt                 `json:"prompts,omitempty"`
	ScheduleLinks []ScheduleLink           `json:"scheduleLinks,omitempty"`
	TopicLinks    []string                 `json:"topicLinks,omitempty"`
	TopicID       string                   `json:"topicId,omitempty"`
	ID            string                   `json:"id"`
	Seq           int64                    `json:"seq"`
	Author        string                   `json:"author"`
	Body          string                   `json:"body"`
	CreatedAt     time.Time                `json:"createdAt"`
	// MovedAt is when the reply to this message left the conversation to go on beside it.
	MovedAt *time.Time `json:"movedAt,omitempty"`
	ReplyTo *string    `json:"replyTo,omitempty"`
	State   *string    `json:"state,omitempty"`
}

// LoginCode is gone after a few minutes. A client hides it then as well and
// keeps it out of anything it stores.
type LoginCode struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// ProtocolMode is the fixed v1 handshake value used by clients and
// optimistic concurrency tags.
const ProtocolMode = "codex"

// ReplyChange is a revision of a previously delivered owner message.
// The content and attachment never have to cross the wire a second time.
type ReplyChange struct {
	Call        *CallInfo `json:"call,omitempty"`
	SteeredInto string    `json:"steeredInto,omitempty"`
	ID          string    `json:"id"`
	Seq         int64     `json:"seq"`
	Rev         int64     `json:"rev"`
	State       string    `json:"state"`
	CanRetry    bool      `json:"canRetry,omitzero"`
	Retrying    bool      `json:"retrying,omitzero"`
	// The reply goes on beside the conversation, or did so until it ended.
	MovedAt *time.Time `json:"movedAt,omitempty"`
}

// Contract is the version of contracts/client/v1. Clients built for
// OldestClient or later work with this server. Raise it with every removal, and
// never above what the last two web releases were built for.
const (
	Contract     = "1.19.0"
	OldestClient = "1.11.0"
)

// ClientCapabilities describes wire support. It never grants permission or
// implies that a provider is connected. Each request still carries its kind.
type ClientCapabilities struct {
	Features []string `json:"features,omitempty"`
	Contract string   `json:"contract"`
	// Prompts are the kinds this server sends, each with its version.
	Prompts map[string]int `json:"prompts"`
}

type Page struct {
	Prompts      *Prompts            `json:"prompts,omitempty"`
	Prompt       *Prompt             `json:"prompt,omitempty"`
	Apps         *AppCatalog         `json:"apps,omitempty"`
	Linked       *Linked             `json:"linked,omitempty"`
	Trace        *MessageTrace       `json:"trace,omitempty"`
	Capabilities *ClientCapabilities `json:"capabilities,omitempty"`
	Today        *DayPlan            `json:"today,omitempty"`
	Work         *WorkDetail         `json:"work,omitempty"`
	ReplyChanges []ReplyChange       `json:"replyChanges,omitzero"`
	Evidence     *Evidence           `json:"evidence,omitempty"`
	Records      *RecordList         `json:"records,omitempty"`
	Lab          *Lab                `json:"lab,omitempty"`
	Usage        *Usage              `json:"usage,omitempty"`
	Part         *FilePart           `json:"part,omitempty"`
	Document     *Document           `json:"document,omitempty"`
	PushEnabled  bool                `json:"pushEnabled,omitempty"`
	Activity     *Activity           `json:"activity,omitempty"`
	Workspace    *Workspace          `json:"workspace,omitempty"`
	TopicMemory  *MemorySnapshot     `json:"topicMemory,omitempty"`
	Memory       *MemorySnapshot     `json:"memory,omitempty"`
	ChatID       string              `json:"chatId"`
	Messages     []Message           `json:"messages"`
	More         bool                `json:"more"`
	Mode         string              `json:"mode"`

	WorkspaceTag    string           `json:"workspaceTag,omitempty"`
	WorkspaceUpdate *WorkspaceUpdate `json:"workspaceUpdate,omitempty"`
}

type Command struct {
	VoiceRequest bool   `json:"voiceRequest,omitzero"`
	CallID       string `json:"callId,omitempty"`
	// Heard comes from the server's own connection to the call, never from a client.
	Heard         []CallLine  `json:"-"`
	QuoteID       string      `json:"quoteId,omitempty"`
	CorrectionFor string      `json:"correctionFor,omitempty"`
	File          *FileSpec   `json:"file,omitempty"`
	MoreImages    []ChatImage `json:"moreImages,omitempty"`
	TopicID       string      `json:"topicId,omitempty"`
	CommandID     string      `json:"commandId"`
	Body          string      `json:"body"`
}

func (p Page) Tag() string { return fmt.Sprintf(`"%s:%s"`, p.ChatID, p.Mode) }

var ErrChanged = errors.New("chat identity or mode changed")
var ErrConflict = errors.New("command ID already used")

func (s *Store) Ready(ctx context.Context) error {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT current_user IN ('chat_login','runtime_login')
        AND (SELECT count(*) FROM schema_versions WHERE version BETWEEN 1 AND $1 AND checksum IS NOT NULL)=$1
        AND (SELECT max(version) FROM schema_versions)=$1 AND $1>0
        AND EXISTS (SELECT FROM chat_memory m JOIN topics t ON t.id=m.chat_id WHERE t.is_chat)
        AND (SELECT count(*) FROM topics WHERE is_chat)=1
        AND EXISTS (SELECT FROM sync_clock)
        AND has_table_privilege('chat_entries','INSERT')`, migrations.Version).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("chat database not ready")
	}
	return nil
}

// Reuse the original owner input only while it is still the latest request.
// A later answer, task, or correction must never be overtaken by an old retry.
const retryableReply = `m.author='owner' AND e.state='failed' AND t.state='active'
    AND NOT e.memory_command AND e.steered_into IS NULL
    AND NOT EXISTS (SELECT FROM messages WHERE reply_to=m.id)
    AND (e.moved_at IS NOT NULL OR NOT EXISTS (SELECT FROM chat_entries n JOIN messages newer ON newer.id=n.message_id
        WHERE n.conversation=e.conversation AND n.seq>e.seq AND (newer.author='owner' OR n.state IS NOT NULL)))
    AND NOT EXISTS (SELECT FROM chat_requests WHERE topic_id=m.topic_id AND response_seq>e.seq)`

const messageBase = `SELECT date_trunc('second',e.moved_at),` + callProjection + `,coalesce(e.voice_call::text,''),e.memories_saved,e.memories_suggested,coalesce(e.steered_into::text,''),m.id::text, e.seq, m.author, m.body, m.rev,
       CASE WHEN e.state='failed' THEN ` + retryableReply + ` ELSE false END,
       e.retried AND coalesce(e.state IN ('queued','running'),false),
       date_trunc('second',m.created_at),m.reply_to::text,CASE WHEN m.author='owner' THEN e.state END,CASE WHEN t.is_chat THEN '' ELSE m.topic_id::text END,
       ARRAY(SELECT l.topic_id::text FROM chat_topic_links l JOIN topics dest ON dest.id=l.topic_id
             WHERE l.message_id=m.id AND dest.in_workspace ORDER BY l.topic_id),
       ` + recordLinks + `,
       ` + scheduleLinks + `,
       (SELECT jsonb_agg(` + documentInfo + ` ORDER BY d.id) FROM chat_documents d WHERE d.message_id=m.id OR d.id IN (SELECT document_id FROM document_history WHERE message_id=m.id)),
       (SELECT jsonb_agg(jsonb_build_object('id',source_id,'kind',kind) ORDER BY kind,source_id) FROM brief_sources WHERE message_id=m.id),
       (SELECT jsonb_agg(` + requestCard + ` ORDER BY r.created_at,r.id)
        FROM chat_requests r WHERE r.message_id=m.id),
       (SELECT ` + fileInfo + ` FROM chat_files f WHERE f.id=m.id),
       (SELECT jsonb_agg(` + fileInfo + ` ORDER BY f.position) FROM chat_files f WHERE f.message_id=m.id AND f.position>0),
       EXISTS(SELECT FROM steering_notes n WHERE n.note_id=m.id) AND NOT EXISTS(SELECT FROM connector_events x WHERE x.message_id=m.id AND x.reason='interrupted'),
       (SELECT jsonb_object_agg(l.topic_id,jsonb_build_object('id',d.id,'seq',de.seq,'request',d.author='owner'))
        FROM chat_topic_links l JOIN messages d ON d.id=l.destination_id AND d.topic_id=l.topic_id
        JOIN chat_entries de ON de.message_id=d.id JOIN topics dest ON dest.id=l.topic_id
        WHERE l.message_id=m.id AND dest.in_workspace AND d.erased_at IS NULL AND d.author IN ('owner','assistant')),
       (SELECT jsonb_build_object('id',src.id,'seq',se.seq)
        FROM chat_topic_links l JOIN messages src ON src.id=l.message_id JOIN topics orig ON orig.id=src.topic_id
        JOIN chat_entries se ON se.message_id=src.id
        WHERE l.destination_id=m.id AND l.topic_id=m.topic_id AND orig.is_chat AND src.erased_at IS NULL
        ORDER BY se.seq LIMIT 1),
       ` + hasSources + `,` + quoteInfo + `, ` + storedWidget + `, ` + jobCards + `, ` + browsedCard + `, ` + sessionCard + `, (SELECT content FROM chat_briefs WHERE message_id=m.id),
       (SELECT jsonb_build_object('code',code,'expiresAt',date_trunc('second',expires_at)) FROM login_codes WHERE message_id=m.id AND expires_at>now())
       FROM chat_entries e JOIN messages m ON m.id=e.message_id
       JOIN topics t ON t.id=m.topic_id WHERE m.author IN ('owner','assistant') AND m.erased_at IS NULL AND (m.modality='text' AND m.call_id IS NULL OR EXISTS(SELECT FROM voice_calls vc WHERE vc.message_id=m.id))
       AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=m.id)`

const readMessages = messageBase + " AND m.topic_id=$1"

func scanMessage(row pgx.Row) (Message, error) {
	var m Message
	var card *messageWidget
	var asked []Request
	err := row.Scan(&m.MovedAt, &m.Call, &m.CallID, &m.MemoriesSaved, &m.MemoriesSuggested, &m.SteeredInto, &m.ID, &m.Seq, &m.Author, &m.Body, &m.Rev, &m.CanRetry, &m.Retrying, &m.CreatedAt, &m.ReplyTo, &m.State, &m.TopicID, &m.TopicLinks, &m.Records, &m.ScheduleLinks, &m.Documents, &m.BriefLinks, &asked, &m.File, &m.MoreImages, &m.FromMainChat, &m.Destinations, &m.ForwardedFrom, &m.Sources, &m.Quote, &card, &m.Jobs, &m.Browsed, &m.Session, &m.Brief, &m.LoginCode)
	m.CreatedAt = m.CreatedAt.UTC()
	m.Widget = card.current()
	m.Prompts = asPrompts(asked)
	return m, err
}

type Window struct {
	Scope   string
	Limit   int
	Cursor  int64
	Forward bool

	// The snapshot the client has.
	WorkspaceTag string
}

func (s *Store) History(ctx context.Context, w Window) (Page, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	p := Page{Mode: ProtocolMode, Messages: []Message{}, PushEnabled: s.pushEnabled.Load()}
	err = tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&p.ChatID)
	if err != nil {
		return Page{}, err
	}
	order := " AND e.seq < $2 ORDER BY e.seq DESC LIMIT $3"
	if w.Forward {
		order = " AND e.seq > $2 ORDER BY e.seq LIMIT $3"
	}
	query := messageBase + " AND (m.topic_id=$1 OR t.in_workspace)"
	topic := p.ChatID
	if w.Scope != "" {
		topic = w.Scope
		query = readMessages + " AND (t.is_chat OR t.in_workspace)"
	}
	rows, err := tx.Query(ctx, query+order, topic, w.Cursor, w.Limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(p.Messages) == w.Limit {
			p.More = true
			break
		}
		m, err := scanMessage(rows)
		if err != nil {
			return Page{}, err
		}
		p.Messages = append(p.Messages, m)
	}
	if !w.Forward {
		slices.Reverse(p.Messages)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if w.Scope == "" {
		// A non-nil list advertises incremental status updates, even when
		// initially empty.
		p.ReplyChanges = []ReplyChange{}
		if w.Forward {
			rows, err := tx.Query(ctx, `SELECT `+callProjection+`,coalesce(e.steered_into::text,''),m.id::text,e.seq,m.rev,e.state,
                 CASE WHEN e.state='failed' THEN `+retryableReply+` ELSE false END,
                 e.retried AND e.state IN ('queued','running'),date_trunc('second',e.moved_at)
               FROM chat_entries e JOIN messages m ON e.message_id=m.id JOIN topics t ON t.id=m.topic_id
               WHERE e.reply_seq>$1 AND e.seq<=$1 AND m.author='owner' AND (t.is_chat OR t.in_workspace)
                 AND m.erased_at IS NULL AND (m.modality='text' AND m.call_id IS NULL OR EXISTS(SELECT FROM voice_calls vc WHERE vc.message_id=m.id))`, w.Cursor)
			if err != nil {
				return Page{}, err
			}
			p.ReplyChanges, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ReplyChange])
			if err != nil {
				return Page{}, err
			}
		}
	}
	p.Capabilities = &ClientCapabilities{
		Contract: Contract, Features: []string{"profileContext", "messageTrace", "researchQueries", "attentionRules", "areaMemory", "personalContext", "declineSuggestion", "imageThumbnails", "multipleImages", "routines", "briefPlans", "structuredBriefs", "quotedReplies", "answerCorrections", "sideQuestions", "decisionHistory", "videoCalls", "callPictures", "callRequests", "managedCalls", "callSession", "workspaceTag", "browserDecisions", "presence", "longReplies", "date", "checklist", "chart", "budget", "map", "comparison", "timeline"},
		Prompts: integration.PromptKinds(),
	}
	p.Workspace, err = readWorkspace(ctx, tx)
	if err != nil {
		return Page{}, err
	}
	s.schedule.showQuietHours(&p.Workspace.Attention)
	p.Memory, err = readMemory(ctx, tx, p.ChatID)
	if err == nil && topic != p.ChatID {
		p.TopicMemory, err = readMemory(ctx, tx, topic)
		if errors.Is(err, pgx.ErrNoRows) {
			p.TopicMemory = nil
			err = nil
		}
	}
	if err != nil {
		return Page{}, err
	}
	return p, tx.Commit(ctx)
}

// All writers take the sync clock before allocating a cursor. Sequence order
// therefore matches commit order even when two devices submit concurrently.
func lockClock(ctx context.Context, tx pgx.Tx) error {
	var head int64
	return tx.QueryRow(ctx, "SELECT head FROM sync_clock WHERE singleton FOR UPDATE").Scan(&head)
}

func (s *Store) withClock(ctx context.Context, writer string, change func(pgx.Tx) error) error {
	return s.writeWithClock(ctx, writer, nil, change)
}

// Preparation and publication share a transaction so the upload and content
// locks survive through commit. Only publication needs the global clock.
func (s *Store) writeWithClock(ctx context.Context, writer string, prepare, change func(pgx.Tx) error) error {
	var hold telemetry.Span
	defer func() { hold.End("closed") }()
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if prepare != nil {
			if err := prepare(tx); err != nil {
				return err
			}
		}
		wait := s.Metrics.BeginClock("clock_wait", writer)
		err := lockClock(ctx, tx)
		wait.End(telemetry.Reason(err))
		if err != nil {
			return err
		}
		hold = s.Metrics.BeginClock("clock_hold", writer)
		return change(tx)
	})
}

// CheckCall rejects stale pairings and inactive topics before starting a paid session.
func (s *Store) CheckCall(ctx context.Context, main, topic string) (CallProfile, error) {
	var name string
	var valid bool
	err := s.db.QueryRow(ctx, `SELECT identity_key, EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat AND state='active')
 AND ($2::text='' OR EXISTS(SELECT FROM topics WHERE id=nullif($2,'')::uuid AND in_workspace AND state='active')) FROM chat_automation`, main, topic).Scan(&name, &valid)
	if err != nil {
		return CallProfile{}, err
	}
	if !valid {
		return CallProfile{}, ErrChanged
	}
	identity, err := readIdentity(name)
	if err != nil {
		return CallProfile{}, err
	}
	name = identity.Name
	if name == "" {
		name = "Pip"
	}
	profile := CallProfile{Name: name}
	if s.schedule.zone != nil {
		profile.Now = s.schedule.now().In(s.schedule.zone)
	}
	if profile.Recent, err = s.beforeCall(ctx, main, topic); err != nil {
		return CallProfile{}, err
	}
	rows, err := s.db.Query(ctx, `SELECT category,content_key FROM memory_records
   WHERE book=$1 AND origin='owner' AND category IN ('about','communication') AND area='' AND NOT disputed AND expires_at IS NULL
   ORDER BY observed_at,id`, main)
	if err != nil {
		return CallProfile{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var category, text string
		if err := rows.Scan(&category, &text); err != nil {
			return CallProfile{}, err
		}
		if err := content.Memory.Load(&text); err != nil {
			return CallProfile{}, err
		}
		note := Note{Body: text, Origin: "owner", Category: category}
		profile.applyVoiceOptions(note)
		profile.applyCaller(note)
	}
	return profile, rows.Err()
}

func (s *Store) Send(ctx context.Context, c Command, expected string) (Page, error) {
	p := Page{Mode: ProtocolMode}
	if sideCommand.MatchString(c.Body) || retiredCommand.MatchString(c.Body) {
		return Page{}, ErrWorkInvalid
	}
	plain := c.File == nil && c.QuoteID == ""
	elsewhere := asksMemoryScreen(c.Body)
	if elsewhere && !plain && strings.HasPrefix(strings.TrimSpace(c.Body), "/") {
		return Page{}, ErrWorkInvalid
	}
	if c.File != nil && c.File.Kind == "meeting" && (c.QuoteID != "" || !agenttools.Text(c.Body, 240) || currentOnly(c.Body)) {
		return Page{}, ErrWorkInvalid
	}
	// Client delegation gives the worker no camera frames. The app attaches one.
	if c.VoiceRequest && (c.QuoteID != "" || c.File != nil && c.File.Kind != "image") {
		return Page{}, ErrWorkInvalid
	}
	if c.CallID != "" && (!c.VoiceRequest || !ValidID(c.CallID)) {
		return Page{}, ErrWorkInvalid
	}
	if c.QuoteID != "" && !ValidID(c.QuoteID) || c.CorrectionFor != "" && (!ValidID(c.CorrectionFor) || c.QuoteID == "") {
		return Page{}, ErrWorkInvalid
	}
	if !c.validFiles() {
		return Page{}, ErrWorkInvalid
	}
	inserted := false
	var topic string
	resolveTopic := func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&p.ChatID); err != nil {
			return err
		}
		if expected != "" && expected != p.Tag() {
			return ErrChanged
		}
		topic = p.ChatID
		if c.TopicID != "" {
			if c.TopicID == p.ChatID {
				return ErrWorkInvalid
			}
			topic = c.TopicID
		}
		return nil
	}
	writer := "send"
	var files []preparedFile
	var prepare func(pgx.Tx) error
	if c.File != nil {
		writer = "attachment"
		prepare = func(tx pgx.Tx) error {
			// One order for every sender, so two sends cannot wait for each other.
			ids := []string{c.CommandID}
			for _, f := range c.MoreImages {
				ids = append(ids, f.ID)
			}
			for _, id := range slices.Sorted(slices.Values(ids)) {
				if err := fileLock(ctx, tx, id); err != nil {
					return err
				}
			}
			if err := resolveTopic(tx); err != nil {
				return err
			}
			// Replays no longer have upload parts. Compare the committed
			// receipt under the clock just like a text-only replay.
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM messages WHERE id=$1)", c.CommandID).Scan(&exists); err != nil || exists {
				return err
			}
			if err := activeTopic(ctx, tx, topic); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM chat_files WHERE id=ANY($1::uuid[]))", ids).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrConflict
			}
			files = c.files(topic)
			for i := range files {
				if err := files[i].prepare(ctx, tx); err != nil {
					return err
				}
			}
			return nil
		}
	}
	err := s.writeWithClock(ctx, writer, prepare, func(tx pgx.Tx) error {
		if err := resolveTopic(tx); err != nil {
			return err
		}
		m, err := scanMessage(tx.QueryRow(ctx, messageBase+" AND m.id=$1", c.CommandID))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := activeTopic(ctx, tx, topic); err != nil {
				return err
			}
			inserted = true
			state := "queued"
			note, remember := memoryRequest(c.Body)
			if plain && (remember || elsewhere) {
				state = "completed"
			}
			m, err = appendMessage(ctx, tx, topic, c.CommandID, c.Body, &state, nil)
			if err == nil && c.VoiceRequest {
				err = c.joinCall(ctx, tx)
				m.CallID = c.CallID
			}
			if err == nil && c.QuoteID != "" {
				if err = c.recordQuote(ctx, tx, topic); err != nil {
					return err
				}
				m, err = scanMessage(tx.QueryRow(ctx, readMessages+" AND m.id=$2", topic, c.CommandID))
			}
			if err == nil && c.File != nil {
				if len(files) == 0 || files[0].Topic != topic {
					return ErrConflict
				}
				m.File = &files[0].ChatFile
				for i := range files {
					if err = files[i].publish(ctx, tx, m.ID, i); err != nil {
						return err
					}
					if i > 0 {
						m.MoreImages = append(m.MoreImages, files[i].ChatFile)
					}
				}
			}
			if err == nil && state == "completed" && elsewhere {
				_, err = appendMessage(ctx, tx, topic, newID(), "Nothing has changed. Open Memory to edit or forget a note.", nil, &m.ID)
			} else if err == nil && state == "completed" {
				dest := &p.TopicMemory
				if topic == p.ChatID {
					dest = &p.Memory
				}
				*dest, err = rememberNote(ctx, tx, topic, topic, m.ID, note)
			} else if err == nil && state == "queued" && currentOnly(c.Body) {
				_, err = tx.Exec(ctx, "UPDATE chat_entries SET private_input=true,steer_until=seq WHERE message_id=$1", m.ID)
			}
			if err != nil {
				return err
			}
		case err != nil:
			return err
		case (m.Quote == nil) != (c.QuoteID == "") || m.Quote != nil && (m.Quote.ID != c.QuoteID || m.Quote.CorrectionFor != c.CorrectionFor):
			return ErrConflict
		case m.Author != "owner" || m.Body != c.Body || m.TopicID != c.TopicID || !c.sameFiles(m):
			return ErrConflict
		}
		if !inserted {
			var voice bool
			if err := tx.QueryRow(ctx, "SELECT voice_request FROM chat_entries WHERE message_id=$1", m.ID).Scan(&voice); err != nil {
				return err
			}
			if voice != c.VoiceRequest || m.CallID != c.CallID {
				return ErrConflict
			}
		}
		p.Messages = []Message{m}
		return nil
	})
	if err == nil && inserted {
		s.Metrics.Count("chat_send", "new")
		s.changes.notify()
	} else if err == nil {
		s.Metrics.Count("chat_send", "duplicate")
	}
	return p, err
}

func appendMessage(ctx context.Context, tx pgx.Tx, topic, id, body string, state, replyTo *string) (Message, error) {
	// Only a local memory command is already complete at insertion.
	return appendEntry(ctx, tx, topic, id, body, state, replyTo, state != nil && *state == "completed")
}

func appendEntry(ctx context.Context, tx pgx.Tx, topic, id, body string, state, replyTo *string, memoryCommand bool) (Message, error) {
	author := "owner"
	// A question placed in a different topic is a standalone assistant entry.
	if state == nil {
		author = "assistant"
	}
	tag, err := tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,reply_to,created_at)
        VALUES($1,$2,$3,$4,$5,clock_timestamp()) ON CONFLICT (id) DO NOTHING`, id, topic, author, body, replyTo)
	if err != nil {
		return Message{}, err
	}
	// Hidden or erased messages can still own the command ID.
	if tag.RowsAffected() == 0 {
		return Message{}, ErrConflict
	}
	if _, err = tx.Exec(ctx, `UPDATE topics SET rev=rev+1,last_activity_at=clock_timestamp() WHERE id=$1`, topic); err != nil {
		return Message{}, err
	}
	seq, err := publish(ctx, tx, id, replyTo)
	if err != nil {
		return Message{}, err
	}
	if author == "assistant" {
		if _, err = tx.Exec(ctx, "UPDATE topics SET last_reply_seq=$2 WHERE id=$1 AND in_workspace", topic, seq); err != nil {
			return Message{}, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO chat_entries(message_id,seq,state,memory_command) VALUES($1,$2,$3,$4)`, id, seq, state, memoryCommand); err != nil {
		return Message{}, err
	}
	if replyTo != nil {
		if err = inherit(ctx, tx, id, *replyTo); err != nil {
			return Message{}, err
		}
	}
	return scanMessage(tx.QueryRow(ctx, readMessages+" AND m.id=$2", topic, id))
}

// Only references belong in the change log. Read the current message body at delivery.
func publish(ctx context.Context, tx pgx.Tx, id string, also *string) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `WITH tick AS (UPDATE sync_clock SET head=head+1 RETURNING head)
        INSERT INTO sync_batches(seq,refs)
        SELECT head,(SELECT jsonb_agg(jsonb_build_object('kind','message','id',id,'rev',rev::text))
        FROM messages WHERE id=$1 OR id=$2) FROM tick RETURNING seq`, id, also).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("publish chat change: %w", err)
	}
	return seq, nil
}

// A deferred rollback is a no-op after commit. On failure preserve the
// operation error that caused the transaction to be abandoned.
func rollback(ctx context.Context, tx pgx.Tx) { _ = tx.Rollback(ctx) }
