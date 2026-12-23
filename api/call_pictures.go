package api

import (
	"encoding/json/v2"
	"net/http"

	"waddleby.local/waddleby/chat"
)

// A 384 KiB picture is 512 KiB in base64. Leave room for its other fields.
const pictureBody = 540 << 10

func respond(w http.ResponseWriter, value any, err error) {
	if err != nil {
		status, reason := statusFor(err)
		problem(w, status, reason)
		return
	}
	_ = json.MarshalWrite(w, value)
}

func (s *Server) pictureRoutes(routes *http.ServeMux) {
	const base = "/v1/chat/calls/{id}/pictures"
	routes.HandleFunc("POST "+base, func(w http.ResponseWriter, r *http.Request) {
		body, ok := readLimited(w, r, "invalid_picture", pictureBody)
		if !ok {
			return
		}
		var in chat.PictureUpload
		if json.Unmarshal(body, &in, json.RejectUnknownMembers(true)) != nil {
			problem(w, 422, "invalid_picture")
			return
		}
		state, err := s.store.SavePicture(r.Context(), r.PathValue("id"), in)
		respond(w, map[string]string{"id": in.ID, "state": state}, err)
	})
	routes.HandleFunc("GET "+base, func(w http.ResponseWriter, r *http.Request) {
		page, err := s.store.Pictures(r.Context(), r.PathValue("id"))
		respond(w, page, err)
	})
	routes.HandleFunc("GET "+base+"/{picture}", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.store.Picture(r.Context(), r.PathValue("id"), r.PathValue("picture"))
		respond(w, map[string]any{"id": r.PathValue("picture"), "data": data}, err)
	})
	remove := func(w http.ResponseWriter, r *http.Request) {
		err := s.store.DeletePictures(r.Context(), r.PathValue("id"), r.PathValue("picture"))
		respond(w, map[string]string{"id": r.PathValue("id")}, err)
	}
	routes.HandleFunc("DELETE "+base, remove)
	routes.HandleFunc("DELETE "+base+"/{picture}", remove)
}
