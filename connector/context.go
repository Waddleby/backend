package connector

import (
	"strings"

	"waddleby.local/waddleby/agenttools"
)

// AccountContext is an owner's routing preference, never an authorization.
// Keep the full lists on the server. Only matches are sent for a specific event.
type AccountContext struct {
	Area     string   `json:"area,omitempty"`
	People   []string `json:"people,omitempty"`
	Projects []string `json:"projects,omitempty"`
}

func (c AccountContext) Valid() bool {
	if c.Area != "" && !agenttools.AreaName(c.Area) {
		return false
	}
	for _, list := range [][]string{c.People, c.Projects} {
		if len(list) > 16 {
			return false
		}
		seen := map[string]bool{}
		for _, term := range list {
			k := strings.ToLower(term)
			if len([]rune(term)) < 2 || !agenttools.Text(term, 80) || strings.TrimSpace(term) != term || seen[k] || strings.ContainsAny(term, "\r\n,") {
				return false
			}
			seen[k] = true
		}
	}
	return true
}
func (c AccountContext) Matches(resource, text string) (people, projects []string) {
	if len(c.People)+len(c.Projects) == 0 {
		return nil, nil
	}
	text = strings.ToLower(text)
	for _, term := range c.People {
		if agenttools.ContainsReference(text, term) {
			people = append(people, term)
		}
	}
	if len(c.Projects) == 0 {
		return people, nil
	}
	projectText := strings.ToLower(resource) + " " + text
	for _, term := range c.Projects {
		if agenttools.ContainsReference(projectText, term) {
			projects = append(projects, term)
		}
	}
	return
}
