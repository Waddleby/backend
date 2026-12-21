package connector

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"time"
)

// Evidence identifies an exact observation without copying private text.
type Evidence struct {
	Source   string `json:"source"`
	Account  string `json:"account"`
	Resource string `json:"resource"`
	Version  string `json:"version"`
}

// Binding stays immutable from the approval card through the last provider
// read. Deadline is a shorter, independently enforced execution lease.
type Binding struct {
	Follows       string     `json:"follows,omitempty"`
	Sent          string     `json:"sent,omitempty"`
	ReplyThread   string     `json:"replyThread,omitempty"`
	Investigation string     `json:"investigation,omitempty"`
	Thread        string     `json:"thread,omitempty"`
	Message       string     `json:"message"`
	Revision      int64      `json:"revision"`
	Expires       int64      `json:"expires"`
	Reference     string     `json:"reference,omitempty"`
	Generation    int64      `json:"generation,omitempty"`
	Evidence      []Evidence `json:"evidence,omitempty"`
}

func (w Write) Fingerprint(source, account string) string {
	w.Digest = ""
	w.Deadline = time.Time{}
	b, err := json.Marshal(struct {
		Source, Account string
		Write           Write
	}{source, account, w})
	if err != nil {
		return ""
	}
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

func (w Write) Authorized(source, account string, now time.Time) bool {
	return Supports(source, w.Operation) && w.ID != "" && w.Binding.Message != "" && w.Digest != "" &&
		w.Binding.Expires > now.Unix() && now.Before(w.Deadline) &&
		!w.Deadline.After(time.Unix(w.Binding.Expires, 0)) && w.Digest == w.Fingerprint(source, account)
}
