// Package api serves the same authenticated chat contract over HTTP and WebSocket.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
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
	Metrics       *telemetry.Metrics
	Web           Sessions
	Device        func(string) <-chan struct{}
	voiceProvider func() VoiceProvider
	voices        voiceVault
	calls         sync.WaitGroup
	attachURL     string // Only tests replace the provider.
	store         *chat.Store
	sockets       sync.RWMutex
	closing       chan struct{}
	preview       preview
	browser       *liveBrowser
}

func New(store *chat.Store) *Server                        { return &Server{store: store, closing: make(chan struct{})} }
func (s *Server) Preview(id, text string, p turn.Progress) { s.preview.update(id, text, p) }

func statusFor(err error) (int, string) {
	switch {
	case errors.Is(err, errWindow):
		return 400, "invalid_window"
	case errors.Is(err, chat.ErrChanged):
		return 412, "chat_changed"
	case errors.Is(err, chat.ErrPictureLimit):
		return 422, "picture_limit"
	case errors.Is(err, chat.ErrConflict):
		return 409, "command_conflict"
	case errors.Is(err, chat.ErrPromptInvalid):
		return 422, "invalid_prompt"
	case errors.Is(err, chat.ErrPromptChanged):
		return 409, "prompt_changed"
	case errors.Is(err, chat.ErrPromptGone):
		return 410, "prompt_gone"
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
	s.Mount(mux, token)
	return mux
}

// Mount adds the chat API to a router that other packages share.
func (s *Server) Mount(mux interface {
	Handle(pattern string, handler http.Handler)
}, token string) {
	mux.Handle("GET /healthz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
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
		if call, ok := onlyCall(r.Context()); ok && !call.Owns(record) {
			needSignIn(w)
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
	s.pictureRoutes(routes)
	routes.HandleFunc("GET /v1/chat/voice", s.voiceStatus)
	routes.HandleFunc("POST /v1/chat/voice/settings", s.editVoice)
	routes.HandleFunc("POST /v1/chat/voice/preview", s.previewVoice)
	routes.HandleFunc("POST /v1/chat/voice", s.startVoice)

	routes.HandleFunc("GET /v1/chat/socket", s.events)
	routes.HandleFunc("GET /v1/chat/browser", s.browserStatus)
	routes.HandleFunc("GET "+browserSocket, s.browserLive)
	routes.HandleFunc("GET /v1/chat/browser/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		run, err := s.store.BrowserReplay(r.Context(), r.PathValue("id"))
		respond(w, run, err)
	})
	routes.HandleFunc("POST /v1/chat/browser/runs/{id}/form", s.browserForm)
	routes.HandleFunc("POST /v1/chat/browser/runs/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		if body, ok := readLimited(w, r, "invalid_message", 16<<10); ok {
			respond(w, map[string]string{"state": "sent"}, s.store.TellBrowser(r.Context(), r.PathValue("id"), body))
		}
	})
	routes.HandleFunc("POST /v1/chat/browser/runs/{id}/decide", func(w http.ResponseWriter, r *http.Request) {
		if body, ok := readLimited(w, r, "invalid_decision", 1<<10); ok {
			respond(w, map[string]string{"state": "sent"}, s.store.DecideBrowser(r.Context(), r.PathValue("id"), body))
		}
	})
	routes.HandleFunc("GET /v1/chat/browser/runs/{id}/pictures/{n}", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("n"))
		data, err := s.store.BrowserPicture(r.Context(), r.PathValue("id"), n)
		respond(w, map[string]any{"n": n, "data": data}, err)
	})
	for method, path := range readRoutes {
		routes.HandleFunc("GET /v1/chat"+path, func(w http.ResponseWriter, r *http.Request) {
			q, err := httpQuery(r)
			if err != nil {
				problem(w, 400, "invalid_window")
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			page, err := s.readPage(ctx, method, q)
			writePage(w, page, err)
		})
	}
	routes.HandleFunc("POST /v1/chat/files/put", change("invalid_file", func(ctx context.Context, data []byte) (chat.Page, error) { return s.store.FilePart(ctx, data, true) }))
	routes.HandleFunc("POST /v1/chat/files/get", change("invalid_file", func(ctx context.Context, data []byte) (chat.Page, error) { return s.store.FilePart(ctx, data, false) }))
	routes.HandleFunc("POST /v1/chat", s.send)
	routes.HandleFunc("GET /v1/chat/side/{panel}", s.sidePanel)
	routes.HandleFunc("POST /v1/chat/side/{panel}", s.changeSide(s.store.AskSide))
	routes.HandleFunc("POST /v1/chat/side/{panel}/keep", s.changeSide(s.store.KeepSide))
	routes.HandleFunc("DELETE /v1/chat/side/{panel}", s.closeSide)
	routes.HandleFunc("POST /v1/chat/push", change("invalid_device", s.store.RegisterPush))
	routes.HandleFunc("POST /v1/chat/prompts", s.decide)
	routes.HandleFunc("POST /v1/chat/work", change("invalid_work", s.store.ChangeWork))
	routes.HandleFunc("POST /v1/chat/memory", change("invalid_memory", s.store.ChangeMemory))
	mux.Handle("/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		socket := map[string]http.HandlerFunc{"/v1/chat/socket": s.events, browserSocket: s.browserLive}[r.URL.Path]
		if s.Web != nil && socket != nil && r.Method == http.MethodGet && r.Header.Get("Origin") != "" && r.Header.Get("Sec-WebSocket-Protocol") == browserProtocol && len(r.Header.Values("Authorization")) == 0 {
			socket(w, r)
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		authenticated := len(token) == 64 && subtle.ConstantTimeCompare([]byte(key), []byte(token)) == 1
		if !authenticated && ok && s.Web != nil && socket == nil && r.URL.Path != "/v1/chat/push" {
			open, call := s.Web.WebSession(key, touches(r))
			if call.ID != "" {
				if !duringCall(r, call) {
					needSignIn(w)
					return
				}
				r = r.WithContext(context.WithValue(r.Context(), callKey{}, call))
			}
			if open {
				r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, key))
				authenticated = true
			}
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
	}))
}

