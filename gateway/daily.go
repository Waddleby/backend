package gateway

import (
	"context"
	"encoding/json/v2"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

var dailyTools = func() map[string][]toolSpec {
	catalog := map[string][]toolSpec{}
	for id, adapter := range daily.Adapters {
		for _, op := range adapter.Tools {
			catalog[id] = append(catalog[id], toolSpec{op.Name, "allow", op.Description, op.Fields})
		}
	}
	return catalog
}()

func (c *Service) dailyRead(ctx context.Context, t target, p policy, q turn.ToolQuery, scheduled bool) (daily.Result, error) {
	var args map[string]string
	if json.Unmarshal([]byte(q.Arguments), &args) != nil || args == nil {
		return daily.Result{}, turn.GatewayFailure("arguments")
	}
	zone, e := time.LoadLocation(c.Zone)
	if e != nil || c.Zone == "" {
		zone = time.UTC
	}
	if !c.current(t, p.Rev) {
		return daily.Result{}, errDenied
	}
	r := daily.Request{Watch: t.Entry.Watch, Tool: q.Tool, Args: args, Values: t.Entry.Values, Secrets: t.Entry.Credentials, Now: time.Now().In(zone), Name: t.Name, Apple: c.providers().apple}
	result, err := daily.Adapters[t.Service].Execute(ctx, r)
	if err == daily.ErrInvalid {
		return daily.Result{}, turn.GatewayFailure("arguments")
	}
	if err != nil {
		return daily.Result{}, err
	}
	// Only a reply can show a card.
	if scheduled {
		result.Card = nil
	}
	if t.Service == "sbb" && (q.Tool == "list_tickets" || q.Tool == "check_journeys" && scheduled) {
		if allowed, ok := permitted(t, p, turn.ToolQuery{Tool: "list_tickets"}, scheduled); ok && (allowed.Mode == "allow" || q.Tool == "list_tickets") {
			tickets := slices.Clone(t.Entry.Tickets)
			if id, _ := t.Entry.Values["gmail"].(string); id != "" {
				received, e := c.sbbReceipts(ctx, t, p, id, scheduled)
				if e != nil {
					// A disconnected mailbox must not silence train changes.
					if !scheduled && len(tickets) == 0 {
						return daily.Result{}, e
					}
					result.Source += " · Mail receipts unavailable"
					received = nil
				}
				tickets = append(tickets, received...)
			}
			seen := map[string]bool{}
			for _, ticket := range tickets {
				if len(result.Tickets) >= 64 {
					break
				}
				summary := ticket.Summary()
				id := digest(summary)
				if seen[id] {
					continue
				}
				seen[id] = true
				result.Tickets = append(result.Tickets, ticket)
				result.Facts = append(result.Facts, daily.Fact{Key: "ticket:" + id, Text: summary, Signal: id})
			}
		}
	}
	if !c.current(t, p.Rev) {
		return daily.Result{}, errDenied
	}
	return result, nil
}

// A fast train watch should not refetch ten full receipts every minute.
// Cache one short-lived projection, never raw messages or access tokens.
type receiptSnapshot struct {
	key     string
	until   time.Time
	tickets []daily.Ticket
}

// The profile pins a particular Gmail grant. Changing the mailbox, its
// permissions or SBB permissions invalidates a pending read.
func (c *Service) sbbReceipts(ctx context.Context, t target, p policy, id string, scheduled bool) ([]daily.Ticket, error) {
	c.mu.Lock()
	inbox, grant, err := c.lookup(id)
	c.mu.Unlock()
	if err != nil || inbox.Service != "gmail" || inbox.Entry.GrantID == "" || inbox.Entry.GrantID != t.Entry.Credentials["mailGrant"] {
		return nil, errDenied
	}
	for _, tool := range []string{"search_threads", "get_message"} {
		r, ok := permitted(inbox, grant, turn.ToolQuery{Tool: tool}, scheduled)
		if !ok || r.Mode != "allow" {
			return nil, errDenied
		}
	}
	key := digest(id + "|" + inbox.Entry.GrantID + "|" + grant.Rev + "|" + t.ID + "|" + p.Rev)
	if scheduled {
		c.mu.Lock()
		previous := c.receipts
		c.mu.Unlock()
		if previous.key == key && time.Now().Before(previous.until) && c.current(inbox, grant.Rev) {
			return previous.tickets, nil
		}
	}
	token, err := c.accountToken(ctx, inbox)
	if err != nil {
		return nil, err
	}
	g := googleReader{token: token, current: func() bool { return ctx.Err() == nil && c.current(inbox, grant.Rev) && c.current(t, p.Rev) }}
	var list struct {
		Messages []gmailRef `json:"messages"`
	}
	params := url.Values{"maxResults": {"10"}, "fields": {"messages(id)"}, "q": {`newer_than:90d from:sbb.ch {subject:"EasyRide Kaufquittung" subject:"Ihr Online-Kauf bei der SBB" subject:"Your online purchase" subject:"Votre achat en ligne" subject:"Il vostro acquisto online"}`}}
	if err = g.get(ctx, "messages", params, &list); err != nil {
		return nil, err
	}
	var tickets []daily.Ticket
	for _, m := range list.Messages {
		if !gmailMessageID.MatchString(m.ID) {
			return nil, errDenied
		}
		var msg apiMail
		if err = g.get(ctx, "messages/"+m.ID, url.Values{"format": {"full"}, "fields": {"id,labelIds,payload(mimeType,headers,body,parts)"}}, &msg); err != nil {
			return nil, err
		}
		a, e := mail.ParseAddress(msg.envelope(false)["from"])
		if e != nil || msg.ID != m.ID || slices.Contains(msg.Labels, "DRAFT") || slices.Contains(msg.Labels, "TRASH") || slices.Contains(msg.Labels, "SPAM") {
			continue
		}
		_, domain, _ := strings.Cut(strings.ToLower(a.Address), "@")
		if domain != "sbb.ch" && !strings.HasSuffix(domain, ".sbb.ch") {
			continue
		}
		tickets = append(tickets, daily.ParseTickets(msg.Payload.text())...)
	}
	if !g.current() {
		return nil, errDenied
	}
	if scheduled {
		c.mu.Lock()
		c.receipts = receiptSnapshot{key, time.Now().Add(15 * time.Minute), tickets}
		c.mu.Unlock()
	}
	return tickets, nil
}

func isDailyRead(service string, tool mcpclient.Tool) bool {
	return slices.ContainsFunc(dailyTools[service], func(s toolSpec) bool { return s.name == tool.Name })
}
