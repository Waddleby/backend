package home

import (
	"encoding/json/jsontext"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
)

type service struct {
	Target jsontext.Value            `json:"target"`
	Fields map[string]jsontext.Value `json:"fields"`
}
type catalog map[string]map[string]service

// Discover only entity-targeted actions in the entity's domain. A service
// without a target may apply globally, even if given an entity ID.
func (services catalog) actions(id string) []string {
	domain, _, _ := strings.Cut(id, ".")
	var names []string
	for name, svc := range services[domain] {
		if svc.Target.Kind() != '{' || domain == "update" && name == "install" {
			continue
		}
		p := agenttools.Proposal{Title: name, Destination: id, Detail: "{}"}
		if _, ok := p.EntityData(); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	// Bound the size of each interactive workspace observation.
	for len(strings.Join(names, ",")) > 320 {
		names = names[:len(names)-1]
	}
	return names
}

func (services catalog) allows(p agenttools.Proposal, data map[string]any) bool {
	if !slices.Contains(services.actions(p.Destination), p.Title) {
		return false
	}
	domain, _, _ := strings.Cut(p.Destination, ".")
	fields := services[domain][p.Title].Fields
	for key := range data {
		if _, ok := fields[key]; !ok {
			return false
		}
	}
	return true
}
