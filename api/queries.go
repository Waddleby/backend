package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"waddleby.local/waddleby/chat"
)

// Both transports use the same operation and store call after decoding their
// wire format. Path IDs cannot be overridden by query parameters.
var readRoutes = map[string]string{
	"chat.history":      "",
	"plan.today":        "/today",
	"investigation.get": "/investigations/{id}",
	"trace.get":         "/trace/{id}",
	"sources.list":      "/sources/{id}",
	"document.get":      "/documents/{id}",
	"work.get":          "/work/{id}",
	"records.list":      "/records",
	"prompt.get":        "/prompts/{id}",
	"lab.review":        "/lab",
	"usage.summary":     "/usage",
	"apps.list":         "/apps",
	"activity.list":     "/activity",
}

var errWindow = errors.New("invalid read parameters")

type readQuery map[string]string

func httpQuery(r *http.Request) (readQuery, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errWindow
	}
	q := readQuery{}
	if id := r.PathValue("id"); id != "" {
		q["id"] = id
	}
	for k, v := range values {
		if _, exists := q[k]; exists || len(v) != 1 {
			return nil, errWindow
		}
		q[k] = v[0]
	}
	return q, nil
}

func socketQuery(req socketRequest) (readQuery, error) {
	var values map[string]jsontext.Value
	if json.Unmarshal(req.Params, &values) != nil || values == nil {
		return nil, errWindow
	}
	q := readQuery{}
	for k, v := range values {
		if k == "rev" || k == "days" || req.Method == "chat.history" && k != "scope" && k != "workspaceTag" {
			if v.Kind() != '0' {
				return nil, errWindow
			}
			q[k] = string(v)
			continue
		}
		var text string
		if v.Kind() != '"' || json.Unmarshal(v, &text) != nil {
			return nil, errWindow
		}
		q[k] = text
	}
	return q, nil
}

func (q readQuery) only(keys ...string) bool {
	for k, v := range q {
		if v == "" || !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}

func (s *Server) readPage(ctx context.Context, method string, q readQuery) (chat.Page, error) {
	switch method {
	case "chat.history":
		window, ok := q.window()
		if ok {
			page, err := s.historyWithPrompts(ctx, window)
			if call, only := onlyCall(ctx); only && err == nil {
				page = page.DuringCall(call)
			}
			return page, err
		}
	case "trace.get", "investigation.get", "sources.list", "document.get", "work.get", "prompt.get":
		id := q["id"]
		if !chat.ValidID(id) {
			break
		}
		if method == "document.get" {
			if !q.only("id", "rev") {
				break
			}
			var rev int64
			if value, ok := q["rev"]; ok {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil || n < 1 {
					break
				}
				rev = n
			}
			return s.store.DocumentAt(ctx, id, rev)
		}
		if len(q) != 1 {
			break
		}
		switch method {
		case "work.get":
			return s.store.WorkDetail(ctx, id)
		case "prompt.get":
			return s.store.Prompt(ctx, id)
		case "trace.get":
			return s.store.Trace(ctx, id)
		case "investigation.get":
			// Private reviews are gone. An older app may still ask for one.
			return chat.Page{}, chat.ErrWorkChanged
		default:
			return s.store.Sources(ctx, id)
		}
	case "records.list":
		if q.only("view", "topicId", "id", "after") {
			return s.store.Records(ctx, chat.RecordQuery{View: q["view"], Topic: q["topicId"], ID: q["id"], After: q["after"]})
		}
	case "lab.review", "usage.summary":
		days, err := strconv.Atoi(q["days"])
		if err != nil || days != 1 && days != 7 && days != 30 {
			break
		}
		if method == "lab.review" && q.only("days", "before") && (q["before"] == "" || chat.ValidID(q["before"])) {
			return s.store.DecisionLab(ctx, days, q["before"])
		}
		if method == "usage.summary" && q.only("days") {
			return s.store.Usage(ctx, days)
		}
	case "apps.list", "activity.list", "plan.today":
		if len(q) != 0 {
			break
		}
		switch method {
		case "apps.list":
			return s.store.Apps(ctx)
		case "plan.today":
			return s.store.Today(ctx)
		default:
			return s.store.Activity(ctx)
		}
	}
	return chat.Page{}, errWindow
}

func (q readQuery) window() (chat.Window, bool) {
	w := chat.Window{Limit: 50, Cursor: math.MaxInt64}
	_, before := q["before"]
	_, after := q["after"]
	if before && after {
		return chat.Window{}, false
	}
	for k, v := range q {
		if k == "scope" {
			if !chat.ValidID(v) {
				return chat.Window{}, false
			}
			w.Scope = v
			continue
		}
		if k == "workspaceTag" {
			if v == "" || len(v) > 64 {
				return chat.Window{}, false
			}
			w.WorkspaceTag = v
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return chat.Window{}, false
		}
		switch k {
		case "workspace":
			if n != 1 {
				return chat.Window{}, false
			}
		case "limit":
			if n < 1 || n > 100 {
				return chat.Window{}, false
			}
			w.Limit = int(n)
		case "before", "after":
			w.Cursor = n
			w.Forward = k == "after"
		default:
			return chat.Window{}, false
		}
	}
	return w, true
}
