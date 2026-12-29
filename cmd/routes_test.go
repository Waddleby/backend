package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/console"
	"waddleby.local/waddleby/deploy"
)

type patterns []string

func (p *patterns) Handle(pattern string, _ http.Handler) { *p = append(*p, pattern) }

// Proxies send only the listed paths to the backend. A route outside the list
// would work in a test of its package and be missing in every installation.
func TestRoutesReachTheBackend(t *testing.T) {
	var all patterns
	mountAPI(&all, http.NotFoundHandler(), &console.Console{}, api.New(&chat.Store{}), "")
	if len(all) < 20 {
		t.Fatal("routes are missing", all)
	}
	used := map[string]bool{}
	for _, pattern := range all {
		path := pattern[strings.Index(pattern, "/"):]
		if !deploy.Backend(path) {
			t.Errorf("%q is not in deploy/routes.json. Add its path there and run python3 deploy/routes.py", pattern)
		}
		for _, listed := range deploy.Paths {
			used[listed] = used[listed] || strings.HasPrefix(path, strings.TrimSuffix(listed, "*"))
		}
	}
	for _, listed := range deploy.Paths {
		if !used[listed] {
			t.Errorf("deploy/routes.json lists %s, which no route uses", listed)
		}
	}

	// A proxy that still sends everything here gets instructions, not a blank page.
	w := httptest.NewRecorder()
	onlyBackend(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 404 || !strings.Contains(w.Body.String(), "/oauth/*") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal(w.Code, w.Body)
	}
}
