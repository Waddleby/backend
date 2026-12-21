package console

import (
	"encoding/json/v2"
	"net/http"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/inference"
)

type skillLibrary struct {
	Guides           []inference.GuideInfo `json:"guides"`
	LocalUnavailable bool                  `json:"localUnavailable"`
	Personal         []chat.PersonalSkill  `json:"personal"`
	Topics           map[string]string     `json:"topics"`
}

// Load procedures only when the owner opens the library. Never publish the
// mounted directory or let the browser select a path.
func (c *Console) skills(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p, err := c.Store.History(r.Context(), chat.Window{Workspace: true, Limit: 1})
	if err != nil || p.Workspace == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	guides, err := inference.LoadSkills(c.SkillsDir)
	lib := skillLibrary{LocalUnavailable: err != nil, Personal: p.Workspace.Skills, Topics: map[string]string{p.ChatID: "Main Chat"}}
	if err != nil {
		// The agent falls back to bundled procedures when a local override is invalid.
		guides, err = inference.LoadSkills("")
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	lib.Guides = guides.Catalog()
	for _, topic := range p.Workspace.Topics {
		for _, skill := range lib.Personal {
			if skill.Topic == topic.ID {
				lib.Topics[topic.ID] = topic.Title
				break
			}
		}
	}
	_ = json.MarshalWrite(w, lib)
}
