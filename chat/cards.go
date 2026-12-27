package chat

import (
	"fmt"
	"strings"

	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/widget"
)

const maxCards = 12

// holdViews keeps the widgets of a read and returns the line that names them.
// The model shows one by its name, so what is on it stays the provider's. No
// text from a provider is in that line.
func (j *Job) holdViews(views []turn.View) string {
	if !j.interactive || j.scheduled || j.event || j.callback != "" || j.side != "" {
		return ""
	}
	var names []string
	for _, v := range views {
		if len(j.cards) >= maxCards || v.Widget == nil {
			break
		}
		if j.cards == nil {
			j.cards = map[string]*widget.Widget{}
		}
		name := fmt.Sprintf("card-%d", len(j.cards)+1)
		j.cards[name] = v.Widget
		if v.Ref != "" {
			name += " for " + v.Ref
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return ""
	}
	return "\nView: " + strings.Join(names, ", ")
}
