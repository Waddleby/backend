package chat

import (
	"context"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

type Identity struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Rev   int64  `json:"rev"`
}

func validPlumage(color string) bool {
	if color == "Lake" || color == "Moss" || color == "Ember" {
		return true
	}
	if len(color) != 7 || color[0] != '#' {
		return false
	}
	_, err := hex.DecodeString(color[1:])
	return err == nil
}

// The owner's first selection sets the starting appearance. Later edits
// change appearance only. A preference remains an ordinary, forgettable note.
func (c WorkChange) setIdentity(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	if c.fromProposal || c.Target != "" || c.At != "" || c.Cooldown != "" || c.Booking != nil || c.Restore != 0 ||
		!agenttools.Text(c.Title, 48) || strings.ContainsAny(c.Title, "[]<>*_`") || c.Answer != "" {
		return ErrWorkInvalid
	}
	color := c.Status
	var role, greeting string
	if c.Rev == 0 {
		switch c.Status {
		case "custom":
			if c.Setup == nil || c.Avatar == "" {
				return ErrWorkInvalid
			}
			var err error
			role, err = c.Setup.apply(ctx, tx, policy, c.ChatID)
			if err != nil {
				return err
			}
			greeting = "I can help you plan the day. Let’s start with one thing you’d like off your plate."
		case "plan":
			role = "Help me plan ahead"
			color = "Lake"
			greeting = "I’ll help you organize what’s ahead. Give me a goal or a deadline and we’ll turn it into a plan."
		case "focus":
			role = "Help me focus on what matters"
			color = "Moss"
			greeting = "I’ll help you find what matters and leave the rest for later. What’s taking up the most space in your day?"
		case "decide":
			role = "Help me make decisions"
			color = "Ember"
			greeting = "I’ll help you weigh the trade-offs and pick a next step. What decision are you working through?"
		default:
			return ErrWorkInvalid
		}
		if c.Avatar != "" {
			color = c.Avatar
		}
	}
	if !validPlumage(color) {
		return ErrWorkInvalid
	}
	key, err := content.Identity.Put(ctx, tx, []byte("Name: "+c.Title+"\nColor: "+color+"\n"))
	if err != nil {
		return err
	}
	result, err := tx.Exec(ctx, "UPDATE chat_automation SET identity_key=$1,identity_rev=identity_rev+1 WHERE identity_rev=$2", key, c.Rev)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if c.Rev > 0 {
		return nil
	}
	m, err := readMemory(ctx, tx, c.ChatID)
	if err != nil {
		return err
	}
	note := MemoryChange{ChatID: c.ChatID, Version: m.Version, ID: newID(), Action: "add", Category: "identity", Body: role}
	if err = m.apply(ctx, tx, note); err != nil {
		return err
	}

	// Personality is already a reviewed instruction. Save it verbatim, even if
	// a separate private introduction has to wait for the model.
	saveStyle := func(input, reply string) error {
		if c.Setup != nil && c.Setup.OwnerName != "" {
			personal := MemoryChange{ChatID: c.ChatID, Version: m.Version, ID: newID(), Action: "add", Category: "about", Body: "Call me " + c.Setup.OwnerName + ".", reply: reply}
			if input != "" {
				personal.sources = []string{input}
			}
			if err = m.apply(ctx, tx, personal); err != nil && !errors.Is(err, ErrMemoryDuplicate) {
				return err
			}
		}
		if c.Setup == nil || strings.TrimSpace(c.Setup.Personality) == "" {
			return nil
		}
		style := MemoryChange{ChatID: c.ChatID, Version: m.Version, ID: newID(), Action: "add", Category: "communication", Body: c.Setup.Personality, reply: reply}
		if input != "" {
			style.sources = []string{input}
		}
		return m.apply(ctx, tx, style)
	}
	// The chosen role is already explicit. Only the optional free text needs
	// inference. Use a private system turn so setup text never appears as an owner message.
	if c.Setup != nil && (c.Setup.Priority != "" || c.Setup.Guidance != "" || c.Setup.ReplyExample != "") {
		const text = "Introduce yourself using the prepared profile."
		input := newID()
		if _, err = tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,quiet) VALUES($1,$2,'system',$3,true)`, input, c.ChatID, text); err != nil {
			return err
		}
		seq, err := publish(ctx, tx, input, nil)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO chat_entries(message_id,seq,state,private_input,setup_role,steer_until,setup_attention) VALUES($1,$2,'queued',true,$3,$2,(SELECT rev FROM attention_settings))`, input, seq, note.ID); err != nil {
			return err
		}
		if err := saveStyle(input, ""); err != nil {
			return err
		}
		return c.Setup.prepare(ctx, tx, c.ChatID, input)
	}
	hello := "Hi"
	if c.Setup != nil && c.Setup.OwnerName != "" {
		hello += " " + c.Setup.OwnerName
	}
	if c.Setup != nil && len(c.Setup.FirstDay) > 0 && policy.scheduledAI {
		greeting = "I’ll check what needs attention in your connected apps and suggest where to start."
	}
	msg, err := appendMessage(ctx, tx, c.ChatID, newID(), hello+", I’m "+c.Title+". "+greeting, nil, nil)
	if err != nil {
		return err
	}
	if err = recordMemoryReceipt(ctx, tx, msg.ID, c.ChatID, note.ID); err != nil {
		return err
	}
	return saveStyle("", msg.ID)
}

