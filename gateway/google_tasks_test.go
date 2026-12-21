package gateway

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"waddleby.local/waddleby/settings"
)

func TestTasks(t *testing.T) {
	if !settings.Definition("tasks").Valid() || productScopes("tasks", settings.Entry{})[0] != scopePrefix+"tasks.readonly" {
		t.Fatal("wrong default")
	}
	for _, raw := range []string{`{"listId":"../other"}`, `{"listId":"%2f"}`} {
		if _, err := parseGoogle("tasks", "list_tasks", raw); err == nil {
			t.Fatal("unsafe list")
		}
	}
	for _, raw := range []string{`{"taskId":"t","etag":"*"}`, `{"taskId":"t"}`} {
		if _, err := parseGoogle("tasks", "complete_task", raw); err == nil {
			t.Fatal("unbound write")
		}
	}
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	calls := 0
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "tasks.googleapis.com" || !strings.HasPrefix(r.URL.Path, "/tasks/v1/lists/@default/tasks") {
			t.Fatal("wrong path")
		}
		if calls == 1 && (r.Method != "GET" || r.URL.Query().Get("showCompleted") != "false" || strings.Contains(r.URL.Query().Get("fields"), "notes")) {
			t.Fatal("wrong list")
		}
		if calls == 2 && (r.Method != "PATCH" || r.Header.Get("If-Match") != "v1" || !strings.HasSuffix(r.URL.Path, "/t")) {
			t.Fatal("unconditional write")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	g := googleReader{token: "fake", current: func() bool { return true }}
	if _, err := g.google(t.Context(), "tasks", "list_tasks", "{}", "UTC"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.google(t.Context(), "tasks", "complete_task", `{"taskId":"t","etag":"v1"}`, "UTC"); err != nil || calls != 2 {
		t.Fatal(err)
	}
}
