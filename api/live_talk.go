package api

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/chat"
)

type liveEvent struct {
	Type       string `json:"type"`
	ID         string `json:"event_id"`
	Client     string `json:"client_event_id"`
	Start      *int   `json:"start_ms"`
	End        *int   `json:"end_ms"`
	Offset     *int   `json:"offset_ms"`
	Delta      string `json:"delta"`
	Delegation struct {
		ID     string `json:"id"`
		Target string `json:"target"`
	} `json:"delegation"`
	Error struct {
		Code   string `json:"code"`
		Client string `json:"client_event_id"`
	} `json:"error"`
}

// said is one uninterrupted stretch of speech. All times belong to the audio
// clock of one session.
type said struct {
	owner      bool
	text       string
	start, end int
	at         time.Time // Heard no earlier than this, by the server's clock.
}

// The transcript arrives a moment after the words.
const transcriptLag = 5 * time.Second

// liveTalk turns transcript fragments into requests. A delegation carries a
// time and no words, so the words come from here.
type liveTalk struct {
	earlier []chat.CallLine // From before a restart.
	lines   []said
	fresh   []said // Caller's words that no request contains yet.
	seen    map[string]bool
	pending []liveEvent
	spoke   int // End of the last words that counted as speech.
	cutoff  int
}

const (
	pauseMS  = 1400  // Words after a longer pause start a new line.
	lateMS   = 650   // Captions arrive this much after the speech.
	recentMS = 30000 // Older small talk is not part of a request.
	markMS   = 4000  // Closing punctuation can arrive during the next line.
)

var closing = regexp.MustCompile(`^[.?!…。？！]+$`)

// receive reports whether the caller said something new. Silence and a muted
// microphone produce no words. Noise can arrive as a caption without any.
func (t *liveTalk) receive(e liveEvent) (spoke bool) {
	if e.ID != "" && !t.first(e.ID) {
		return false
	}
	switch e.Type {
	case "session.input_transcript.delta", "session.output_transcript.delta":
		if e.Delta == "" || e.Start == nil || e.End == nil || *e.Start < 0 || *e.End < *e.Start {
			return false
		}
		s := said{owner: e.Type == "session.input_transcript.delta", text: e.Delta, start: *e.Start, end: *e.End, at: time.Now().Add(-transcriptLag)}
		if mark := strings.TrimSpace(s.text); closing.MatchString(mark) {
			t.close(s, mark)
			return false
		}
		t.lines = extend(t.lines, s)
		if s.owner {
			t.fresh = extend(t.fresh, s)
		}
		// The recap keeps the full call. Requests need the last few minutes.
		if len(t.lines) > 200 {
			t.lines = slices.Clone(t.lines[100:])
		}
		if !s.owner || s.end <= t.spoke {
			return false
		}
		line := t.lines[len(t.lines)-1].text
		if words(line) <= words(strings.TrimSuffix(line, s.text)) {
			return false
		}
		t.spoke = s.end
		return true
	case "session.delegation.created":
		if e.Delegation.ID != "" && e.Delegation.Target == "client" && e.Offset != nil && *e.Offset > t.cutoff && t.first("delegation "+e.Delegation.ID) {
			t.pending = append(t.pending, e)
		}
	}
	return false
}

// sound is a caption such as [noise] or (music). Its closing bracket can come later.
var sound = regexp.MustCompile(`\[[^\]]*(\]|$)|\([^)]*(\)|$)|<[^>]*(>|$)|\*[^*]*(\*|$)`)

// words counts the letters and digits that were spoken.
func words(text string) (n int) {
	for _, c := range sound.ReplaceAllString(text, "") {
		if unicode.IsLetter(c) || unicode.IsNumber(c) {
			n++
		}
	}
	return n
}

// first is false for an event that the provider repeats after reconnecting.
func (t *liveTalk) first(id string) bool {
	if t.seen == nil {
		t.seen = map[string]bool{}
	}
	old := t.seen[id]
	t.seen[id] = true
	return !old
}

func (t *liveTalk) close(s said, mark string) {
	for _, list := range [][]said{t.lines, t.fresh} {
		for i, l := range slices.Backward(list) {
			if l.owner == s.owner {
				if s.start-l.end < markMS && !strings.HasSuffix(l.text, mark) {
					list[i].text += mark
				}
				break
			}
		}
	}
}

func extend(list []said, s said) []said {
	if n := len(list); n > 0 && list[n-1].owner == s.owner && s.start-list[n-1].end < pauseMS {
		list[n-1].text += s.text
		list[n-1].end = s.end
		return list
	}
	return append(list, s)
}

// take returns the caller's words for the waiting delegations. Several for the
// same words are one request.
func (t *liveTalk) take() (id, words string) {
	if len(t.pending) == 0 {
		return "", ""
	}
	last := slices.MaxFunc(t.pending, func(a, b liveEvent) int { return cmp.Compare(*a.Offset, *b.Offset) })
	t.pending, t.cutoff = nil, *last.Offset
	var parts []string
	n := 0
	for _, s := range t.fresh {
		if s.start > *last.Offset+lateMS {
			break
		}
		n++
		if text := strings.TrimSpace(s.text); s.end >= *last.Offset-recentMS && text != "" {
			parts = append(parts, text)
		}
	}
	t.fresh = slices.Clone(t.fresh[n:])
	return last.Delegation.ID, strings.Join(parts, "\n")
}

func (t *liveTalk) heard() []chat.CallLine {
	out := slices.Clone(t.earlier)
	for _, s := range t.lines {
		l := chat.CallLine{From: chat.Assistant, Text: strings.TrimSpace(s.text), At: s.at}
		if s.owner {
			l.From = chat.Caller
		}
		if l.Text != "" {
			out = append(out, l)
		}
	}
	return out
}

var spokenLink = regexp.MustCompile(`(?m)^\s*https?://\S+\s*$\n?`)

// brief shortens a reply for the voice. The provider refuses more than 500
// tokens and a refused result would never be heard. Scripts without spaces
// need about a token for each character.
func brief(text string, tokens float64) string {
	text = strings.TrimSpace(spokenLink.ReplaceAllString(text, ""))
	for i, c := range text {
		if c < utf8.RuneSelf {
			tokens -= 0.3
		} else {
			tokens--
		}
		if tokens < 0 {
			head := text[:i]
			if at := strings.LastIndexAny(head, "\n.!?。"); at > len(head)/2 {
				_, size := utf8.DecodeRuneInString(head[at:])
				head = head[:at+size]
			}
			return strings.TrimSpace(head) + " […]"
		}
	}
	return text
}
