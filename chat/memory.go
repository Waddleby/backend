package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

const (
	maxNotes       = 32
	maxNoteBytes   = 1024
	maxMemoryBytes = 8192
)

type Note struct {
	Lesson      string     `json:"lesson,omitempty"`
	RecalledAt  *time.Time `json:"recalledAt,omitzero"`
	Concise     string     `json:"concise,omitempty"`
	ProfilePage string     `json:"profilePage,omitempty"`
	SavedBy     string     `json:"savedBy,omitempty"`
	Area        string     `json:"area,omitempty"`
	Examples    []string   `json:"examples,omitempty"`
	Ref         string     `json:"ref"`
	Category    string     `json:"category"`
	Origin      string     `json:"origin"`
	Revision    int64      `json:"revision"`
	Observed    time.Time  `json:"observed"`
	Expires     *time.Time `json:"expires,omitempty"`
	SourceTopic string     `json:"sourceTopic,omitempty"`
	Evidence    int        `json:"evidence,omitzero"`
	Disputed    bool       `json:"disputed,omitzero"`
	ID          string     `json:"id"`
	Body        string     `json:"body"`
	After       int64      `json:"after"` // Never include this note in an earlier queued turn.
	// When the owner last reworded the note. For the server only.
	Corrected *time.Time `json:"-"`
}

type MemorySnapshot struct {
	global  bool
	Book    string `json:"book"`
	Version int64  `json:"version"`
	Notes   []Note `json:"notes"`
	floor   int64
}