// Use the same restricted context on claim and recovery. No prior messages,
// connector inventory, unrelated notebook entries or pending actions.
func (j *Job) setupHistory(ctx context.Context, tx pgx.Tx) ([]line, error) {
	var key string
	var version int64
	if err := tx.QueryRow(ctx, "SELECT identity_key,identity_rev,version FROM chat_automation CROSS JOIN chat_memory WHERE chat_id=$1", j.topic).Scan(&key, &j.identityRev, &version); err != nil {
		return nil, err
	}
	id, err := readIdentity(key)
	if err != nil {
		return nil, err
	}
	j.targets = map[string]int64{"memory": version}
	var hours, partial bool
	var rules map[string]AreaRule
	if err := tx.QueryRow(ctx, `SELECT hours_set,areas,EXISTS(SELECT FROM agent_jobs WHERE origin_id=$1 AND version IN ('setup-memory','setup-settings') AND state<>'done') FROM attention_settings`, j.id).Scan(&hours, &rules, &partial); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text,ref::text,category,content_key FROM memory_records WHERE book=$1 AND (id=$2 OR sources=ARRAY[$3::uuid]) AND origin='owner' AND NOT disputed AND saved_by IS NULL ORDER BY id`, j.topic, j.setupRole, j.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []profileEntry
	for rows.Next() {
		var note, ref, category, text string
		if err := rows.Scan(&note, &ref, &category, &text); err != nil {
			return nil, err
		}
		if err := content.Memory.Load(&text); err != nil {
			return nil, err
		}
		if category == "communication" {
			text = writingGuidance(text)
		}
		entries = append(entries, profileEntry{File: category, Text: text})
		j.profileRefs = append(j.profileRefs, ref)
		j.setupNotes = append(j.setupNotes, note)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	contextData := map[string]any{"currentTopic": "Main Chat", "assistantName": id.Name, "purpose": "profile_setup", "preferences": entries, "hoursConfirmed": hours, "notificationRules": rules, "incomplete": partial}
	data, err := json.Marshal(contextData, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return []line{{Author: "workspace", Body: string(data)}, {Author: "owner", Body: j.owner}}, nil
}

func (j *Job) finishSetup(ctx context.Context, tx pgx.Tx, reply string) error {
	if !j.main || !j.interactive || len(j.proposals) != 0 || len(j.accepted) != 0 {
		return ErrWorkInvalid
	}
	for _, id := range j.setupNotes {
		if err := recordMemoryReceipt(ctx, tx, reply, j.topic, id); err != nil {
			return err
		}
	}
	return nil
}

// Fit inferred style into the same controls as explicit settings. A selected
// opener wins, and additional guidance stays editable in the same note.
func setupWriting(sample, selected, summary string) (string, bool) {
	keys, ok := strings.CutPrefix(sample, "style:")
	if !ok {
		return "", false
	}
	var lead string
	lines := []string{"Written replies"}
	if selected != "" {
		body, ok := strings.CutPrefix(selected, "Written replies\n")
		if !ok {
			return "", false
		}
		for line := range strings.SplitSeq(body, "\n") {
			switch line {
			case "Start replies with: A recommendation.", "Start replies with: The trade-offs.", "Start replies with: What changed.":
				if lead != "" {
					return "", false
				}
				lead = line
			case "Base style and tone: Professional.", "Base style and tone: Friendly.", "Base style and tone: Candid.", "Base style and tone: Quirky.", "Base style and tone: Efficient.", "Base style and tone: Cynical.":
				if len(lines) > 1 {
					return "", false
				}
				lines = append(lines, line)
			default:
				return "", false
			}
		}
	}
	moves := strings.Split(keys, ",")
	for i := range moves {
		moves[i] = strings.TrimSpace(moves[i])
	}
	if slices.Contains(moves, "warm") {
		lines = append(lines, "Warmth: More.")
	}
	if slices.Contains(moves, "steps") {
		lines = append(lines, "Headings and lists: More.")
	}
	if lead == "" {
		switch moves[0] {
		case "change", "impact":
			lead = "Start replies with: What changed."
		case "recommend", "action":
			lead = "Start replies with: A recommendation."
		case "tradeoffs":
			lead = "Start replies with: The trade-offs."
		case "direct":
			lead = "Start replies with: The answer."
		}
	}
	if lead != "" {
		lines = append(lines, lead)
	}
	if slices.Contains(moves, "brief") {
		lines = append(lines, "Level of detail: Brief.")
	}
	lines = append(lines, "Reply instructions: "+summary)
	return strings.Join(lines, "\n"), true
}
