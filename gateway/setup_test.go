package gateway

import (
	"context"
	"io/fs"
	"strings"
	"sync/atomic"
	"testing"

	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
)

// The variables of before become entries, and a later change applies at once.
func TestSetupTakesOver(t *testing.T) {
	export := func(project string) string {
		return `{"web":{"client_id":"` + project + `.example","project_id":"` + project + `","client_secret":"hidden","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","redirect_uris":["https://console.example/oauth/google/callback"]}}`
	}
	t.Setenv("WADDLEBY_SLACK_CLIENT_ID", "1.1")
	t.Setenv("WADDLEBY_SLACK_CLIENT_SECRET", "hidden")
	// Without its address this must not turn into a use of OpenAI.
	t.Setenv("WADDLEBY_TRIAGE_MODEL", "small")
	t.Setenv("WADDLEBY_DECISIONS_API_KEY", "hidden")
	c := &Service{Root: t.TempDir(), Origin: "https://console.example"}
	secret := func(name string) (string, error) {
		if name == "google_oauth" {
			return export("private") + "\n" + export("work"), nil
		}
		return "", fs.ErrNotExist
	}
	if err := c.PrepareSetup(secret); err != nil {
		t.Fatal(err)
	}
	apps := c.providers()
	if len(apps.google) != 2 || apps.google[1].Name != "work" || len(apps.slack) != 1 || apps.decide != nil {
		t.Fatalf("%+v", apps)
	}
	groups, err := c.apps.files.Groups(t.Context())
	if err != nil || strings.Contains(setup.Encode(groups), "hidden") {
		t.Fatal("a secret went to the page", err)
	}
	var started atomic.Int32
	running := make(chan struct{}, 4)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.withProviders(ctx, func(ctx context.Context) {
			started.Add(1)
			running <- struct{}{}
			<-ctx.Done()
		})
	}()
	<-running
	slack := groups[1]
	add := func(id string) setup.Reply {
		groups, _ := c.apps.files.Groups(t.Context())
		return c.apps.files.Change(t.Context(), setup.Change{Group: "slack", Rev: groups[1].Rev, Action: "save", Values: settings.Values{"name": "Second " + id, "clientId": id, "clientSecret": "other"}})
	}
	if r := add("1.1"); r.Problem == "" || slack.ID != "slack" {
		t.Fatal("added the same app twice")
	}
	if r := add("2.2"); r != (setup.Reply{}) {
		t.Fatal(r)
	}
	<-running
	if app, ok := c.slackApp("2.2"); !ok || app.client.ClientSecret != "other" || started.Load() != 2 {
		t.Fatal("the new app needs a restart")
	}
	if fields := c.slackForm().Fields; fields[1].Key != "app" || len(fields[1].Options) != 2 {
		t.Fatal("no choice between two apps", fields)
	}
	cancel()
	<-done
}
