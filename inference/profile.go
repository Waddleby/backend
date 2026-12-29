package inference

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"waddleby.local/waddleby/turn"
)

// Profiles are local agent preferences. No model output, chat message or
// connector event can set a model ID or reasoning level.
type Profiles map[string]Preference

// lookUpProfile holds the model for quick lookups on a plan without the usual one.
const lookUpProfile = "look-up"

type Preference struct {
	Model  string
	Effort string
}

func ProfileNames() []string {
	return []string{string(turn.Pip), string(turn.Robin), string(turn.Wren), string(turn.Kite), "kite-complex", string(turn.Owl), string(turn.Lark), string(turn.Jay)}
}

var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

func ValidModelID(id string) bool { return modelID.MatchString(id) }

// documented holds the models whose page lists their reasoning levels and says
// whether none is one of them. All of them have low to max, and OpenAI offers
// no other level. The provider judges a model that is not listed here.
// https://developers.openai.com/api/docs/guides/reasoning, 2026-12-29
var documented = map[string]bool{
	"gpt-6.3-astra": false, "gpt-6.2-astra": false, "gpt-6-astra": false,
	"gpt-6.2-sol": false, "gpt-6.1-sol": false, "gpt-6-sol": true,
	"gpt-6.1-terra": true, "gpt-6-luna": true,
	"gpt-5.6-sol": true, "gpt-5.6-terra": true, "gpt-5.6-luna": true,
}

// Levels lists the reasoning levels that OpenAI documents for a model.
func Levels(model string) []string {
	none, known := documented[model]
	if !known {
		return nil
	}
	levels := []string{"low", "medium", "high", "xhigh", "max"}
	if none {
		levels = slices.Insert(levels, 0, "none")
	}
	return levels
}

func checkEffort(p Preference) error {
	levels := Levels(p.Model)
	if levels == nil || p.Effort == "default" || slices.Contains(levels, p.Effort) {
		return nil
	}
	return fmt.Errorf("%s has no reasoning level %q, use %s", p.Model, p.Effort, strings.Join(levels, ", "))
}

// duties lists the kinds of turns that can use a model of their own.
var duties = []struct {
	name, profile string
	turn          turn.Request
}{
	{"Pip", "pip", turn.Request{Role: turn.Pip}},
	{"Robin", "robin", turn.Request{Role: turn.Robin}},
	{"Wren", "wren", turn.Request{Role: turn.Wren}},
	{"Kite", "kite", turn.Request{Role: turn.Kite}},
	{"Complex Kite", "kite-complex", turn.Request{Role: turn.Kite, Difficult: true}},
	{"Owl", "owl", turn.Request{Role: turn.Owl}},
	{"Lark", "lark", turn.Request{Role: turn.Lark}},
	{"Jay", "jay", turn.Request{Role: turn.Jay}},
	{"calls and meeting notes", "", turn.Request{Role: turn.Pip, Difficult: true, Interactive: true}},
	{"quick web questions", "", turn.Request{Quick: true}},
}

// ModelUse is one model that this configuration asks the plan for.
type ModelUse struct {
	Model string   `json:"model"`
	For   []string `json:"for"`
	// Without an optional model its turns use another one. The others fail.
	Optional bool `json:"optional,omitzero"`
}

func (profiles Profiles) Models() []ModelUse {
	var uses []ModelUse
	for _, d := range duties {
		model := profiles.TurnProfile(d.turn).Model
		i := slices.IndexFunc(uses, func(u ModelUse) bool { return u.Model == model })
		if i < 0 {
			i = len(uses)
			uses = append(uses, ModelUse{Model: model, Optional: true})
		}
		uses[i].For = append(uses[i].For, d.name)
		uses[i].Optional = uses[i].Optional && d.turn.Quick
	}
	return uses
}

func (profiles Profiles) Validate() error {
	names := ProfileNames()
	for name, p := range profiles {
		if !slices.Contains(names, name) {
			return fmt.Errorf("unknown model profile %q", name)
		}
		if p.Model != "" && !ValidModelID(p.Model) {
			return fmt.Errorf("models.%s.model must be a model ID, auto or default", name)
		}
		if p.Effort != "" && p.Effort != "auto" && p.Effort != "default" && !turn.ValidEffort(p.Effort) &&
			(name != "kite-complex" || p.Effort != "off") {
			return fmt.Errorf("unsupported models.%s.effort", name)
		}
	}
	for _, d := range duties {
		if d.profile == "" {
			continue
		}
		if err := checkEffort(profiles.TurnProfile(d.turn)); err != nil {
			return fmt.Errorf("models.%s.effort: %w", d.profile, err)
		}
	}
	return nil
}

// lookUp answers one quick question from the web while someone waits. A small
// model finds a single fact as well as the large one, and sooner.
func (profiles Profiles) lookUp() Preference {
	return Preference{Model: cmp.Or(profiles[lookUpProfile].Model, "gpt-6.1-terra"), Effort: "low"}
}

func (profiles Profiles) preference(role turn.Role, hard, interactive bool) Preference {
	if hard && interactive && (role == turn.Pip || role == turn.Robin) {
		return Preference{Model: "gpt-6.3-astra", Effort: "high"}
	}
	pref := profiles[string(role)]
	if role == turn.Robin && hard && !interactive && (pref.Effort == "" || pref.Effort == "auto" || pref.Effort == "medium") {
		pref.Effort = "high"
	}
	if role == turn.Kite && hard {
		complex := profiles["kite-complex"]
		if complex.Effort != "off" {
			if complex.Model != "" && complex.Model != "auto" {
				pref.Model = complex.Model
			}
			pref.Effort = complex.Effort
			if pref.Effort == "" || pref.Effort == "auto" {
				pref.Effort = "high"
			}
		}
	}
	if pref.Effort == "" || pref.Effort == "auto" {
		switch role {
		case turn.Robin, turn.Kite, turn.Lark, turn.Jay:
			pref.Effort = "medium"
		default:
			pref.Effort = "low"
		}
	}
	return pref
}
