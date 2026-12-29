package api

import (
	"encoding/json/v2"
	"sync"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/turn"
)

type prefix struct {
	turn.Progress
	expires time.Time
	frame   []byte
}

// Only progress codes cross the socket. The committed reply arrives via history. Subscribers
// share the immutable frame until the next update replaces it.
type preview struct {
	mu    sync.Mutex
	next  chan struct{}
	items map[string]prefix
}

func (p *preview) update(id, text string, at turn.Progress) {
	if !utf8.ValidString(id) || text != "" || at.Phase != "" && !at.Valid() {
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
	case at.Phase == "":
		delete(p.items, id)
	default:
		p.items[id] = prefix{Progress: at, expires: now.Add(3 * time.Minute)}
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

func previewFrame(id string, p turn.Progress) []byte {
	data, _ := json.Marshal(struct {
		Event    string        `json:"event"`
		ReplyTo  string        `json:"replyTo"`
		Text     string        `json:"text"`
		Phase    turn.Phase    `json:"phase,omitzero"`
		Activity turn.Activity `json:"activity,omitzero"`
	}{"chat.preview", id, "", p.Phase, p.Activity})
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
			frames = append(frames, previewFrame(id, turn.Progress{}))
		}
	}
	for id, v := range p.items {
		key := string(v.Phase) + "/" + string(v.Activity)
		if shown[id] == key {
			continue
		}
		if v.frame == nil {
			v.frame = previewFrame(id, v.Progress)
			p.items[id] = v
		}
		frames = append(frames, v.frame)
		shown[id] = key
	}
	return frames, p.next
}
