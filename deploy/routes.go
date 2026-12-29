// Package deploy names the paths that belong to the backend. Everything else
// on the same address belongs to the web app, which runs in its own container.
package deploy

import (
	_ "embed"
	"encoding/json/v2"
	"slices"
	"strings"
)

//go:embed routes.json
var routes []byte

// Paths is the list that Caddy, the chart and the proxy examples are made
// from. A pattern ending in /* covers everything below it.
var Paths = func() []string {
	var list struct{ Backend []string }
	if err := json.Unmarshal(routes, &list, json.MatchCaseInsensitiveNames(true)); err != nil {
		panic(err) // The file is embedded.
	}
	return list.Backend
}()

// Backend reports whether a proxy sends this path to the backend.
func Backend(path string) bool {
	return slices.ContainsFunc(Paths, func(pattern string) bool {
		prefix, below := strings.CutSuffix(pattern, "*")
		return path == pattern || below && strings.HasPrefix(path, prefix)
	})
}
