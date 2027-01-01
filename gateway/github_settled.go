package gateway

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"sync"
	"time"

	"waddleby.local/waddleby/turn"
)

// settledWithin is how closely a notification follows the merge it reports.
const settledWithin = 2 * time.Minute

var githubPull = regexp.MustCompile(`^https://api\.github\.com(/repos/[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100})/(?:pulls|issues)/([1-9][0-9]{0,9})$`)

// markSettled adds "settled" to each notification that only reports that the
// owner merged or closed their own work. GitHub does not say so itself, and the
// same notification can mean an approval. Without a clear answer nothing is added.
func (c *Service) markSettled(ctx context.Context, t target, p policy, raw string) string {
	if rule, ok := permitted(t, p, turn.ToolQuery{Tool: "issue_read"}, true); !ok || rule.Mode != "allow" {
		return raw
	}
	var rows []map[string]jsontext.Value
	var items []struct {
		Reason  string    `json:"reason"`
		Updated time.Time `json:"updated_at"`
		Subject struct {
			URL  string `json:"url"`
			Last string `json:"latest_comment_url"`
		} `json:"subject"`
	}
	if json.Unmarshal([]byte(raw), &rows) != nil || json.Unmarshal([]byte(raw), &items) != nil || len(rows) > 50 {
		return raw
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	settled := make([]bool, len(items))
	var wg sync.WaitGroup
	for i, n := range items {
		m := githubPull.FindStringSubmatch(n.Subject.URL)
		// With this reason the owner opened it.
		if n.Reason != "author" || m == nil || rows[i] == nil {
			continue
		}
		wg.Go(func() {
			var it struct {
				State  string     `json:"state"`
				User   githubUser `json:"user"`
				Closer githubUser `json:"closed_by"`
				Closed time.Time  `json:"closed_at"`
			}
			if githubRead(ctx, t.Token, m[1]+"/issues/"+m[2], nil, &it) != nil || it.State != "closed" || it.User.Login == "" || it.Closer.Login != it.User.Login || n.Updated.Sub(it.Closed).Abs() > settledWithin {
				return
			}
			if n.Subject.Last != "" && n.Subject.Last != n.Subject.URL {
				// What came before the merge was there to read. What came after is news.
				var said struct {
					Created time.Time `json:"created_at"`
				}
				if last := githubComment.FindStringSubmatch(n.Subject.Last); last == nil || githubRead(ctx, t.Token, last[1], nil, &said) != nil || said.Created.IsZero() || said.Created.After(it.Closed) {
					return
				}
			}
			settled[i] = true
		})
	}
	wg.Wait()
	for i, ok := range settled {
		if ok {
			rows[i]["settled"] = jsontext.Value("true")
		}
	}
	data, err := json.Marshal(rows, json.Deterministic(true))
	if err != nil {
		return raw
	}
	return string(data)
}

var githubComment = regexp.MustCompile(`^https://api\.github\.com(/repos/[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}/(?:issues|pulls)/comments/[1-9][0-9]{0,19})$`)
