package migrations

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

// Each old card keeps every value it had.
func TestConvertPanels(t *testing.T) {
	const point = `{"name":"Home","latitude":47.05,"longitude":8.3}`
	for name, c := range map[string]struct {
		raw  string
		want []string
	}{
		"weather":  {`{"kind":"weather","title":"Weather in Bern","rows":[{"label":"x","detail":"y"}],"weather":{"place":"Bern","latitude":46.9,"longitude":7.4,"zone":"Europe/Zurich","provider":"apple","now":{"at":"2031-05-03T10:30:00+02:00","celsius":7.6,"sky":"cloudy","rainPercent":21,"windKmh":18.5,"night":true},"alerts":[{"title":"Strong wind","until":"2031-05-03T18:00:00+02:00","link":"https://weatherkit.apple.com/a"}]}}`, []string{`7.6`, `18.5`, `"night":true`, "Strong wind", "weatherkit.apple.com/a", `"provider":"apple"`}},
		"route":    {`{"kind":"route","title":"Route","rows":[{"label":"x","detail":"y"}],"route":{"mode":"walking","provider":"apple","meters":1640,"seconds":1240,"from":` + point + `,"to":` + point + `,"path":[[47.05,8.3],[47.056,8.318]]}}`, []string{"1640", "1240", "8.318", `"provider":"apple"`, `"mode":"walking"`}},
		"journeys": {`{"kind":"journeys","title":"A to B","rows":[{"label":"x","detail":"y"}],"journeys":{"from":"A","to":"B","zone":"Europe/Zurich","provider":"transport.opendata.ch","trips":[{"departure":"2031-05-03T14:00:00+02:00","arrival":"2031-05-03T15:00:00+02:00","expected":"2031-05-03T15:04:00+02:00","platform":"7","board":"Pier","boardAt":"2031-05-03T13:50:00+02:00","line":"IC 61","transfers":2,"delayMinutes":4,"warning":"Busy"}]}}`, []string{"15:04", `"platform":"7"`, "Pier", "13:50", `"transfers":2`, "Busy", "transport.opendata.ch"}},
		"thread":   {`{"kind":"thread","title":"Search","rows":[{"label":"T3 Code","detail":"Working"}],"thread":{"account":"t3code_0123456789abcdef","environment":"studio","id":"mcp:1","title":"Search","project":"north","state":"working","model":"opus","said":"Building","since":"2031-05-03T10:00:00Z","pullRequest":{"number":214,"state":"open","url":"https://github.com/a/214"}}}`, []string{"studio", "mcp:1", "north · opus", "Building", "2031-05-03T10:00:00Z", "PR #214 · Open", "github.com/a/214"}},
		"budget":   {`{"kind":"budget","title":"Trip","unit":"CHF","rows":[{"label":"Lunch","detail":"For six","value":0.1},{"label":"Ferry","value":0.2}]}`, []string{`"amount":"0.1"`, `"amount":"0.2"`, `"amount":"0.3"`, "For six"}},
		"chart":    {`{"kind":"chart","title":"Use","unit":"h","rows":[{"label":"Mon","value":-3.25},{"label":"Tue","value":0}]}`, []string{"-3.25", `"unit":"h"`, `"digits":2`}},
		"map":      {`{"kind":"map","title":"Swim","rows":[{"label":"Lido","detail":"Lake road 6","latitude":47.0525,"longitude":8.3372}]}`, []string{"47.0525", "8.3372", "Lake road 6"}},
		"timeline": {`{"kind":"timeline","title":"Plan","rows":[{"label":"May","detail":"Start"},{"label":"May","detail":"End"}]}`, []string{"Start", "End"}},
		"pictures": {`{"kind":"pictures","title":"Images from Rail trip","rows":[{"label":"Image 1","detail":"3 May 2031, 10:00"}],"pictures":{"items":[{"file":{"id":"f1","topicId":"t1","name":"a.jpg","kind":"image","size":9,"digest":"aa","rev":1,"thumbnailSize":4},"caption":"Sent 3 May 2031, 10:00"}]}}`, []string{`"type":"pictures"`, `"topicId":"t1"`, `"thumbnailSize":4`, "Sent 3 May 2031, 10:00", `"title":"Images from Rail trip"`}},
		"unknown":  {`{"kind":"browser","title":"Reserve","rows":[{"label":"Choosing a time"}],"browser":{"id":"x"}}`, []string{"Choosing a time"}},
	} {
		var p panel
		if err := json.Unmarshal([]byte(c.raw), &p); err != nil {
			t.Fatal(name, err)
		}
		w := p.convert()
		if w == nil {
			t.Error(name, "was dropped")
			continue
		}
		data, err := json.Marshal(w)
		if missing := slices.DeleteFunc(slices.Clone(c.want), func(s string) bool { return strings.Contains(string(data), s) }); err != nil || len(missing) > 0 || (name != "unknown" && strings.HasPrefix(w.Key, "old/")) {
			t.Errorf("%s lost %q in %s %v", name, missing, data, err)
		}
	}
}
