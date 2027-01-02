package gateway

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// verdict decides one approval. An expired one counts as refused.
func verdict(t *testing.T, c *Service, action, id string) (string, error) {
	t.Helper()
	out, err := c.Decide(t.Context(), []integration.PromptDecision{{ID: id, Action: action}})
	if err != nil {
		return "", err
	}
	if out[0].State == "expired" {
		return out[0].State, integration.ErrPromptChanged
	}
	return out[0].State, nil
}

func TestPromptDetails(t *testing.T) {
	c := &Service{Zone: "Europe/Zurich"}
	mail := func(body string) *review {
		v := &review{ID: chat.NewApprovalID(), State: "pending", topic: chat.NewApprovalID(), origin: chat.NewApprovalID(), Service: "gmail", Provider: "Gmail", Label: "Studio", EditField: "body", Expires: time.Now().Add(time.Minute)}
		v.Query = turn.ToolQuery{Account: "google_1.gmail", Tool: "send_message"}
		v.Query.Arguments, _ = encode(map[string]string{"to": "hotel@example.org", "subject": "Room", "body": body})
		v.Card = connector.ApprovalCard{Title: "Send email", Confirm: "Send email", Reject: "Don’t send", Effect: "This sends the email immediately."}
		v.Card.Add("From", "lea@studio.example")
		v.Card.Add("To", "hotel@example.org")
		v.Card.Add("Message", body)
		return v
	}
	v := mail("Is it free?")
	p, d := c.prompt(v), c.details(v)
	if p.Kind != "approval" || p.Title != "Send email" || p.Line != "To hotel@example.org" || p.Account != "Gmail · Studio" || p.Symbol != "mail" || p.Group != v.origin || p.Expires.IsZero() || p.Result != "" {
		t.Fatalf("%+v", p)
	}
	if d.Edit == nil || d.Edit.Value != "Is it free?" || len(d.Fields) != 2 || d.Fields[0].Value != "lea@studio.example" || d.Exact.Tool != "send_message" || d.Exact.Arguments != v.Query.Arguments || d.Approve.Label != "Send email" || d.Decline.Label != "Don’t send" {
		t.Fatalf("%+v", d)
	}
	// Text that reads differently than it is written cannot be edited, and the
	// owner sees every hidden character. Joiners that a script or an emoji needs stay.
	hidden := c.details(mail("pay \u202e001\U000e0041 می\u200cخواهم 👩\u200d💻"))
	if hidden.Edit != nil || len(hidden.Fields) != 3 || hidden.Fields[2].Value != `pay \u202e001\U000e0041`+" می\u200cخواهم 👩\u200d💻" || strings.ContainsRune(hidden.Exact.Arguments, 0x202e) || !strings.Contains(hidden.Exact.Arguments, `\u202e`) {
		t.Fatalf("%+v", hidden)
	}
	// What was not offered for editing is not accepted either.
	closed, plain := mail("pay \u202e001"), "pay 100"
	c.reviews = map[string]*review{closed.ID: closed}
	if _, err := c.Decide(t.Context(), []integration.PromptDecision{{ID: closed.ID, Action: "approve", Text: &plain}}); !errors.Is(err, integration.ErrPromptInvalid) || closed.State != "pending" {
		t.Fatal(closed.State, err)
	}
	v.Settled = time.Date(2031, 5, 3, 8, 31, 0, 0, time.UTC)
	for state, want := range map[string]string{
		"running": "Sending…", "completed": "Sent on 3 May at 10:31", "denied": "Not sent", "expired": "Expired on 3 May at 10:31. Nothing was sent.",
		"unconfirmed": "It may have been sent. Check Gmail before you ask again.",
	} {
		v.State = state
		if p := c.prompt(v); p.Result != want || !p.Expires.IsZero() || (state == "unconfirmed") != (len(p.Links) == 1) {
			t.Errorf("%s: %+v", state, p)
		}
	}
	// After a restart only the journal is left. It says the same.
	v.State, v.Card = "completed", v.remembered()
	if p := c.prompt(v); p.Result != "Sent on 3 May at 10:31" || p.Line != "To hotel@example.org" || len(v.Card.Fields) != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestDecideRefusals(t *testing.T) {
	c := &Service{}
	topic, origin := chat.NewApprovalID(), chat.NewApprovalID()
	item := func(origin string) *review {
		return &review{ID: chat.NewApprovalID(), State: "pending", topic: topic, origin: origin, Expires: time.Now().Add(time.Minute)}
	}
	a, b, other, alone := item(origin), item(origin), item(chat.NewApprovalID()), item("")
	c.reviews = map[string]*review{}
	for _, v := range []*review{a, b, other, alone} {
		c.reviews[v.ID] = v
	}
	yes := func(v *review) integration.PromptDecision {
		return integration.PromptDecision{ID: v.ID, Action: "approve"}
	}
	text := "change"
	for name, tc := range map[string]struct {
		all  []integration.PromptDecision
		want error
	}{
		"nothing":            {nil, integration.ErrPromptInvalid},
		"twice":              {[]integration.PromptDecision{yes(a), yes(a)}, integration.ErrPromptInvalid},
		"two groups":         {[]integration.PromptDecision{yes(a), yes(other)}, integration.ErrPromptInvalid},
		"without a group":    {[]integration.PromptDecision{yes(alone), yes(a)}, integration.ErrPromptInvalid},
		"an answer":          {[]integration.PromptDecision{{ID: a.ID, Action: "answer", Text: &text}}, integration.ErrPromptInvalid},
		"text without edit":  {[]integration.PromptDecision{{ID: a.ID, Action: "approve", Text: &text}}, integration.ErrPromptInvalid},
		"text with decline":  {[]integration.PromptDecision{{ID: a.ID, Action: "decline", Text: &text}}, integration.ErrPromptInvalid},
		"an unknown one":     {[]integration.PromptDecision{{ID: chat.NewApprovalID(), Action: "approve"}}, integration.ErrPromptChanged},
		"one of them is not": {[]integration.PromptDecision{yes(a), {ID: chat.NewApprovalID(), Action: "approve"}}, integration.ErrPromptChanged},
	} {
		if _, err := c.Decide(t.Context(), tc.all); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, v := range c.reviews {
		if v.State != "pending" {
			t.Fatal("a refusal decided something", v.State)
		}
	}
	if out, err := c.Decide(t.Context(), []integration.PromptDecision{{ID: a.ID, Action: "decline"}}); err != nil || out[0].State != "declined" || b.State != "pending" {
		t.Fatal(out, err)
	}
	if _, err := c.Prompt(chat.NewApprovalID()); !errors.Is(err, integration.ErrPromptGone) {
		t.Fatal(err)
	}
}

// The API process reaches the gateway over the bus. A refusal must arrive as
// one, because any other error means that something may have run.
func TestPromptsOverTheBus(t *testing.T) {
	c, _ := testServer(t)
	client := Client{Bus: localCall{bus.Control, c.ControlHandler()}}
	if items, err := client.Prompts(t.Context()); err != nil || items == nil || len(items) != 0 {
		t.Fatal("an empty list is not a missing one", items, err)
	}
	id := workAccount(t, c, "github", "add_issue_comment", func(p *policy) {
		p.Tools = []rule{{Mode: "ask", Name: "add_issue_comment"}}
	})
	v := &review{ID: chat.NewApprovalID(), State: "pending", topic: chat.NewApprovalID(), origin: chat.NewApprovalID(), rev: "one", Service: "github", Provider: "GitHub", Label: "Work", Expires: time.Now().Add(time.Minute),
		Query: turn.ToolQuery{Account: id, Tool: "add_issue_comment", Arguments: `{"issue":1}`}, Card: connector.ApprovalCard{Title: "Add issue comment", Confirm: "Approve once", Reject: "Don’t allow", Effect: "Run this tool once."}}
	c.reviews = map[string]*review{v.ID: v}
	items, err := client.Prompts(t.Context())
	if err != nil || len(items) != 1 || items[0].Details != nil || items[0].State != "pending" {
		t.Fatal(items, err)
	}
	p, err := client.Prompt(t.Context(), v.ID)
	if err != nil || p.Details == nil || p.Details.Exact.Arguments != `{"issue":1}` || p.Expires.IsZero() {
		t.Fatal(p, err)
	}
	if _, err := client.Prompt(t.Context(), chat.NewApprovalID()); !errors.Is(err, integration.ErrPromptGone) {
		t.Fatal(err)
	}
	no := []integration.PromptDecision{{ID: v.ID, Action: "decline"}}
	if _, err := client.Decide(t.Context(), append(no, no...)); !errors.Is(err, integration.ErrPromptInvalid) {
		t.Fatal(err)
	}
	if out, err := client.Decide(t.Context(), no); err != nil || out[0].State != "declined" || out[0].Result != "Not done" {
		t.Fatal(out, err)
	}
	if _, err := client.Decide(t.Context(), no); !errors.Is(err, integration.ErrPromptChanged) {
		t.Fatal(err)
	}
	if p, err = client.Prompt(t.Context(), v.ID); err != nil || p.Details != nil || p.State != "declined" {
		t.Fatal("a settled approval still shows its arguments", p, err)
	}
}
func workAccount(t *testing.T, c *Service, service, tool string, edit func(*policy)) string {
	t.Helper()
	id := service + "_0123456789abcdef"
	c.Providers[service] = true
	if err := os.MkdirAll(c.accountDir(service), 0700); err != nil {
		t.Fatal(err)
	}
	if err := settings.Save(c.accountDir(service), "config", settings.File{Entries: []settings.Entry{{ID: id, Name: "Work", GrantID: "work", Token: "secret-key"}}}); err != nil {
		t.Fatal(err)
	}
	target, _, err := c.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	p := policy{Binding: target.binding(), Rev: "one", Automation: true, Poll: true, Tools: []rule{{Mode: "allow", Name: tool, Read: true}}}
	if edit != nil {
		edit(&p)
	}
	if err := settings.Save(c.policyDir(), "permissions-"+id, p); err != nil {
		t.Fatal(err)
	}
	return id
}
