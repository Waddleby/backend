package plan

import (
	"net/http"
	"net/url"
	"path/filepath"
	"time"
)

// Redirect sends every provider request of a test to its own server.
func Redirect(to string) (restore func(), err error) {
	u, err := url.Parse(to)
	if err != nil {
		return nil, err
	}
	old := client.Transport
	client.Transport = redirect{u}
	return func() { client.Transport = old }, nil
}

// SignedIn writes an invented sign-in.
func SignedIn(dir string) error {
	return save(filepath.Join(dir, "connection.json"), connection{Host: "h", ClientID: "c", Subject: "s", Until: time.Now().Add(time.Hour), Token: grant{Access: "a", Refresh: "r", Scope: permission}})
}

var _ http.RoundTripper = redirect{}
