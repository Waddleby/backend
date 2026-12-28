package chat

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
)

// WorkspaceUpdate stands in for a snapshot the client already has.
type WorkspaceUpdate struct {
	Version     int64        `json:"version"`
	Connections []Connection `json:"connections"`
}

// OmitWorkspace adds the tag of the snapshot and leaves the snapshot out if the client named the same tag. Only the
// content decides, because expiry and quiet hours change it at the same version. The version and the connections move
// with every read of an account, so they are not part of the tag and always sent.
func (p *Page) OmitWorkspace(known string) error {
	if p.Workspace == nil {
		return nil
	}
	w := *p.Workspace
	w.Version, w.Connections = 0, nil
	data, err := json.Marshal(w, json.Deterministic(true))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	p.WorkspaceTag = base64.RawURLEncoding.EncodeToString(sum[:])
	if p.WorkspaceTag == known {
		p.WorkspaceUpdate = &WorkspaceUpdate{p.Workspace.Version, append([]Connection{}, p.Workspace.Connections...)}
		p.Workspace = nil
	}
	return nil
}
