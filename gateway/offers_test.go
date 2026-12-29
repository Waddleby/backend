package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// The ID of a new account must lead back to its service. The tools that a
// conversation used, the progress text and the counter depend on it.
func TestServiceOfNewAccounts(t *testing.T) {
	for _, service := range []string{"gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides", "github", "linear", "notion", "homeassistant", "slack", "discord", "t3code", "mcp", "weather", "holidays", "maps", "sbb", "feeds"} {
		var f settings.File
		e := settings.Entry{Name: "example", Token: "secret", URL: "https://example.org/mcp", Values: map[string]any{}, Credentials: map[string]string{}}
		switch service {
		case "weather", "maps":
			e.Values["point"] = "47.0, 8.0"
		case "holidays":
			e.Values["region"] = "CH"
		case "feeds":
			e.Values["feed"] = "https://example.org/a.xml"
		case "discord":
			e = settings.Entry{Name: "Example", Values: map[string]any{"acknowledge": true}}
		case "mcp":
			e.Tools, e.Values, e.Credentials = []string{"search"}, nil, nil
		case "t3code":
			e.URL, e.Credentials["environment"] = "https://example.org", "home"
		}
		if err := f.Edit(service, e, false); err != nil {
			t.Fatal(service, err)
		}
		id := f.Entries[0].ID
		if googleService(service) {
			id = googleTarget(service, f.Entries[0]).ID
		}
		if got := agenttools.Service(id); got != service {
			t.Errorf("%s belongs to %q", id, got)
		}
		if got := turn.ActivityOf("call_mcp_tool", id, "list"); (got == turn.ReadsApp) != (service == "mcp") {
			t.Errorf("%s is shown as %q", id, got)
		}
	}
}

// Linear's own definition is far over the limit. It must still arrive with
// every argument, and a definition that cannot fit must not cost the others.
func TestLongDefinitions(t *testing.T) {
	var linear struct {
		Name, Description string
		Schema            jsontext.Value
	}
	data, err := os.ReadFile("testdata/linear_list_issues.json")
	if err == nil {
		err = json.Unmarshal(data, &linear, json.MatchCaseInsensitiveNames(true))
	}
	if err != nil {
		t.Fatal(err)
	}
	choices, _ := json.Marshal(map[string]any{"type": "object", "properties": map[string]any{"one": map[string]any{"enum": strings.Split(strings.Repeat("choice ", 4000), " ")}}})
	c, _ := testServer(t)
	connectServers(t, c, "https://hidden.invalid/mcp", []string{"huge", linear.Name}, "mcp_0123456789abcdef", "mcp_fedcba9876543210")
	targets, err := c.targets()
	if err != nil || len(targets) != 2 {
		t.Fatal("missing accounts", err)
	}
	for _, target := range targets {
		p := policy{Binding: target.binding(), Rev: "r1", Tools: []rule{{Name: "huge", Schema: choices, Mode: "ask"}, {Name: linear.Name, Description: linear.Description, Schema: linear.Schema, Mode: "ask"}}}
		if err := settings.Save(c.policyDir(), "permissions-"+target.ID, p); err != nil {
			t.Fatal(err)
		}
	}
	used := []string{"mcp_0123456789abcdef.huge", "mcp_0123456789abcdef.ListIssues"}
	query, _ := json.Marshal(turn.OfferQuery{Likely: []string{"linear.ListIssues"}, Used: used})
	raw, err := c.Invoke(t.Context(), turn.Scope{Topic: "topic", Origin: "origin"}, turn.ToolQuery{Action: turn.OfferTools, Arguments: string(query)})
	var out turn.Offers
	if err == nil {
		err = json.Unmarshal([]byte(raw), &out)
	}
	if err != nil || len(out.Core) != 0 || len(out.Recent) != 1 || !out.Recent[0].Shortened || len(out.Recent[0].Accounts) != 1 || out.Recent[0].Key() != used[1] {
		t.Fatal(raw, err)
	}
	var args struct {
		Properties map[string]struct {
			OneOf []struct {
				Properties struct{ Type struct{ Const string } }
			}
		}
		Required []string
	}
	if err := json.Unmarshal(out.Recent[0].Arguments, &args, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if len(args.Properties) != 8 || len(args.Properties["view"].OneOf) != 10 || args.Properties["view"].OneOf[4].Properties.Type.Const != "Project" || !slices.Equal(args.Required, []string{"view"}) {
		t.Fatal(string(out.Recent[0].Arguments))
	}
}
