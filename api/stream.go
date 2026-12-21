package api

import (
	"encoding/json/v2"
	"sync"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/turn"
)

type prefix struct {
	phase   turn.Phase
	expires time.Time
	frame   []byte
}

// Only progress phases cross the socket. The committed reply arrives via history. Subscribers
// share the immutable frame until the next update replaces it.
type preview struct {
	mu    sync.Mutex
	next  chan struct{}
	items map[string]prefix
}

func (p *preview) update(id, text string, phase turn.Phase) {
	if !utf8.ValidString(id) || text != "" || phase != "" && !phase.Valid() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.items == nil {
		p.items = make(map[string]prefix)
	}
	now := time.Now()
	p.expire(now)
	switch {
	case id == "":
		clear(p.items)
	case phase == "":
		delete(p.items, id)
	default:
		p.items[id] = prefix{phase: phase, expires: now.Add(3 * time.Minute)}
	}
	if p.next != nil {
		close(p.next)
		p.next = nil
	}
}

func (p *preview) expire(now time.Time) {
	for id, v := range p.items {
		if !now.Before(v.expires) {
			delete(p.items, id)
		}
	}
}

func previewFrame(id string, phase turn.Phase) []byte {
	data, _ := json.Marshal(struct {
		Event   string     `json:"event"`
		ReplyTo string     `json:"replyTo"`
		Text    string     `json:"text"`
		Phase   turn.Phase `json:"phase,omitzero"`
	}{"chat.preview", id, "", phase})
	return data
}

func (p *preview) snapshot(shown map[string]string) ([][]byte, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expire(time.Now())
	if p.next == nil {
		p.next = make(chan struct{})
	}
	var frames [][]byte
	if len(p.items) == 0 && len(shown) > 0 {
		clear(shown)
		return [][]byte{[]byte(`{"event":"chat.preview.clear"}`)}, p.next
	}
	for id := range shown {
		if _, ok := p.items[id]; !ok {
			delete(shown, id)
			frames = append(frames, previewFrame(id, ""))
		}
	}
	for id, v := range p.items {
		key := string(v.phase)
		if shown[id] == key {
			continue
		}
		if v.frame == nil {
			v.frame = previewFrame(id, v.phase)
			p.items[id] = v
		}
		frames = append(frames, v.frame)
		shown[id] = key
	}
	return frames, p.next
}
