// Package api serves the same authenticated chat contract over HTTP and WebSocket.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/turn"
)

const MaxBody = 16 * 1024

type Server struct {
	Metrics    *telemetry.Metrics
	WebSession func(string, bool) bool
	Device     func(string) <-chan struct{}
	voiceKey   func() string
	voices     voiceVault
	store      *chat.Store
	sockets    sync.RWMutex
	closing    chan struct{}
	preview    preview
}

func New(store *chat.Store) *Server                         { return &Server{store: store, closing: make(chan struct{})} }
func (s *Server) Preview(id, text string, phase turn.Phase) { s.preview.update(id, text, phase) }

func statusFor(err error) (int, string) {
	switch {
	case errors.Is(err, chat.ErrChanged):
		return 412, "chat_changed"
	case errors.Is(err, chat.ErrConflict):
		return 409, "command_conflict"
	case errors.Is(err, chat.ErrWorkInvalid):
		return 422, "invalid_work"
	case errors.Is(err, chat.ErrWorkChanged):
		return 409, "work_changed"
	case errors.Is(err, chat.ErrWorkBusy):
		return 409, "work_busy"
	case errors.Is(err, chat.ErrMemoryInvalid):
		return 422, "invalid_memory"
	case errors.Is(err, chat.ErrMemoryFull):
		return 422, "memory_full"
	case errors.Is(err, chat.ErrMemoryDuplicate):
		return 409, "memory_duplicate"
	case errors.Is(err, chat.ErrMemoryStale):
		return 409, "memory_changed"
	default:
		return 503, "chat_unavailable"
	}
}

type revocationKey struct{}

