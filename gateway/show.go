package gateway

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/widget"
)

// read is one finished read. Args and Result are what the provider was asked
// and what it said, so every text in them is untrusted.
type read struct {
	Tool         string
	Args, Result jsontext.Value
	Now          time.Time // in the owner's zone
}

// ownHosts are the addresses of a service itself. A client names the host of
// every other link.
var ownHosts = map[string][]string{
	"calendar": {"calendar.google.com", "www.google.com", "meet.google.com"}, "tasks": {"tasks.google.com"}, "gmail": {"mail.google.com"}, "drive": {"drive.google.com", "docs.google.com"},
	"github": {"github.com"}, "linear": {"linear.app"}, "notion": {"www.notion.so", "app.notion.com"}, t3code.ID: {"github.com"},
}

// show separates what the owner can see from what the model reads. Only an
// interactive reply can show a card.
func (c *Service) show(ctx context.Context, scope turn.Scope, q turn.ToolQuery, text string) turn.ToolResult {
	out, result := turn.ToolResult{Text: text}, text
	if ctx.Err() != nil {
		return out
	}
	c.mu.Lock()
	// A read that needed approval arrives later, under the ID of its review.
	if v := c.reviews[q.Tool]; q.Action == "mcp_result" && v != nil && v.State == "completed" && v.topic == scope.Topic {
		q, result = v.Query, v.result
	}
	t, _, err := c.lookup(q.Account)
	c.mu.Unlock()
	if err != nil || q.Action != "call_mcp_tool" {
		return out
	}
	shown := c.views(t, scope, q, result)
	if result == text {
		return shown
	}
	out.Views = shown.Views
	var reply map[string]string
	if json.Unmarshal([]byte(text), &reply) == nil && reply["result"] == result && shown.Text != result {
		reply["result"] = shown.Text
		if short, err := encode(reply); err == nil {
			out.Text = short
		}
	}
	return out
}

func (c *Service) views(t target, scope turn.Scope, q turn.ToolQuery, text string) turn.ToolResult {
	out := turn.ToolResult{Text: text}
	add := func(ref string, w *widget.Widget) {
		if scope.Scheduled || scope.ReadOnly || scope.Topic == "" || w == nil {
			return
		}
		// Neither a provider nor its adapter says whose data this is.
		w.Key = t.ID + "/" + w.Key
		for i := range w.Links {
			t.own(&w.Links[i])
		}
		for _, b := range w.Blocks {
			if list, ok := b.(*widget.List); ok {
				for i := range list.Items {
					if link := list.Items[i].Link; link != nil {
						t.own(link)
					}
				}
			}
		}
		if err := w.Clean(); err == nil {
			out.Views = append(out.Views, turn.View{Ref: ref, Widget: w})
		} else {
			c.Metrics.Count("widget", "invalid")
		}
	}
	switch {
	case daily.Known(t.Service):
		var r daily.Result
		if json.Unmarshal([]byte(text), &r) != nil || r.Card == nil {
			return out
		}
		card := r.Card
		card.Source = &widget.Source{Name: r.Source}
		r.Card = nil
		short, err := encode(r)
		if err != nil {
			return out
		}
		out.Text = short
		add("", card)
	case t.Service == t3code.ID:
		var r codingReply
		if json.Unmarshal([]byte(text), &r) != nil {
			return out
		}
		for i, thread := range r.Threads {
			if thread.Valid() {
				w := thread.Widget()
				w.Key = thread.ID
				add(thread.ID, w)
			}
			// The model needs neither to talk about a thread.
			r.Threads[i].Account, r.Threads[i].Environment = "", ""
		}
		if len(r.Threads) > 0 {
			if hidden, err := encode(r); err == nil {
				out.Text = hidden
			}
		}
	case readWidgets[t.Service] != nil:
		now := time.Now()
		w := readWidgets[t.Service](read{q.Tool, jsontext.Value(q.Arguments), jsontext.Value(text), now.In(c.zone())})
		if w != nil {
			w.Source = &widget.Source{Name: settings.Definition(t.Service).Name, Account: t.Name, Checked: &now}
			add("", w)
		}
	}
	return out
}

func (c *Service) zone() *time.Location {
	zone, err := time.LoadLocation(c.Zone)
	if err != nil || c.Zone == "" {
		return time.UTC
	}
	return zone
}

func (t target) own(link *widget.Link) {
	link.Own = false
	if u, err := url.Parse(link.URL); link.Kind == "web" && err == nil {
		link.Own = slices.Contains(ownHosts[t.Service], strings.ToLower(u.Hostname()))
	}
}
