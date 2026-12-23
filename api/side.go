package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"time"

	"waddleby.local/waddleby/chat"
)

func writeSide(w http.ResponseWriter, panel chat.SidePanel, err error) {
	if err != nil {
		status, reason := statusFor(err)
		problem(w, status, reason)
		return
	}
	_ = json.MarshalWrite(w, panel)
}

func (s *Server) sidePanel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	panel, err := s.store.SidePanel(ctx, r.PathValue("panel"))
	writeSide(w, panel, err)
}

func (s *Server) changeSide(apply func(context.Context, string, []byte) (chat.SidePanel, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, ok := readBody(w, r, "invalid_message")
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		panel, err := apply(ctx, r.PathValue("panel"), data)
		writeSide(w, panel, err)
	}
}

func (s *Server) closeSide(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.store.CloseSide(ctx, r.PathValue("panel")); err != nil {
		status, reason := statusFor(err)
		problem(w, status, reason)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
