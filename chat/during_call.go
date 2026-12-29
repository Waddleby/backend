package chat

import "cmp"

// CallRef names a running call and where it started.
type CallRef struct{ ID, Chat, Topic string }

func (c CallRef) Conversation() string { return cmp.Or(c.Topic, c.Chat) }

// Owns reports whether a record is the transcript of this call.
func (c CallRef) Owns(r CallRecord) bool {
	return c.ID != "" && r.ID == c.ID && r.ChatID == c.Chat && r.TopicID == c.Topic
}

// DuringCall is all that an unattended page gets to see while only a call keeps
// it open: the conversation of the call and what the voice can ask about it.
// Name every field here. Whatever is added to a page later stays out.
func (p Page) DuringCall(c CallRef) Page {
	here := c.Conversation()
	out := Page{ChatID: p.ChatID, Mode: p.Mode, Capabilities: p.Capabilities, Messages: make([]Message, 0, len(p.Messages)), Memory: &MemorySnapshot{Notes: []Note{}}}
	for _, m := range p.Messages {
		m.Prompts, m.LoginCode = promptsDuringCall(m.Prompts, here), nil
		out.Messages = append(out.Messages, m)
	}
	if p.Prompts != nil {
		out.Prompts = &Prompts{Items: promptsDuringCall(p.Prompts.Items, here), Partial: p.Prompts.Partial}
	}
	if p.Workspace == nil {
		return out
	}
	w := &Workspace{Identity: p.Workspace.Identity, Version: p.Workspace.Version}
	for _, t := range p.Workspace.Topics {
		if t.ID == here {
			w.Topics = append(w.Topics, WorkTopic{ID: t.ID, Title: t.Title, Status: t.Status, Pinned: t.Pinned, Archived: t.Archived, Rev: t.Rev})
		}
	}
	for _, s := range p.Workspace.Schedules {
		if s.Topic == here {
			w.Schedules = append(w.Schedules, s)
		}
	}
	out.Workspace = w
	return out
}

// promptsDuringCall leaves out recipients, accounts and results of approvals.
func promptsDuringCall(list []Prompt, topic string) []Prompt {
	out := []Prompt{}
	for _, p := range list {
		if p.Topic != topic {
			continue
		}
		q := Prompt{ID: p.ID, Version: p.Version, Kind: p.Kind, State: p.State, Topic: p.Topic, Message: p.Message, Group: p.Group, Task: p.Task, Expires: p.Expires, Symbol: p.Symbol, Title: p.Title, Question: p.Question}
		if p.Question != nil {
			q.Result = p.Result // The voice hears what was answered.
		}
		out = append(out, q)
	}
	return out
}
