// Package mcpclient connects to owner-configured tools. It never
// subscribes to provider events or gives an MCP server a NATS identity.
package mcpclient

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"regexp"
)

type Server struct {
	Name   string   `json:"name"`
	URL    string   `json:"url"`
	Tools  []string `json:"tools"`
	Bearer bool     `json:"bearer,omitempty"`
}

var identifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}$`)
var toolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)

func Parse(raw string) ([]Server, error) {
	var servers []Server
	if json.Unmarshal([]byte(raw), &servers, json.RejectUnknownMembers(true)) != nil {
		return nil, errors.New("invalid MCP server list")
	}
	if err := Validate(servers); err != nil {
		return nil, err
	}
	return servers, nil
}

func Validate(servers []Server) error {
	if len(servers) > 8 {
		return errors.New("invalid MCP server list")
	}
	names := map[string]bool{}
	functions := map[string]bool{}
	for _, s := range servers {
		u, err := url.Parse(s.URL)
		if !identifier.MatchString(s.Name) || names[s.Name] || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(s.Tools) == 0 || len(s.Tools) > 8 {
			return errors.New("invalid MCP configuration")
		}
		names[s.Name] = true
		for _, t := range s.Tools {
			key := s.Name + "_" + t
			if !toolName.MatchString(t) || functions[key] {
				return errors.New("invalid or duplicate MCP tool name")
			}
			functions[key] = true
		}
	}
	return nil
}

type auth string

func (a auth) RoundTrip(req *http.Request) (*http.Response, error) {
	if a != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+string(a))
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// Bound the SDK's buffered JSON reads as well as streamed tool replies.
	resp.Body = http.MaxBytesReader(nil, resp.Body, 1<<20)
	return resp, nil
}
