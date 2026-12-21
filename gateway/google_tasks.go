package gateway

import (
	"context"
	"encoding/json/v2"
	"net/url"
	"regexp"
	"strings"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

const tasksBase = "https://tasks.googleapis.com/tasks/v1/"

var taskVersion = regexp.MustCompile(`^(?:"[A-Za-z0-9_+/=-]+"|[A-Za-z0-9_+/=-]+)$`)

func validTaskArgs(a googleArgs) bool {
	if _, ok := a["etag"]; ok && !taskVersion.MatchString(a.str("etag")) {
		return false
	}
	if _, ok := a["dueDate"]; ok {
		if _, err := time.Parse(time.DateOnly, a.str("dueDate")); err != nil {
			return false
		}
	}
	return len(a.str("title")) <= 1024 && !strings.ContainsAny(a.str("title"), "\r\n")
}

func (g googleReader) tasks(ctx context.Context, tool string, a googleArgs) (string, error) {
	list := a.str("listId")
	if list == "" {
		list = "@default"
	}
	endpoint := tasksBase + "lists/" + list + "/tasks"
	item := endpoint + "/" + a.str("taskId")
	p := a.pagination("maxResults")
	const fields = "id,title,updated,status,due,etag"
	summary := url.Values{"fields": {fields}}
	switch tool {
	case "list_task_lists":
		p.Set("fields", "nextPageToken,items(id,title)")
		return g.json(ctx, "GET", tasksBase+"users/@me/lists", p, nil)
	case "list_tasks":
		p.Set("fields", "nextPageToken,items("+fields+")")
		p.Set("showCompleted", "false")
		p.Set("showHidden", "false")
		p.Set("showDeleted", "false")
		return g.json(ctx, "GET", endpoint, p, nil)
	case "get_task":
		return g.json(ctx, "GET", item, url.Values{"fields": {fields + ",notes"}}, nil)
	case "create_task":
		body := map[string]string{"title": a.str("title")}
		if d := a.str("dueDate"); d != "" {
			body["due"] = d + "T00:00:00.000Z"
		}
		if n := a.str("notes"); n != "" {
			body["notes"] = n
		}
		return g.json(ctx, "POST", endpoint, summary, body)
	case "complete_task", "reopen_task":
		g.ifMatch = a.str("etag")
		status := "completed"
		if tool == "reopen_task" {
			status = "needsAction"
		}
		return g.json(ctx, "PATCH", item, summary, map[string]string{"status": status})
	}
	return "", errDenied
}
func tasksApproval(tool string, read bool, card *connector.ApprovalCard, values connector.ApprovalFields) {
	if !read {
		card.Confirm = readable(tool)
	}
	list := values.Take("listId")
	if list == "" {
		list = "Default list"
	}
	card.Add("Task list", list)
	card.Add("Task", values.Take("title"))
	card.Add("Due date", values.Take("dueDate"))
	card.Add("Notes", values.Take("notes"))
	card.Add("Task ID", values.Take("taskId"))
	if values.Take("etag") != "" {
		card.Add("Version", "Only if unchanged")
	}
}

// Never let a model-supplied title describe a different task at approval.
func (c *Service) rememberTasks(topic string, p policy, q turn.ToolQuery, result string) {
	type task struct {
		ID    string `json:"id"`
		ETag  string `json:"etag"`
		Title string `json:"title"`
	}
	var list struct {
		Items []task `json:"items"`
	}
	var args struct {
		List string `json:"listId"`
	}
	if json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return
	}
	if q.Tool == "get_task" {
		var one task
		if json.Unmarshal([]byte(result), &one) != nil {
			return
		}
		list.Items = []task{one}
	} else if json.Unmarshal([]byte(result), &list) != nil {
		return
	}
	var items []eventContext
	for _, v := range list.Items {
		items = append(items, eventContext{ID: v.ID, ETag: v.ETag, Title: v.Title})
	}
	c.cachePreviews(q.Account, p.Rev, topic, "tasks/"+args.List, items)
}
