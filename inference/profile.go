package inference

import (
	"fmt"
	"regexp"
	"slices"

	"waddleby.local/waddleby/turn"
)

// Profiles are local agent preferences. No model output, chat message or
// connector event can set a model ID, reasoning level or service tier.
type Profiles map[string]Preference

type Preference struct {
	Model  string
	Effort string
	Speed  string
}

func ProfileNames() []string {
	return []string{string(turn.Pip), string(turn.Robin), string(turn.Wren), string(turn.Kite), "kite-complex", string(turn.Owl), string(turn.Lark)}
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
		switch p.Speed {
		case "", "auto", "standard", "default", "priority", "ultrafast":
		default:
			return fmt.Errorf("models.%s.speed must be auto, standard, priority or ultrafast", name)
		}
	}
	return nil
}

func (profiles Profiles) preference(role turn.Role, hard, interactive bool) Preference {
	if hard && interactive && (role == turn.Pip || role == turn.Robin) {
		return Preference{Model: "gpt-6.3-astra", Effort: "high", Speed: "standard"}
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
			if complex.Speed != "" && complex.Speed != "auto" {
				pref.Speed = complex.Speed
			}
			pref.Effort = complex.Effort
			if pref.Effort == "" || pref.Effort == "auto" {
				pref.Effort = "high"
			}
		}
	}
	if pref.Effort == "" || pref.Effort == "auto" {
		switch role {
		case turn.Robin, turn.Kite, turn.Lark:
			pref.Effort = "medium"
		default:
			pref.Effort = "low"
		}
	}
	if pref.Speed == "" || pref.Speed == "auto" {
		pref.Speed = "standard"
		// A scheduled turn can use the same role as an active conversation.
		if interactive && (role == turn.Pip || role == turn.Robin) {
			pref.Speed = "priority"
		}
	}
	return pref
}

// An unconfigured role inherits the deployment's legacy group override.
// Only manifestly absent built-in choices fall back to the account default.
// Explicit private aliases may be missing from model/list.
func (profiles Profiles) choose(role turn.Role, group string, hard, interactive bool, models []catalogEntry) profile {
	want := profiles.preference(role, hard, interactive)
	target := want.Model
	if target == "" || target == "auto" {
		target = group
	}
	automatic := target == "" || target == "auto"
	if automatic {
		target = "gpt-6.3-astra"
	}
	selected := profile{tier: "default"}
	i := slices.IndexFunc(models, func(m catalogEntry) bool { return m.Name == target })
	if i < 0 {
		if !automatic && target != "default" {
			selected.model = target
			return selected
		}
		i = slices.IndexFunc(models, func(m catalogEntry) bool { return m.Default })
		if i < 0 {
			return selected
		}
	}
	m := models[i]
	selected.model = m.Name
	// Prefer the requested effort. Never silently jump up to the highest
	// advertised setting when a model is missing a capability.
	if want.Effort != "default" {
		for _, e := range m.Efforts {
			if e.Value == want.Effort {
				selected.effort = e.Value
				break
			}
			if e.Value == "low" && want.Effort != "minimal" && want.Effort != "none" {
				selected.effort = "low"
			}
		}
	}
	for _, t := range m.Tiers {
		if t.ID == "ultrafast" && want.Speed == "ultrafast" {
			selected.tier = t.ID
			break
		}
		if t.ID == "priority" && (want.Speed == "priority" || want.Speed == "ultrafast") {
			selected.tier = t.ID
		}
	}
	return selected
}
