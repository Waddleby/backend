package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

const (
	setupMemory   = "setup-memory"
	setupSettings = "setup-settings"
)

type setupAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

type setupEvidence struct {
	Priority setupAnswer `json:"priority,omitzero"`
	Guidance setupAnswer `json:"guidance,omitzero"`
	Style    setupAnswer `json:"style,omitzero"`
	Selected string      `json:"selected,omitempty"`
}

func (p *privateJob) onboarding() bool {
	return p.kind == "reflection" && (p.version == setupMemory || p.version == setupSettings)
}

// Only these answers go into the short-lived queue. The example is never
// evidence about the user. The greeting gets neither answers nor job results.
func (p SetupPlan) prepare(ctx context.Context, tx pgx.Tx, topic, origin string) error {
	var e setupEvidence
	if p.Priority != "" {
		e.Priority = setupAnswer{"What’s one thing you don’t want to slip through the cracks?", p.Priority}
	}
	if p.Guidance != "" {
		e.Guidance = setupAnswer{"When is it worth interrupting you, and what can wait?", p.Guidance}
	}
	queue := func(version, objective string) error {
		_, err := tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,topic_id,origin_id,kind,version,objective,inputs,prioritized,expires_at)
    VALUES($1,$2,$3,'reflection',$4,$5,$6,true,now()+interval '3 minutes')`, version+":"+origin, topic, origin, version, objective, e)
		return err
	}
	if e.Priority.Answer != "" || e.Guidance.Answer != "" {
		if err := queue(setupMemory, "Distill the owner's standing preferences from these question and answer pairs."); err != nil {
			return err
		}
	}
	if p.ReplyExample != "" {
		e.Style = setupAnswer{"A meeting moves up and your usual train will be too late. What should I tell you first?", p.ReplyExample}
	}
	e.Selected = p.Personality
	return queue(setupSettings, "Configure supported reply and interruption preferences from the owner's answers.")
}

type setupFact struct {
	Source   string `json:"source"`
	Quote    string `json:"quote"`
	Category string `json:"category"`
	Fact     string `json:"fact"`
}
type setupPreferences struct {
	Color     string   `json:"color,omitempty"`
	Moves     []string `json:"moves"`
	Attention []struct {
		Area  string `json:"area"`
		Mode  string `json:"mode"`
		Quote string `json:"quote"`
	} `json:"attention"`
}

func (e setupEvidence) memories(raw string) ([]setupFact, error) {
	var result struct {
		Memories []setupFact `json:"memories"`
	}
	if json.Unmarshal([]byte(raw), &result, json.RejectUnknownMembers(true)) != nil || result.Memories == nil || len(result.Memories) > 6 {
		return nil, ErrWorkInvalid
	}
	for i := range result.Memories {
		result.Memories[i].Fact = agenttools.OneLine(result.Memories[i].Fact)
		n := result.Memories[i]
		var answer string
		switch n.Source {
		case "priority":
			answer = e.Priority.Answer
		case "guidance":
			answer = e.Guidance.Answer
		default:
			return nil, ErrWorkInvalid
		}
		if !slices.Contains([]string{"core", "conventions", "delivery", "about", "routines"}, n.Category) || strings.TrimSpace(n.Quote) == "" || !agenttools.Quotes(answer, n.Quote) || !agenttools.Text(n.Fact, 300) || currentOnly(n.Fact) || samePassage(n.Fact, n.Quote) || samePassage(n.Fact, answer) {
			return nil, ErrWorkInvalid
		}
		for _, prior := range result.Memories[:i] {
			if samePassage(prior.Fact, n.Fact) {
				return nil, ErrWorkInvalid
			}
		}
	}
	return result.Memories, nil
}

func samePassage(a, b string) bool {
	normalize := func(s string) string { return strings.Trim(strings.Join(strings.Fields(s), " "), " .!?…") }
	return strings.EqualFold(normalize(a), normalize(b))
}

func (e setupEvidence) preferences(raw string) (string, []agenttools.AttentionEdit, error) {
	var p setupPreferences
	if json.Unmarshal([]byte(raw), &p, json.RejectUnknownMembers(true)) != nil || p.Moves == nil || p.Attention == nil || len(p.Attention) > 2 {
		return "", nil, ErrWorkInvalid
	}
	var style string
	if len(p.Moves) > 0 {
		if e.Style.Answer == "" && e.Guidance.Answer == "" && e.Priority.Answer == "" {
			return "", nil, ErrWorkInvalid
		}
		proposal := agenttools.Proposal{Tool: "save_memory", Section: "communication", Detail: "style:" + strings.Join(p.Moves, ",")}
		summary, ok := proposal.SetupDetail("", true, nil)
		if !ok {
			return "", nil, ErrWorkInvalid
		}
		style, ok = setupWriting(proposal.Detail, e.Selected, summary)
		if !ok {
			return "", nil, ErrWorkInvalid
		}
	}
	var rules []agenttools.AttentionEdit
	var prior []agenttools.Proposal
	for _, rule := range p.Attention {
		edit := agenttools.AttentionEdit{Area: rule.Area, Mode: rule.Mode}
		proposal := agenttools.Proposal{Tool: "set_attention", Detail: rule.Quote, Attention: &edit}
		if _, ok := proposal.SetupDetail(e.Guidance.Answer, false, prior); !ok {
			return "", nil, ErrWorkInvalid
		}
		prior = append(prior, proposal)
		if edit.Mode == "personal" {
			edit.Digest = "Evening brief"
		}
		if edit.Mode == "work_briefs" {
			edit.Digest = "Work updates"
		}
		rules = append(rules, edit)
	}
	return style, rules, nil
}

// Jobs settle under the sync clock lock. An owner's newer edits take precedence.
func (j *Job) finishOnboarding(ctx context.Context, tx pgx.Tx, raw string) error {
	p := j.private
	origin := strings.TrimPrefix(p.key, p.version+":")
	var e setupEvidence
	if !ValidID(origin) || json.Unmarshal(p.inputs, &e) != nil {
		return ErrWorkInvalid
	}
	var rev int64
	if err := tx.QueryRow(ctx, `SELECT setup_attention FROM chat_entries WHERE message_id=$1 AND state='queued' AND setup_role IS NOT NULL`, origin).Scan(&rev); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		return err
	}
	m, err := readMemory(ctx, tx, j.topic)
	if err != nil {
		return err
	}
	save := func(category, body, id string) error {
		change := MemoryChange{Action: "add", ID: newID(), ChatID: j.topic, Version: m.Version, Category: category, Body: body, sources: []string{origin}}
		if id != "" {
			change.Action = "edit"
			change.ID = id
		}
		err := m.apply(ctx, tx, change)
		if errors.Is(err, ErrMemoryDuplicate) {
			return nil
		}
		if errors.Is(err, ErrMemoryInvalid) || errors.Is(err, ErrMemoryFull) {
			return ErrWorkInvalid
		}
		return err
	}
	if p.version == setupMemory {
		notes, err := e.memories(raw)
		if err != nil {
			return err
		}
		for _, note := range notes {
			if err := save(note.Category, note.Fact, ""); err != nil {
				return err
			}
		}
		return nil
	}
	var color struct {
		Color string `json:"color"`
	}
	if json.Unmarshal([]byte(raw), &color) != nil {
		return ErrWorkInvalid
	}
	style, rules, err := e.preferences(raw)
	if err != nil {
		return err
	}
	if style != "" {
		var id string
		if e.Selected != "" {
			if err := tx.QueryRow(ctx, `SELECT id::text FROM memory_records WHERE book=$1 AND sources=ARRAY[$2::uuid] AND category='communication' AND NOT disputed`, j.topic, origin).Scan(&id); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrWorkChanged
				}
				return err
			}
		} else if slices.ContainsFunc(m.Notes, func(n Note) bool {
			return n.Category == "communication" && strings.HasPrefix(n.Body, "Written replies\n")
		}) {
			return ErrWorkChanged
		}
		if err := save("communication", style, id); err != nil {
			return err
		}
	}
	if len(color.Color) == 7 && validPlumage(color.Color) {
		var key string
		var revision int64
		if err := tx.QueryRow(ctx, "SELECT identity_key,identity_rev FROM chat_automation").Scan(&key, &revision); err != nil {
			return err
		}
		if revision == 1 {
			current, err := readIdentity(key)
			if err != nil {
				return err
			}
			if !strings.EqualFold(current.Color, color.Color) {
				key, err = content.Identity.Put(ctx, tx, []byte("Name: "+current.Name+"\nColor: "+strings.ToUpper(color.Color)+"\n"))
				if err != nil {
					return err
				}
				if _, err = tx.Exec(ctx, "UPDATE chat_automation SET identity_key=$1,identity_rev=identity_rev+1 WHERE identity_rev=1", key); err != nil {
					return err
				}
			}
		}
	}
	for _, edit := range rules {
		if err := changeAttention(ctx, tx, rev, edit); err != nil {
			return err
		}
		rev++
	}
	return nil
}

const setupPending = `EXISTS(SELECT FROM agent_jobs prep WHERE prep.origin_id=e.message_id AND prep.version IN ('setup-memory','setup-settings')
 AND prep.state IN ('queued','running') AND prep.expires_at>now())`