func (s *Server) Handler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	routes := http.NewServeMux()
	routes.HandleFunc("POST /v1/chat/calls", func(w http.ResponseWriter, r *http.Request) {
		body, ok := readLimited(w, r, "invalid_call", 1<<20)
		if !ok {
			return
		}
		var record chat.CallRecord
		if json.Unmarshal(body, &record, json.RejectUnknownMembers(true)) != nil || record.Turns == nil {
			problem(w, 422, "invalid_call")
			return
		}
		if err := s.store.SaveCall(r.Context(), record); err != nil {
			status, reason := statusFor(err)
			problem(w, status, reason)
			return
		}
		_ = json.MarshalWrite(w, map[string]string{"id": record.ID})
	})
	routes.HandleFunc("GET /v1/chat/calls/{id}", func(w http.ResponseWriter, r *http.Request) {
		record, err := s.store.Call(r.Context(), r.PathValue("id"))
		if err != nil {
			status, reason := statusFor(err)
			problem(w, status, reason)
			return
		}
		_ = json.MarshalWrite(w, record)
	})
	routes.HandleFunc("GET /v1/chat/voice", s.voiceStatus)
	routes.HandleFunc("POST /v1/chat/voice/settings", s.editVoice)
	routes.HandleFunc("POST /v1/chat/voice/preview", s.previewVoice)
	routes.HandleFunc("POST /v1/chat/voice", s.startVoice)

	routes.HandleFunc("GET /v1/chat/socket", s.events)
	routes.HandleFunc("GET /v1/chat", s.history)
	routes.HandleFunc("GET /v1/chat/today", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Today(ctx)
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/investigations/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.ReviewParts(ctx, r.PathValue("id"))
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/trace/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Trace(ctx, r.PathValue("id"))
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/sources/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Sources(ctx, r.PathValue("id"))
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/documents/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		var rev int64
		if r.URL.RawQuery != "" {
			var err error
			rev, err = strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
			if err != nil || rev < 1 {
				problem(w, 400, "invalid_window")
				return
			}
		}
		page, err := s.store.DocumentAt(ctx, r.PathValue("id"), rev)
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/records", func(w http.ResponseWriter, r *http.Request) {
		v, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			problem(w, 400, "invalid_window")
			return
		}
		for k, x := range v {
			if len(x) != 1 || k != "view" && k != "topicId" && k != "id" && k != "after" {
				problem(w, 400, "invalid_window")
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Records(ctx, chat.RecordQuery{View: v.Get("view"), Topic: v.Get("topicId"), ID: v.Get("id"), After: v.Get("after")})
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/decisions", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		before := q.Get("before")
		if r.URL.RawQuery != "" && (len(q) != 1 || len(q["before"]) != 1 || !chat.ValidID(before)) {
			problem(w, 400, "invalid_window")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Decisions(ctx, before)
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/lab", func(w http.ResponseWriter, r *http.Request) {
		values, err := url.ParseQuery(r.URL.RawQuery)
		days, parse := strconv.Atoi(values.Get("days"))
		if err != nil || parse != nil || len(values["days"]) != 1 || len(values["before"]) > 1 || len(values) != 1 && (len(values) != 2 || !values.Has("before")) {
			problem(w, 400, "invalid_window")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		p, err := s.store.DecisionLab(ctx, days, values.Get("before"))
		writePage(w, p, err)
	})
	routes.HandleFunc("GET /v1/chat/usage", func(w http.ResponseWriter, r *http.Request) {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(values) != 1 || len(values["days"]) != 1 {
			problem(w, 400, "invalid_window")
			return
		}
		days, err := strconv.Atoi(values.Get("days"))
		if err != nil || days != 1 && days != 7 && days != 30 {
			problem(w, 400, "invalid_window")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Usage(ctx, days)
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/apps", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			problem(w, 400, "invalid_window")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Apps(ctx)
		writePage(w, page, err)
	})
	routes.HandleFunc("GET /v1/chat/activity", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			problem(w, 400, "invalid_window")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := s.store.Activity(ctx)
		writePage(w, page, err)
	})
	routes.HandleFunc("POST /v1/chat/files/put", change("invalid_file", func(ctx context.Context, data []byte) (chat.Page, error) { return s.store.FilePart(ctx, data, true) }))
	routes.HandleFunc("POST /v1/chat/files/get", change("invalid_file", func(ctx context.Context, data []byte) (chat.Page, error) { return s.store.FilePart(ctx, data, false) }))
	routes.HandleFunc("POST /v1/chat", s.send)
	routes.HandleFunc("POST /v1/chat/push", change("invalid_device", s.store.RegisterPush))
	routes.HandleFunc("POST /v1/chat/work", change("invalid_work", s.store.ChangeWork))
	routes.HandleFunc("POST /v1/chat/memory", change("invalid_memory", s.store.ChangeMemory))
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if s.WebSession != nil && r.URL.Path == "/v1/chat/socket" && r.Header.Get("Origin") != "" && r.Header.Get("Sec-WebSocket-Protocol") == browserProtocol && len(r.Header.Values("Authorization")) == 0 {
			s.events(w, r)
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		authenticated := len(token) == 64 && subtle.ConstantTimeCompare([]byte(key), []byte(token)) == 1
		if !authenticated && ok && s.WebSession != nil && r.URL.Path != "/v1/chat/socket" && r.URL.Path != "/v1/chat/push" {
			authenticated = s.WebSession(key, r.Method == "POST")
		}
		if !authenticated && ok && s.Device != nil {
			if revoked := s.Device(key); revoked != nil {
				r = r.WithContext(context.WithValue(r.Context(), revocationKey{}, revoked))
				authenticated = true
			}
		}
		if !ok || !authenticated || len(r.Header.Values("Authorization")) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, 401, "unauthorized")
			return
		}
		if len(r.Header.Values("X-Waddleby-Contract")) != 1 || r.Header.Get("X-Waddleby-Contract") != "v1" {
			problem(w, http.StatusPreconditionFailed, "contract_mismatch")
			return
		}
		routes.ServeHTTP(w, r)
	})
	return mux
}

func writePage(w http.ResponseWriter, page chat.Page, err error) {
	if err != nil {
		status, reason := statusFor(err)
		problem(w, status, reason)
		return
	}
	_ = json.MarshalWrite(w, page)
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	window, ok := parseWindow(r.URL.RawQuery)
	if !ok {
		problem(w, 400, "invalid_window")
		return
	}
	page, err := s.historyWithApprovals(ctx, window)
	writePage(w, page, err)
}