// Receipts count successful writes at the time of the reply. Reading or
// later editing a note never changes what the reply did.
func recordMemoryReceipt(ctx context.Context, tx pgx.Tx, reply, book, note string) error {
	tag, err := tx.Exec(ctx, `WITH saved AS (
        UPDATE memory_records SET saved_by=$1
        WHERE book=$2 AND id=$3 AND saved_by IS NULL
        RETURNING origin='suggestion' AS suggested
    ) UPDATE chat_entries SET
      memories_saved=memories_saved+CASE WHEN suggested THEN 0 ELSE 1 END,
      memories_suggested=memories_suggested+CASE WHEN suggested THEN 1 ELSE 0 END
      FROM saved WHERE message_id=$1`, reply, book, note)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// A note that does not fit must not take the reply with it. The savepoint
// also restores any older note this one was meant to replace.
func saveNote(ctx context.Context, tx pgx.Tx, save func(pgx.Tx) error) (saved, full bool, err error) {
	err = pgx.BeginFunc(ctx, tx, save)
	switch {
	case errors.Is(err, ErrMemoryFull):
		return false, true, nil
	case errors.Is(err, ErrMemoryDuplicate):
		return false, false, nil
	}
	return err == nil, false, err
}

// Correct the reply's claim that a note was saved.
func reportOutdated(ctx context.Context, tx pgx.Tx, topic, reply string, notes []string) error {
	if len(notes) == 0 {
		return nil
	}
	id := newID()
	text := "I didn’t save this, because you asked for it before you forgot a note:\n\n- " + strings.Join(notes, "\n- ") + "\n\nSend it again if you want to keep it."
	if _, err := appendMessage(ctx, tx, topic, id, text, nil, nil); err != nil {
		return err
	}
	return inherit(ctx, tx, id, reply)
}

func reportUnsaved(ctx context.Context, tx pgx.Tx, topic string, notes []string) error {
	if len(notes) == 0 {
		return nil
	}
	text := "Memory is full, so I didn’t save this:\n\n- " + strings.Join(notes, "\n- ") + "\n\nRemove a note in Memory, then ask me again."
	_, err := appendMessage(ctx, tx, topic, newID(), text, nil, nil)
	return err
}

// noteHistory outlives a rewording. reach names the notebooks whose older
// messages may repeat wording the note no longer shows, here or in a note
// derived from it. Forgetting the note later hides those messages as well.
type noteHistory struct {
	corrected *time.Time
	reach     []string
}

type MemoryChange struct {
	lesson      string
	recalledAt  *time.Time
	reply       string
	Area        *string `json:"area,omitzero"`
	TopicID     string  `json:"topicId,omitempty"`
	Category    string  `json:"category,omitempty"`
	origin      string
	sources     []string
	sourceTopic string
	expires     *time.Time
	ChatID      string `json:"chatId"`
	Version     int64  `json:"version"`
	Action      string `json:"action"`
	ID          string `json:"id"`
	Body        string `json:"body,omitempty"`
}

var (
	ErrMemoryInvalid   = errors.New("invalid memory change")
	ErrMemoryFull      = errors.New("memory limit reached")
	ErrMemoryStale     = errors.New("memory changed")
	ErrMemoryDuplicate = errors.New("already remembered")
	rememberPrefix     = regexp.MustCompile(`(?i)^(?:/remember\s+|(?:please\s+)?remember(?:\s+that\s+|:\s*)|merk(?:e)? dir(?: bitte)?(?:, dass\s+|:\s*))`)
)

// Recognize only an explicit leading request in a new owner send. Never
// extract facts from quoted replies, model output or a history replay.
func memoryRequest(body string) (string, bool) {
	text := strings.TrimSpace(body)
	prefix := rememberPrefix.FindString(text)
	if prefix == "" || (strings.HasSuffix(text, "?") && !strings.HasPrefix(prefix, "/")) {
		return "", false
	}
	return strings.TrimSpace(text[len(prefix):]), true
}

// A page is a projection of the active revision. Changing scope, category or
// review state immediately moves the note without copying it or changing its ID.
func (n Note) profilePage(global bool) string {
	if !global || n.Origin != "owner" || n.Area != "" || n.Disputed || n.Expires != nil {
		return ""
	}
	switch n.Category {
	case "identity", "communication":
		return "assistant"
	case "about":
		return "account"
	}
	return ""
}

func readMemory(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, chat string) (*MemorySnapshot, error) {
	var m MemorySnapshot
	var corrected map[string]*time.Time
	err := db.QueryRow(ctx, `SELECT chat_id::text,version,context_floor,(SELECT is_chat FROM topics WHERE id=chat_id),
    coalesce((SELECT jsonb_agg(jsonb_build_object('id',id,'savedBy',saved_by,'body',content_key,'lesson',lesson,'recalledAt',recalled_at,'concise',coalesce(concise_key,''),'after',after_seq,'ref',ref,'revision',revision,
        'area',area,'category',category,'origin',origin,'sourceTopic',coalesce(source_topic::text,''),'observed',observed_at,
        'expires',expires_at,'disputed',disputed,'evidence',cardinality(sources),
        'examples',CASE WHEN origin IN ('suggestion','inferred','assistant') THEN ARRAY(
          SELECT x.body FROM messages x JOIN chat_entries e ON e.message_id=x.id
          WHERE x.id=ANY(sources) AND x.topic_id=m.chat_id AND x.author='owner' AND x.erased_at IS NULL
          AND e.state='completed' AND NOT e.private_input AND NOT e.memory_command
          AND e.seq>greatest(m.context_floor,coalesce((SELECT context_floor FROM chat_memory g JOIN topics t ON t.id=g.chat_id WHERE t.is_chat),0))
          ORDER BY e.seq DESC LIMIT 3) END) ORDER BY observed_at,id)
        FROM memory_records WHERE book=m.chat_id AND (expires_at IS NULL OR expires_at>now())),'[]'::jsonb),
    coalesce((SELECT jsonb_object_agg(id,corrected_at) FROM memory_records WHERE book=m.chat_id AND corrected_at IS NOT NULL),'{}'::jsonb)
    FROM chat_memory m WHERE chat_id=$1`, chat).Scan(&m.Book, &m.Version, &m.floor, &m.global, &m.Notes, &corrected)
	if err != nil {
		return nil, err
	}
	for i := range m.Notes {
		m.Notes[i].Corrected = corrected[m.Notes[i].ID]
		if m.Notes[i].Concise != "" {
			if err := content.Memory.Load(&m.Notes[i].Concise); err != nil {
				return nil, err
			}
		}
		m.Notes[i].ProfilePage = m.Notes[i].profilePage(m.global)
		if err := content.Memory.Load(&m.Notes[i].Body); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

func (c MemoryChange) valid() bool {
	if c.Area != nil && (*c.Area != "" && !agenttools.AreaName(*c.Area) || c.Action != "add" && c.Action != "edit") || c.TopicID != "" && !ValidID(c.TopicID) || c.Category != "" && !slices.Contains(noteCategories, c.Category) || !ValidID(c.ChatID) || !ValidID(c.ID) || c.Version < 1 {
		return false
	}
	switch c.Action {
	case "forget", "forget_source", "decline":
		return c.Body == ""
	case "add", "edit":
		return strings.TrimSpace(c.Body) != "" && len(c.Body) <= maxNoteBytes && utf8.ValidString(c.Body) && !strings.ContainsRune(c.Body, 0)
	}
	return false
}

// All mutations hold the same clock lock as send and claim. Versioned
// compare-and-swap makes a lost WebSocket acknowledgement safe to retry.
func (m *MemorySnapshot) apply(ctx context.Context, tx pgx.Tx, c MemoryChange) error {
	c.Body = strings.TrimSpace(c.Body)
	if !c.valid() {
		return ErrMemoryInvalid
	}
	index := slices.IndexFunc(m.Notes, func(n Note) bool { return n.ID == c.ID })
	area := ""
	if index >= 0 {
		area = m.Notes[index].Area
	}
	if c.Action == "add" || c.Action == "edit" {
		if c.Category == "identity" && !m.global {
			return ErrMemoryInvalid
		}
		if c.Area != nil {
			area = *c.Area
		}
		if !m.global {
			var inherited string
			if err := tx.QueryRow(ctx, "SELECT topic_area($1)", c.ChatID).Scan(&inherited); err != nil {
				return err
			}
			if c.Area != nil && *c.Area != "" && *c.Area != inherited {
				return ErrMemoryInvalid
			}
			if c.Action == "add" || c.Area != nil {
				area = inherited
			}
		}
		if c.Category == "identity" && area != "" {
			return ErrMemoryInvalid
		}
		if area != "" {
			var ok bool
			if err := tx.QueryRow(ctx, "SELECT areas ? $1 FROM attention_settings", area).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrMemoryInvalid
			}
		}
	}
	if c.Version != m.Version {
		if c.Version == m.Version-1 && ((c.Action == "forget" || c.Action == "decline") && index < 0 ||
			(index >= 0 && m.Notes[index].Area == area && m.Notes[index].Body == c.Body)) {
			return nil
		}
		return ErrMemoryStale
	}
	if (c.Action == "add") != (index < 0) {
		return ErrMemoryStale
	}
	if c.Action == "decline" {
		return m.decline(ctx, tx, m.Notes[index])
	}
	for _, n := range m.Notes {
		if n.ID != c.ID && n.Area == area && strings.EqualFold(n.Body, c.Body) {
			return ErrMemoryDuplicate
		}
	}
	var head int64
	if err := tx.QueryRow(ctx, "SELECT head FROM sync_clock WHERE singleton").Scan(&head); err != nil {
		return err
	}
	// New wording keeps the conversation and marks the note as corrected, so
	// that Pip follows it over older messages. Accepting Pip's shorter wording
	// is no correction. Forgetting a note, clearing a field of a profile form
	// or moving a note to another area hides everything said before.
	var past noteHistory
	if index >= 0 {
		if err := tx.QueryRow(ctx, "SELECT corrected_at,reach::text[] FROM memory_records WHERE ref=$1", m.Notes[index].Ref).Scan(&past.corrected, &past.reach); err != nil {
			return err
		}
	}
	reworded := c.Action == "edit" && m.Notes[index].Body != c.Body && m.Notes[index].Concise != c.Body
	hide := c.Action == "forget" || c.Action == "edit" && (m.Notes[index].Area != area || clearsProfileField(m.Notes[index].Body, c.Body))
	// Resetting the reply style removes nothing that the owner wrote.
	cut := hide && (c.Action != "forget" || !onlyReplyChoices(m.Notes[index].Body) || slices.Contains(past.reach, c.ChatID))
	next := MemorySnapshot{Version: m.Version + 1, Notes: slices.Clone(m.Notes), floor: m.floor}
	note := Note{Area: area, ID: c.ID, Body: c.Body, After: head}
	switch c.Action {
	case "add":
		next.Notes = append(next.Notes, note)
	case "edit":
		if next.Notes[index].Area == area && next.Notes[index].Body == c.Body && !next.Notes[index].Disputed && (c.Category == "" || c.Category == next.Notes[index].Category) && next.Notes[index].Origin == "owner" {
			return nil
		}
		next.Notes[index] = note
	case "forget":
		next.Notes = slices.Delete(next.Notes, index, index+1)
	}
	if cut {
		next.floor = head
	}
	values := make([]string, len(next.Notes))
	for i, n := range next.Notes {
		values[i] = n.Body
	}
	data, err := json.Marshal(values)
	if err != nil {
		return err
	}
	if len(values) > maxNotes || len(data) > maxMemoryBytes {
		return ErrMemoryFull
	}
	if c.Action != "add" {
		reached, err := withdraw(ctx, tx, []string{m.Notes[index].Ref}, c.ChatID, head, hide)
		if err != nil {
			return err
		}
		if slices.Contains(past.reach, c.ChatID) || reworded && !onlyReplyChoices(m.Notes[index].Body) {
			reached = append(reached, c.ChatID)
		}
		past.reach = reached
		if hide {
			past.reach = nil
		}
	}
	if c.Action != "forget" {
		// Confirming unchanged wording keeps the link. Editing the text
		// withdraws the original revision and its association with the reply.
		var savedBy string
		if c.Action == "edit" {
			if m.Notes[index].Lesson == "episode" || m.Notes[index].Body == c.Body {
				c.lesson, c.recalledAt = m.Notes[index].Lesson, m.Notes[index].RecalledAt
				if c.lesson != "" {
					c.sourceTopic = m.Notes[index].SourceTopic
				}
			}
			if m.Notes[index].Body == c.Body {
				savedBy = m.Notes[index].SavedBy
			}
			// New wording does not make a temporary note permanent. A note
			// held for review expires for another reason and loses that date.
			if old := m.Notes[index]; !old.Disputed || old.Origin == "suggestion" {
				c.expires = old.Expires
			}
			if c.Category == "" {
				c.Category = m.Notes[index].Category
			}
		}
		if c.Category == "" {
			c.Category = "general"
		}
		if c.origin == "" {
			c.origin = "owner"
		}
		if c.sources == nil {
			c.sources = []string{}
		}
		key, err := content.Memory.Put(ctx, tx, []byte(c.Body))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memory_records(book,id,revision,content_key,after_seq,category,origin,sources,source_topic,expires_at,disputed,area,saved_by,lesson,recalled_at,corrected_at,reach)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8::uuid[],nullif($9,'')::uuid,$10,$7='suggestion',$11,nullif($12,'')::uuid,$13,$14,
         CASE WHEN $15 THEN clock_timestamp() ELSE $16::timestamptz END,coalesce($17::uuid[],'{}'))`, c.ChatID, c.ID, next.Version, key, head, c.Category, c.origin, c.sources, c.sourceTopic, c.expires, area, savedBy, c.lesson, c.recalledAt, reworded, past.corrected, past.reach); err != nil {
			return err
		}
	}
	if c.reply != "" && c.Action == "add" {
		if err := recordMemoryReceipt(ctx, tx, c.reply, c.ChatID, c.ID); err != nil {
			return err
		}
	}
	if err := markMemoryChange(ctx, tx, c.ChatID, head, cut); err != nil {
		return err
	}
	saved, err := readMemory(ctx, tx, c.ChatID)
	if err != nil {
		return err
	}
	*m = *saved
	return nil
}

// unconfirmed reports a guess that the owner has never accepted.
func (n Note) unconfirmed() bool { return n.Origin == "suggestion" || n.Origin == "inferred" }

// intent separates declining a guess from forgetting a fact. Apps without the
// decline action send forget for both. Hiding what a suggestion came from
// needs its own action. A typed /forget never passes here and always hides.
func (c MemoryChange) intent(notes []Note) string {
	switch {
	case c.Action == "forget_source":
		return "forget"
	case c.Action == "forget" && slices.ContainsFunc(notes, func(n Note) bool { return n.ID == c.ID && n.unconfirmed() }):
		return "decline"
	}
	return c.Action
}

// decline removes a guess and what was derived from it. The conversation, its
// summary and other suggestions stay.
func (m *MemorySnapshot) decline(ctx context.Context, tx pgx.Tx, n Note) error {
	if !n.unconfirmed() {
		return ErrMemoryStale
	}
	var head int64
	// Detach the sources first. Otherwise they would count as withdrawn, and
	// the summary and a call would lose those messages.
	if err := tx.QueryRow(ctx, `WITH kept AS (INSERT INTO memory_declined(source) SELECT unnest(sources) FROM memory_records WHERE ref=$1 ON CONFLICT DO NOTHING)
 SELECT head FROM sync_clock`, n.Ref).Scan(&head); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE memory_records SET sources='{}' WHERE ref=$1", n.Ref); err != nil {
		return err
	}
	if _, err := withdraw(ctx, tx, []string{n.Ref}, m.Book, head, false); err != nil {
		return err
	}
	if err := markMemoryChange(ctx, tx, m.Book, head, false); err != nil {
		return err
	}
	saved, err := readMemory(ctx, tx, m.Book)
	if err == nil {
		*m = *saved
	}
	return err
}

// declinedBefore reports that the owner already declined a suggestion from
// each of these sources. A new message can support it again.
func declinedBefore(ctx context.Context, tx pgx.Tx, sources []string) (declined bool, err error) {
	err = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM unnest($1::uuid[]) s(id) WHERE NOT EXISTS(SELECT FROM memory_declined d WHERE d.source=s.id))`, sources).Scan(&declined)
	return declined, err
}

// The owner stated that an opened note is no longer true. Stop using it and
// anything derived from it, but keep it for a month so a mistake is easy to
// undo. The new note stands on the owner's message, never on the old text.
func (m *MemorySnapshot) replaceNote(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, r *Request) (agenttools.Proposal, error) {
	at := slices.Index(r.memorySources, p.Target)
	old := slices.IndexFunc(m.Notes, func(n Note) bool { return n.Ref == p.Target })
	if at < 0 || old < 0 || m.Notes[old].Disputed {
		return p, ErrWorkChanged
	}
	r.memorySources = slices.Delete(slices.Clone(r.memorySources), at, at+1)
	// Refiling an active fact as a profile suggestion would leave nothing
	// active. Keep its section and area.
	if agenttools.ProfileSection(p.Section) && !agenttools.ProfileSection(m.Notes[old].Category) {
		p.Section = m.Notes[old].Category
	}
	if p.Area == "" {
		p.Area = m.Notes[old].Area
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE affected(ref) AS (
        SELECT $1::uuid UNION SELECT n.ref FROM memory_records n JOIN affected a ON n.sources @> ARRAY[a.ref]
    ), held AS (UPDATE memory_records SET disputed=true,expires_at=least(coalesce(expires_at,'infinity'),now()+interval '30 days')
        WHERE NOT disputed AND ref IN(SELECT ref FROM affected) RETURNING book)
    SELECT DISTINCT book::text,(SELECT head FROM sync_clock) FROM held WHERE book<>$2`, p.Target, m.Book)
	if err != nil {
		return p, err
	}
	type target struct {
		Book string
		Head int64
	}
	books, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return p, err
	}
	for _, b := range books {
		if err := markMemoryChange(ctx, tx, b.Book, b.Head, false); err != nil {
			return p, err
		}
	}
	return p, revokeStaleJobs(ctx, tx)
}

func (s *Store) ChangeMemory(ctx context.Context, data []byte) (Page, error) {
	var c MemoryChange
	if json.Unmarshal(data, &c, json.RejectUnknownMembers(true)) != nil || !c.valid() {
		return Page{}, ErrMemoryInvalid
	}
	p := Page{Mode: ProtocolMode, Messages: []Message{}}
	err := s.withClock(ctx, "memory", func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&p.ChatID); err != nil {
			return err
		}
		if c.ChatID != p.ChatID {
			return ErrChanged
		}
		var err error
		dest := &p.Memory
		if c.TopicID != "" {
			var allowed bool
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM topics WHERE id=$1 AND in_workspace AND (state='active' OR $2))", c.TopicID, c.Action != "add").Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrChanged
			}
			c.ChatID = c.TopicID
			dest = &p.TopicMemory
		}
		*dest, err = readMemory(ctx, tx, c.ChatID)
		if err != nil {
			return err
		}
		c.Action = c.intent((*dest).Notes)
		if err = (*dest).apply(ctx, tx, c); err != nil {
			return err
		}
		if (*dest).Version != c.Version {
			return publishWork(ctx, tx)
		}
		return nil
	})
	if err == nil && (p.TopicMemory != nil || p.Memory.Version != c.Version) {
		s.changes.notify()
	}
	return p, err
}

// Reopen the current owner message under the same lock as the reply. The
// model cannot designate a source, notebook ID or different owner turn.
func (j *Job) saveGlobal(ctx context.Context, tx pgx.Tx, reply string, p agenttools.Proposal, version int64) error {
	if j.main || version == 0 || j.file != nil || !j.interactive || j.task != "" || j.scheduled || j.event || j.callback != "" || currentOnly(j.owner) {
		return ErrWorkInvalid
	}
	var id, body, global string
	err := tx.QueryRow(ctx, `
    SELECT m.id::text,CASE WHEN m.author='owner' THEN m.body ELSE r.answer END,(SELECT id::text FROM topics WHERE is_chat)
    FROM messages m JOIN chat_entries e ON e.message_id=m.id
    LEFT JOIN chat_requests r ON r.message_id=m.id AND r.state='answered'
      AND r.proposal->>'tool'='ask_feedback' AND cardinality(r.selections)=0
    WHERE (m.id=$1 OR e.steered_into=$1) AND m.topic_id=$2 AND (m.author='owner' OR r.answer IS NOT NULL)
      AND NOT e.private_input AND NOT e.memory_command AND m.erased_at IS NULL
      AND NOT EXISTS(SELECT FROM chat_files WHERE id=m.id)
    ORDER BY e.seq DESC LIMIT 1`, j.id, j.topic).Scan(&id, &body, &global)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkInvalid
	}
	if err != nil {
		return err
	}
	section, ok := p.GlobalMemorySection(body)
	if currentOnly(body) || !ok {
		return ErrWorkInvalid
	}
	m, err := readMemory(ctx, tx, global)
	if err != nil {
		return err
	}
	origin := "assistant"
	if agenttools.ProfileSection(section) {
		origin = "suggestion"
	}
	return m.apply(ctx, tx, MemoryChange{reply: reply, ChatID: global, Version: version, Action: "add", ID: newID(), Category: section, Body: p.Detail, sourceTopic: j.topic, origin: origin, sources: []string{id}})
}
