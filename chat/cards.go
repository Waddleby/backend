package chat

import (
	"encoding/json/v2"
	"fmt"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/daily"
)

// keepCard holds back the card a forecast or route came with. The model gets
// its name to show it, so the numbers and places on it stay the provider's.
func (j *Job) keepCard(account, result string) string {
	if !strings.HasPrefix(account, "weather_") && !strings.HasPrefix(account, "maps_") {
		return result
	}
	var r daily.Result
	if json.Unmarshal([]byte(result), &r) != nil || r.Card == nil {
		return result
	}
	if j.interactive && !j.scheduled && !j.event && j.callback == "" && j.side == "" && len(j.cards) < 4 {
		if j.cards == nil {
			j.cards = map[string]*agenttools.Panel{}
		}
		r.View = fmt.Sprintf("card-%d", len(j.cards)+1)
		j.cards[r.View] = r.Card
	}
	r.Card = nil
	data, err := json.Marshal(r)
	if err != nil {
		return result
	}
	return string(data)
}