// Snapshot approvals outside the history transaction. They are session scoped
// and may change without advancing the persistent chat cursor.
func (s *Server) historyWithApprovals(ctx context.Context, w chat.Window) (chat.Page, error) {
	page, err := s.store.History(ctx, w)
	if err == nil && w.Workspace && s.store.Approvals != nil {
		// An unavailable gateway has no snapshot. An empty list clears resolved reviews.
		page.Approvals = s.store.Approvals(ctx)
	}
	return page, err
}

func readBody(w http.ResponseWriter, r *http.Request, invalid string) ([]byte, bool) {
	return readLimited(w, r, invalid, 128<<10)
}
func readLimited(w http.ResponseWriter, r *http.Request, invalid string, limit int64) ([]byte, bool) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		problem(w, http.StatusUnsupportedMediaType, "json_required")
		return nil, false
	}
	if r.URL.RawQuery != "" {
		problem(w, http.StatusUnprocessableEntity, invalid)
		return nil, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		code := http.StatusBadRequest
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			code = http.StatusRequestEntityTooLarge
		}
		problem(w, code, "invalid_body")
		return nil, false
	}
	return data, true
}

func change(invalid string, apply func(context.Context, []byte) (chat.Page, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, ok := readBody(w, r, invalid)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := apply(ctx, data)
		writePage(w, page, err)
	}
}

func (s *Server) send(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r, "invalid_message")
	if !ok {
		return
	}
	c, ok := parseCommand(data)
	if !ok {
		problem(w, 422, "invalid_message")
		return
	}
	if len(r.Header.Values("If-Match")) != 1 || r.Header.Get("If-Match") == "" {
		problem(w, 428, "chat_precondition_required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	page, err := s.store.Send(ctx, c, r.Header.Get("If-Match"))
	writePage(w, page, err)
}

func problem(w http.ResponseWriter, code int, reason string) {
	w.WriteHeader(code)
	_ = json.MarshalWrite(w, map[string]string{"error": reason})
}

func parseCommand(data []byte) (chat.Command, bool) {
	// Only send text and a reference to staged parts. Reject unknown keys.
	var c chat.Command
	if !utf8.Valid(data) || json.Unmarshal(data, &c, json.RejectUnknownMembers(true)) != nil {
		return chat.Command{}, false
	}
	return validateCommand(c)
}

func validateCommand(c chat.Command) (chat.Command, bool) {
	c.CommandID = strings.ToLower(c.CommandID)
	return c, (c.TopicID == "" || chat.ValidID(c.TopicID)) && chat.ValidID(c.CommandID) && len(c.Body) <= MaxBody && strings.TrimSpace(c.Body) != "" && !strings.ContainsRune(c.Body, 0)
}

func parseWindow(raw string) (chat.Window, bool) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return chat.Window{}, false
	}
	scope := q.Get("scope")
	if q.Has("scope") {
		if len(q["scope"]) != 1 || !chat.ValidID(scope) {
			return chat.Window{}, false
		}
		q.Del("scope")
	}
	params := make(map[string]int64, len(q))
	for k, values := range q {
		n, err := strconv.ParseInt(values[0], 10, 64)
		if err != nil || len(values) != 1 {
			return chat.Window{}, false
		}
		params[k] = n
	}
	w, ok := validateWindow(params)
	w.Scope = scope
	return w, ok && (scope == "" || w.Workspace)
}

func validateWindow(params map[string]int64) (chat.Window, bool) {
	w := chat.Window{Limit: 50, Cursor: math.MaxInt64}
	_, before := params["before"]
	_, after := params["after"]
	if before && after {
		return chat.Window{}, false
	}
	for k, n := range params {
		if n < 0 {
			return chat.Window{}, false
		}
		switch k {
		case "workspace":
			if n != 1 {
				return chat.Window{}, false
			}
			w.Workspace = true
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