func writePage(w http.ResponseWriter, page chat.Page, err error) {
	if err != nil {
		status, reason := statusFor(err)
		problem(w, status, reason)
		return
	}
	_ = json.MarshalWrite(w, page)
}

// Approvals live in the gateway and can change without advancing the chat
// cursor, so they are read next to the history and never from it.
func (s *Server) historyWithPrompts(ctx context.Context, w chat.Window) (chat.Page, error) {
	page, err := s.store.History(ctx, w)
	if err == nil {
		page.Prompts = s.store.ListPrompts(ctx, page.Workspace)
		err = page.OmitWorkspace(w.WorkspaceTag)
	}
	return page, err
}

// An approved action can take 45 seconds at its provider. This has no place on
// the socket, which answers one request after the other.
const decisionTime = 48 * time.Second

func (s *Server) decide(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r, "invalid_prompt")
	if !ok {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(decisionTime + 2*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), decisionTime)
	defer cancel()
	// A device that was removed meanwhile cannot finish a decision.
	if revoked, _ := r.Context().Value(revocationKey{}).(<-chan struct{}); revoked != nil {
		select {
		case <-revoked:
			problem(w, 401, "unauthorized")
			return
		default:
		}
		go func() {
			select {
			case <-revoked:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	outcomes, err := s.store.DecidePrompts(ctx, data)
	if err != nil {
		status, reason := statusFor(err)
		problem(w, status, reason)
		return
	}
	_ = json.MarshalWrite(w, map[string][]chat.PromptOutcome{"outcomes": outcomes})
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
	for i := range c.MoreImages {
		c.MoreImages[i].ID = strings.ToLower(c.MoreImages[i].ID)
	}
	return c, (c.TopicID == "" || chat.ValidID(c.TopicID)) && chat.ValidID(c.CommandID) && len(c.Body) <= MaxBody && strings.TrimSpace(c.Body) != "" && !strings.ContainsRune(c.Body, 0)
}
