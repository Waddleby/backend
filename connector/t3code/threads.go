package t3code

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/agenttools"
)

// ProjectLimit bounds the picker and a selection.
const ProjectLimit = 200

// ValidID accepts the opaque IDs of threads, projects and requests.
func ValidID(id string) bool {
	return id != "" && len(id) <= 200 && !strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune(`/\"<>?#`, r) })
}

type pull struct {
	Number int     `json:"number"`
	URL    string  `json:"url"`
	State  *string `json:"state"`
}

// Row is one thread of a list or the head of a page.
type Row struct {
	ID         string    `json:"threadId"`
	Project    string    `json:"projectId"`
	Title      string    `json:"title"`
	Status     string    `json:"status"`
	Run        string    `json:"latestRunId"`
	Model      string    `json:"model"`
	Waiting    bool      `json:"waitingForInput"`
	Blocked    bool      `json:"blockedOnThreadWait"`
	Background []any     `json:"pendingBackgroundTasks"`
	Pulls      []pull    `json:"pullRequests"`
	Parent     string    `json:"parentThreadId"`
	Relation   string    `json:"relationshipToParent"`
	Updated    time.Time `json:"updatedAt"`
	// Only a page has these.
	Pending   int      `json:"pendingRequestCount"`
	Questions []string `json:"pendingQuestionRequestIds"`
}

// Subagent threads report to their parent and are not the owner's concern.
func (r Row) Subagent() bool { return r.Relation == "subagent" }

// Changed is equal for two rows of one thread that need no second look.
func (r Row) Changed(old Row) bool {
	return r.Status != old.Status || r.Run != old.Run || r.Waiting != old.Waiting || r.Title != old.Title || len(r.Pulls) != len(old.Pulls) || !r.Updated.Equal(old.Updated)
}

// Threads lists the newest threads of one project.
func (c *Client) Threads(ctx context.Context, project string, limit int) ([]Row, error) {
	var page struct {
		Threads []Row `json:"threads"`
	}
	if err := c.tool(ctx, "t3_thread_list", map[string]any{"projectId": project, "limit": limit}, &page); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(page.Threads, func(r Row) bool { return !ValidID(r.ID) || r.Project != project || r.Subagent() }), nil
}

type Run struct {
	ID        string     `json:"runId"`
	Status    string     `json:"status"`
	Requested time.Time  `json:"requestedAt"`
	Started   *time.Time `json:"startedAt"`
	Completed *time.Time `json:"completedAt"`
}

type Message struct {
	Position int       `json:"position"`
	From     string    `json:"from"`
	Text     string    `json:"text"`
	More     bool      `json:"cut,omitzero"`
	At       time.Time `json:"at"`
}

type Page struct {
	Row
	Runs     []Run
	Messages []Message
	Earlier  *int
}

// Read returns the newest messages, or those before a position. It never asks
// for the activity view, which holds commands, their output and file changes.
func (c *Client) Read(ctx context.Context, thread string, before, messages, chars int) (Page, error) {
	args := map[string]any{"threadId": thread, "view": "messages", "limit": messages, "runLimit": 1, "maxCharsPerItem": chars}
	if before > 0 {
		args["beforePosition"] = before
	}
	var reply struct {
		Thread Row   `json:"thread"`
		Runs   []Run `json:"recentRuns"`
		Items  []struct {
			Position int       `json:"position"`
			Type     string    `json:"type"`
			Text     string    `json:"text"`
			Cut      bool      `json:"textTruncated"`
			Updated  time.Time `json:"updatedAt"`
		} `json:"items"`
		Earlier *int `json:"earlierPosition"`
	}
	if err := c.tool(ctx, "t3_thread_read", args, &reply); err != nil {
		return Page{}, err
	}
	if reply.Thread.ID != thread {
		return Page{}, ErrRequest
	}
	page := Page{Row: reply.Thread, Runs: reply.Runs, Earlier: reply.Earlier}
	page.Waiting = page.Pending > 0
	for _, item := range reply.Items {
		from := map[string]string{"user_message": "owner", "assistant_message": "agent"}[item.Type]
		if from == "" || strings.TrimSpace(item.Text) == "" {
			continue
		}
		page.Messages = append(page.Messages, Message{item.Position, from, item.Text, item.Cut, item.Updated})
	}
	return page, nil
}

