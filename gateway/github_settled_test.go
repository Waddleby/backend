package gateway

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Only the owner's own merge is settled. Whatever could be somebody else's
// action, or cannot be read, still reaches Pip.
func TestOwnMergeIsSettled(t *testing.T) {
	prior := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prior })
	const pull, merged = "https://api.github.com/repos/acme/site/", "2030-05-02T10:00:00Z"
	closed := func(by string) string {
		return fmt.Sprintf(`{"state":"closed","user":{"login":"owner"},"closed_by":{"login":%q},"closed_at":%q}`, by, merged)
	}
	pages := map[string]string{
		"issues/1": closed("owner"), "issues/2": closed("colleague"), "issues/3": `{"state":"open","user":{"login":"owner"},"closed_by":null}`,
		"issues/4": closed("owner"), "issues/5": closed("owner"), "issues/6": closed("owner"), "issues/8": closed("owner"),
		"issues/comments/5": `{"created_at":"2030-05-02T09:00:00Z"}`, "issues/comments/6": `{"created_at":"2030-05-02T10:00:30Z"}`,
	}
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		body, ok := pages[strings.TrimPrefix(r.URL.Path, "/repos/acme/site/")]
		status := 200
		if !ok {
			status = 404
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	row := func(n int, reason, updated, last string) string {
		if last == "" {
			last = fmt.Sprintf("pulls/%d", n)
		}
		return fmt.Sprintf(`{"id":"%d","reason":%q,"updated_at":%q,"subject":{"type":"PullRequest","title":"Fix","url":"%spulls/%d","latest_comment_url":"%s%s"}}`, n, reason, updated, pull, n, pull, last)
	}
	const soon = "2030-05-02T10:00:20Z"
	raw := "[" + strings.Join([]string{
		row(1, "author", soon, ""),
		row(2, "author", soon, ""),                   // merged by a colleague
		row(3, "author", soon, ""),                   // approved, or removed from the queue
		row(4, "author", "2030-05-02T12:00:00Z", ""), // something happened later
		row(5, "author", soon, "issues/comments/5"),  // a comment from before
		row(6, "author", soon, "issues/comments/6"),  // a comment right after
		row(7, "author", soon, ""),                   // unreadable
		row(8, "review_requested", soon, ""),         // addressed to the owner
	}, ",") + "]"
	target, rules := target{ID: "github_0123456789abcdef", Service: "github", Token: "t"}, policy{Automation: true, Poll: true}
	allow := rule{Mode: "allow"}
	allow.Name, allow.Read = "issue_read", true
	rules.Tools = []rule{allow}
	got := func(raw string) (ids string) {
		var rows []struct {
			ID      string `json:"id"`
			Settled bool   `json:"settled"`
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 8 {
			t.Fatal(err, raw)
		}
		for _, r := range rows {
			if r.Settled {
				ids += r.ID
			}
		}
		return ids
	}
	c := &Service{}
	if ids := got(c.markSettled(t.Context(), target, rules, raw)); ids != "15" {
		t.Errorf("settled %q, want 1 and 5", ids)
	}
	rules.Tools[0].Mode = "ask"
	if ids := got(c.markSettled(t.Context(), target, rules, raw)); ids != "" {
		t.Error("read a pull request without permission", ids)
	}
}
