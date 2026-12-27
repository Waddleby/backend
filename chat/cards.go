package chat

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/daily"
)

// keepCard holds back the card a forecast, route, place or connection came
// with. The model gets its name to show it, so the numbers and places on it
// stay the provider's.
func (j *Job) keepCard(account, result string) string {
	if agenttools.CodingAccount(account) {
		return j.keepThreads(result)
	}
	if kind, _, ok := strings.Cut(account, "_"); !ok || !slices.Contains([]string{"weather", "maps", "sbb"}, kind) {
		return result
	}
	var r daily.Result
	if json.Unmarshal([]byte(result), &r) != nil || r.Card == nil {
		return result
	}
	r.View = j.holdCard(r.Card)
	r.Card = nil
	data, err := json.Marshal(r)
	if err != nil {
		return result
	}
	return string(data)
}

// holdCard returns the name the model can show the card by, or nothing if this
// turn cannot show one.
func (j *Job) holdCard(card *agenttools.Panel) string {
	if !j.interactive || j.scheduled || j.event || j.callback != "" || j.side != "" || len(j.cards) >= 4 {
		return ""
	}
	if j.cards == nil {
		j.cards = map[string]*agenttools.Panel{}
	}
	view := fmt.Sprintf("card-%d", len(j.cards)+1)
	j.cards[view] = card
	return view
}