// Said is the agent's latest message.
func (p Page) Said() string {
	for _, m := range slices.Backward(p.Messages) {
		if m.From == "agent" {
			return m.Text
		}
	}
	return ""
}

// Questions reads one question request. It can be gone by now.
func (c *Client) Questions(ctx context.Context, thread, request string) ([]agenttools.CodingQuestion, error) {
	var reply struct {
		Questions []struct {
			Header   string `json:"header"`
			Question string `json:"question"`
			Many     bool   `json:"multiSelect"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := c.tool(ctx, "t3_pending_request", map[string]any{"action": "read", "threadId": thread, "requestId": request}, &reply); err != nil {
		return nil, err
	}
	var out []agenttools.CodingQuestion
	for _, q := range reply.Questions[:min(8, len(reply.Questions))] {
		item := agenttools.CodingQuestion{Header: line(q.Header, 120), Prompt: text(q.Question, 2000), Many: q.Many}
		for _, o := range q.Options[:min(12, len(q.Options))] {
			if name := line(o.Label, 200); name != "" {
				item.Options = append(item.Options, agenttools.CodingOption{Label: name, Detail: text(o.Description, 600)})
			}
		}
		if item.Prompt == "" {
			item.Prompt = item.Header
		}
		if item.Valid() {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil, ErrRequest
	}
	return out, nil
}

// State reduces a run to what the owner needs to know.
func (r Row) State() string {
	switch {
	case r.Waiting && len(r.Questions) > 0:
		return "question"
	case r.Waiting:
		return "approval"
	case r.Blocked || len(r.Background) > 0:
		return "working"
	}
	switch r.Status {
	case "preparing", "queued", "starting", "running", "waiting":
		return "working"
	case "completed":
		return "finished"
	case "failed":
		return "failed"
	case "interrupted", "cancelled":
		return "stopped"
	}
	return "idle"
}

// Card describes a thread for the owner. runs and said come from a page and
// can be missing.
func (r Row) Card(account, environment, project string, runs []Run, said string) agenttools.CodingThread {
	t := agenttools.CodingThread{Account: account, Environment: environment, ID: r.ID, Title: line(r.Title, 200), Project: line(project, 100),
		State: r.State(), Model: modelName(r.Model), Said: line(said, 400)}
	if t.Title == "" {
		t.Title = "Untitled thread"
	}
	if len(runs) > 0 && runs[0].ID == r.Run {
		since := runs[0].Requested
		if runs[0].Started != nil {
			since = *runs[0].Started
		}
		if !since.IsZero() {
			since = since.UTC().Truncate(time.Second)
			t.Since = &since
		}
		if done := runs[0].Completed; done != nil && !t.Active() {
			until := done.UTC().Truncate(time.Second)
			t.Until = &until
		}
	}
	for _, p := range r.Pulls {
		u, err := url.Parse(p.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || p.Number < 1 || len(p.URL) > 500 {
			continue
		}
		t.PullRequest = &agenttools.CodingPatch{Number: p.Number, URL: p.URL}
		if p.State != nil {
			t.PullRequest.State = line(*p.State, 20)
		}
		break
	}
	return t
}

// Direction marks can make a text read differently from what it says.
func hidden(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) && r != '\u200d'
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}

// line is one line of plain text.
func line(s string, n int) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	return clip(strings.TrimSpace(strings.Map(func(r rune) rune {
		if hidden(r) {
			return -1
		}
		return r
	}, s)), n)
}

func text(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r != '\n' && hidden(r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\t", " "))
	return clip(strings.TrimSpace(s), n)
}

// Text prepares agent output for a model or a stored event.
func Text(s string, n int) string { return text(s, n) }

// modelName turns the ID of a well-known model into its name and leaves any
// other as it is.
func modelName(id string) string {
	id = line(id, 80)
	name, _, _ := strings.Cut(id, "[")
	if version, ok := strings.CutPrefix(name, "gpt-"); ok {
		return "GPT-" + version
	}
	parts := strings.Split(name, "-")
	if len(parts) < 3 || parts[0] != "claude" {
		return id
	}
	var words, version []string
	for _, p := range parts {
		switch {
		case p == "" || len(p) > 4 && p[0] >= '0' && p[0] <= '9': // a release date
		case p[0] >= '0' && p[0] <= '9':
			version = append(version, p)
		default:
			words = append(words, strings.ToUpper(p[:1])+p[1:])
		}
	}
	return strings.Join(append(words, strings.Join(version, ".")), " ")
}
