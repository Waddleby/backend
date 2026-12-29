package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

// Only recognized structured traits, the caller's chosen name and the last
// messages of the same chat cross into the call. Voice descriptions get traits
// alone. Raw USER.md, examples and free-form writing instructions stay out.
type CallProfile struct {
	Name, Personality string
	// What the owner asked to be called. Empty when they never said.
	Caller string
	// The owner's local time. Zero when unknown.
	Now time.Time
	// JSON lines, oldest first. Empty when the chat was quiet for a while.
	Recent string
}

// Old enough to cover a break, recent enough to still be what the owner has in mind.
const recentBeforeCall = 2 * time.Hour

type callLine struct {
	From       string `json:"from"`
	MinutesAgo int    `json:"minutesAgo"`
	Text       string `json:"text"`
	Working    bool   `json:"stillWorking,omitzero"`
	// The owner reworded a saved note after this. The note itself stays here.
	Outdated bool `json:"mayBeOutdated,omitzero"`
}

// recentLines returns what was just being talked about, newest last. Private
// messages and their answers, forgotten context, held notices and what an
// earlier call already summarized stay out.
func recentLines(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, topic string, now time.Time, within time.Duration, before int64) ([]callLine, error) {
	rows, err := db.Query(ctx, `SELECT CASE WHEN c.message_id IS NOT NULL THEN 'earlier call' WHEN m.author='owner' THEN 'caller' ELSE 'you' END,
 greatest(0,extract(epoch FROM $2::timestamptz-m.created_at)/60)::int,coalesce(c.summary,m.body),m.author='owner' AND coalesce(e.state IN ('queued','running'),false),
 coalesce(m.created_at<(SELECT max(n.corrected_at) FROM memory_records n JOIN topics x ON x.id=n.book WHERE x.is_chat OR x.id=$1),false)
 FROM chat_entries e JOIN messages m ON m.id=e.message_id LEFT JOIN voice_calls c ON c.message_id=m.id
 WHERE m.topic_id=$1 AND m.author IN ('owner','assistant') AND m.erased_at IS NULL AND NOT e.memory_command AND e.seq<$4
 AND (c.message_id IS NOT NULL OR m.modality='text' AND m.call_id IS NULL AND NOT e.private_input)
 AND (coalesce(e.state IN ('queued','running'),false) OR NOT `+hiddenInCall("e.seq")+`)
 AND NOT EXISTS(SELECT FROM chat_entries p WHERE p.message_id=m.reply_to AND (p.private_input OR p.memory_command))
 AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=m.id)
 AND c.forgotten IS NOT TRUE
 AND NOT EXISTS(SELECT FROM memory_withdrawn w WHERE w.source=m.id OR w.source=m.reply_to)
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat OR b.chat_id=$1),0)
 AND m.created_at>$2::timestamptz-make_interval(secs=>$3) AND trim(m.body)<>''
 ORDER BY e.seq DESC LIMIT 8`, topic, now, within.Seconds(), before)
	if err != nil {
		return nil, err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[callLine])
	slices.Reverse(lines)
	for i := range lines {
		lines[i].Text = excerptAt(strings.Join(strings.Fields(lines[i].Text), " "), 1, 400)
	}
	return lines, err
}

// beforeCall is all that the voice provider learns about the chat.
func (s *Store) beforeCall(ctx context.Context, main, topic string) (string, error) {
	lines, err := recentLines(ctx, s.db, cmp.Or(topic, main), s.schedule.now(), recentBeforeCall, math.MaxInt64)
	if err != nil {
		return "", err
	}
	var recent strings.Builder
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			return "", err
		}
		recent.Write(b)
		recent.WriteByte('\n')
	}
	return recent.String(), nil
}

// Setup saves the name in this exact form. Other notes about the owner stay out.
func (c *CallProfile) applyCaller(n Note) {
	if n.Origin != "owner" || n.Category != "about" || n.Disputed || n.Area != "" || n.Expires != nil {
		return
	}
	name, ok := strings.CutPrefix(n.Body, "Call me ")
	name, dot := strings.CutSuffix(name, ".")
	if ok && dot && agenttools.Text(name, 48) {
		c.Caller = name
	}
}

func VocalTraits(traits map[string]string) string {
	var parts []string
	if tone := map[string]string{
		"Professional": "Polished, measured and precise.",
		"Friendly":     "Warm and conversational.",
		"Candid":       "Direct and encouraging.",
		"Quirky":       "Playful and imaginative.",
		"Efficient":    "Crisp and straightforward.",
		"Cynical":      "Dry, understated wit.",
	}[traits["tone"]]; tone != "" {
		parts = append(parts, tone)
	}
	for _, pair := range []struct{ key, more, less string }{
		{"warmth", "Sound personable and reassuring.", "Use a neutral, matter-of-fact tone."},
		{"enthusiasm", "Use bright, energetic intonation.", "Keep the delivery even and calm."},
	} {
		switch traits[pair.key] {
		case "More":
			parts = append(parts, pair.more)
		case "Less":
			parts = append(parts, pair.less)
		}
	}
	switch traits["lead"] {
	case "A recommendation":
		parts = append(parts, "Confident and decisive.")
	case "What changed":
		parts = append(parts, "Measured and attentive, emphasizing key changes.")
	case "The trade-offs":
		parts = append(parts, "Thoughtful and balanced, with space between alternatives.")
	case "The answer":
		parts = append(parts, "Straight to the point.")
	}
	if len(parts) == 0 {
		return "Friendly, thoughtful and quietly confident."
	}
	return strings.Join(parts, " ")
}
func (c *CallProfile) applyVoiceOptions(n Note) {
	if n.Origin != "owner" || n.Category != "communication" || n.Disputed || n.Area != "" || n.Expires != nil {
		return
	}
	text, ok := strings.CutPrefix(n.Body, "Written replies\n")
	if !ok {
		return
	}
	keys := map[string]string{"Base style and tone": "tone", "Warmth": "warmth", "Enthusiasm": "enthusiasm", "Start replies with": "lead"}
	traits := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		label, value, ok := strings.Cut(line, ": ")
		if !ok || label == "Reply instructions" {
			break
		}
		if key := keys[label]; key != "" {
			traits[key] = strings.TrimSuffix(value, ".")
		}
	}
	c.Personality = VocalTraits(traits)
}
