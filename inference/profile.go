package inference

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"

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
