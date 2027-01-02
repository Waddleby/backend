package gateway

import (
	"encoding/json/v2"
	"net/http"
	"time"
)

// mapAccess signs a token that works for half an hour and only draws maps.
func (c *Service) mapAccess(w http.ResponseWriter, r *http.Request) {
	if c.providers().apple == nil {
		w.WriteHeader(404)
		return
	}
	token, until, err := c.providers().apple.MapToken(time.Now(), "")
	if err != nil {
		w.WriteHeader(503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, map[string]any{"token": token, "expires": until.UTC().Truncate(time.Second)})
}
