package cmd

import (
	"html/template"
	"log/slog"
	"net/http"
	"sync"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/console"
	"waddleby.local/waddleby/deploy"
)

// mountAPI registers every address of the API service.
func mountAPI(mux console.Router, ready http.Handler, web *console.Console, srv *api.Server, token string) {
	mux.Handle("GET /readyz", ready)
	web.Mount(mux)
	srv.Mount(mux, token)
}

var misrouted = template.Must(template.New("").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Waddleby</title>
<body style="font:17px system-ui;max-width:36em;margin:15vh auto;padding:0 1.5em">
<h1>Your proxy needs one change</h1>
<p>The web app now runs in its own container. Your proxy still sends every address to the backend, which no longer has the pages.</p>
<p>Send these to the backend as before:</p><pre>{{range .}}{{.}}
{{end}}</pre>
<p>Send everything else to the service <b>web</b> on port 8080. Or point your proxy at the included <b>caddy</b> service, which does this for you.</p>
<p>Examples for Caddy, Traefik and nginx: <a href="https://github.com/Waddleby/backend/blob/main/deploy/web.md#your-own-proxy">Your own proxy</a>. Your data and the Mac and iPhone apps are not affected.</p>
`))

// onlyBackend answers just the paths that the shared list gives to the
// backend. A route missing from the list fails here and not first behind a
// proxy, and an old proxy configuration says what to change.
func onlyBackend(next http.Handler) http.Handler {
	var once sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if deploy.Backend(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		once.Do(func() {
			slog.Warn("a proxy sends web pages to the backend. Send only the backend paths here and the rest to the web container, see deploy/web.md", "paths", deploy.Paths)
		})
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		w.WriteHeader(http.StatusNotFound)
		_ = misrouted.Execute(w, deploy.Paths)
	})
}
