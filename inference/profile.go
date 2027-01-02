package inference

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"waddleby.local/waddleby/turn"
)

// Profiles are local agent preferences. No model output, chat message or
// connector event can set a model ID or reasoning level.
type Profiles map[string]Preference

type Preference struct {
	Model  string
	Effort string
}

const (
	astra = "gpt-6.3-astra"
	sol   = "gpt-6.2-sol"
)

// Work that differs from the ordinary turns of its role. Each kind was compared
// on its own, so it can have another model than its role.
const (
	spokenWork   = "spoken"
	meetingWork  = "meeting-notes"
	longReview   = "long-review"
	conflictWork = "conflicting-evidence"
	combineWork  = "combined-research"
	leadWork     = "research-lead"
	sourceWork   = "research"
	lookUpWork   = "look-up"
	pickWork     = "picking"
)

// recommended is what each kind of work runs with until the owner chooses.
var recommended = map[string]Preference{
	string(turn.Pip):   {astra, "low"},
	string(turn.Robin): {sol, "low"},
	string(turn.Wren):  {sol, "medium"},
	string(turn.Kite):  {astra, "medium"},
	string(turn.Owl):   {astra, "low"},
	string(turn.Lark):  {astra, "medium"},
	string(turn.Jay):   {sol, "medium"},
	spokenWork:         {sol, "medium"},
	meetingWork:        {astra, "high"},
	longReview:         {astra, "high"},
	conflictWork:       {astra, "low"},
	combineWork:        {astra, "high"},
	leadWork:           {sol, "low"},
	sourceWork:         {sol, "medium"},
	lookUpWork:         {"gpt-6.1-terra", "low"},
	pickWork:           {sol, "medium"},
}

// workOf names the kind of work from facts that Go set. No model decides it.
func workOf(r turn.Request) string {
	switch {
	case r.Quick:
		return lookUpWork
	case r.Spoken():
		return spokenWork
	case r.Sorts:
		return pickWork
	case r.Role == turn.Kite && r.Research && r.Team == "" && !r.Monitor && !r.Difficult:
		// Checking finished claims and watching a page stay with the role.
		return sourceWork
	case !r.Difficult:
	case r.Interactive && (r.Role == turn.Pip || r.Role == turn.Robin):
		return meetingWork
	case r.Role == turn.Robin:
		return longReview
	case r.Role == turn.Kite && r.Stage == turn.Investigate:
		return conflictWork
	case r.Role == turn.Kite && r.Team == turn.Lead:
		return leadWork
	case r.Role == turn.Kite:
		return combineWork
	}
	return string(r.Role)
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

// KnownModels lists the documented models, the newest first.
func KnownModels() []string {
	return slices.SortedFunc(maps.Keys(documented), func(a, b string) int { return strings.Compare(b, a) })
}

// Recommended is what a profile runs with until the owner chooses.
func Recommended(profile string) Preference {
	if profile == "kite-complex" {
		return recommended[combineWork]
	}
	return recommended[profile]
}

// EffortError names a level that a model doesn't have.
type EffortError struct {
	Model, Effort string
	Levels        []string
}

func (e EffortError) Error() string {
	return fmt.Sprintf("%s has no reasoning level %q, use %s", e.Model, e.Effort, strings.Join(e.Levels, ", "))
}

// Hint is the same for the settings page.
func (e EffortError) Hint() string {
	return e.Model + " doesn’t have this thinking level. It has " + strings.Join(e.Levels, ", ") + "."
}

func checkEffort(p Preference) error {
	levels := Levels(p.Model)
	if levels == nil || p.Effort == "default" || slices.Contains(levels, p.Effort) {
		return nil
	}
	return EffortError{p.Model, p.Effort, levels}
}

// duties lists the kinds of turns that can use a model of their own.
var duties = []struct {
	name, profile string
	turn          turn.Request
}{
	{turn.Pip.Work(), "pip", turn.Request{Role: turn.Pip}},
	{turn.Robin.Work(), "robin", turn.Request{Role: turn.Robin}},
	{"Long project reviews", "robin", turn.Request{Role: turn.Robin, Difficult: true}},
	{turn.Wren.Work(), "wren", turn.Request{Role: turn.Wren}},
	{turn.Kite.Work(), "kite", turn.Request{Role: turn.Kite}},
	{"Public research", "kite", turn.Request{Role: turn.Kite, Research: true}},
	{"Contradictory evidence", "kite-complex", turn.Request{Role: turn.Kite, Difficult: true, Stage: turn.Investigate}},
	{"Combined research", "kite-complex", turn.Request{Role: turn.Kite, Difficult: true}},
	{"Planning research", "kite-complex", turn.Request{Role: turn.Kite, Difficult: true, Team: turn.Lead}},
	{turn.Owl.Work(), "owl", turn.Request{Role: turn.Owl}},
	{turn.Lark.Work(), "lark", turn.Request{Role: turn.Lark}},
	{"Day types, open requests and articles", "lark", turn.Request{Role: turn.Lark, Private: true, Sorts: true}},
	{turn.Jay.Work(), "jay", turn.Request{Role: turn.Jay}},
	{"Calls", "", turn.Request{Role: turn.Pip, Difficult: true, Interactive: true, Call: true}},
	{"Meeting notes", "", turn.Request{Role: turn.Pip, Difficult: true, Interactive: true}},
	{"Quick web questions", "", turn.Request{Quick: true}},
}

// ModelUse is one model that this configuration asks the plan for.
type ModelUse struct {
	Model string   `json:"model"`
	For   []string `json:"for"`
	// Settings names the model setting behind each entry of For, if it has one.
	Settings []string `json:"-"`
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
		uses[i].Settings = append(uses[i].Settings, d.profile)
		_, falls := profiles.WithoutSol(d.turn)
		uses[i].Optional = uses[i].Optional && (d.turn.Quick || falls)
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

func (profiles Profiles) choseKite() bool {
	kite := profiles[string(turn.Kite)]
	return chosen(kite.Model) || chosen(kite.Effort)
}

func (profiles Profiles) choseResearch() bool {
	complex := profiles["kite-complex"]
	return profiles.choseKite() || chosen(complex.Model) || chosen(complex.Effort)
}

func chosen(v string) bool { return v != "" && v != "auto" }

// TurnProfile resolves the model and effort for one turn.
func (profiles Profiles) TurnProfile(r turn.Request) Preference {
	work := workOf(r)
	best, known := recommended[work]
	if !known {
		best = recommended[string(turn.Pip)]
	}
	own := profiles[work]
	if work == leadWork && own == (Preference{}) && profiles.choseResearch() {
		// The owner's choice for combined research includes its lead, as before.
		work = combineWork
	}
	if work == sourceWork && own == (Preference{}) && profiles.choseKite() {
		work = string(turn.Kite)
		own, best = profiles[work], recommended[work]
	}
	switch work {
	case longReview:
		own = profiles[string(turn.Robin)]
		if own.Effort == "medium" {
			own.Effort = ""
		}
	case pickWork:
		// Sol was compared with the recommended Astra. A choice of the owner for
		// briefs keeps its effect here.
		if lark := profiles[string(turn.Lark)]; own == (Preference{}) && (chosen(lark.Model) || chosen(lark.Effort)) {
			own, best = lark, recommended[string(turn.Lark)]
		}
	case conflictWork, combineWork:
		kite, complex := profiles[string(turn.Kite)], profiles["kite-complex"]
		own = kite
		if complex.Effort == "off" {
			best = recommended[string(turn.Kite)]
			break
		}
		if profiles.choseResearch() {
			// Low was only compared with the recommended settings around it. With
			// any other, both kinds keep the high effort they have always shared.
			best = recommended[combineWork]
		}
		if chosen(complex.Model) {
			own.Model = complex.Model
		}
		own.Effort = complex.Effort
	}
	if !chosen(own.Model) {
		own.Model = best.Model
	}
	if own.Model == "default" {
		own.Model = astra
	}
	if !chosen(own.Effort) {
		own.Effort = best.Effort
	}
	return own
}

// with sets one kind of work for a single turn. Settings cannot reach these.
func (profiles Profiles) with(work string, p Preference) Profiles {
	next := maps.Clone(profiles)
	if next == nil {
		next = Profiles{}
	}
	next[work] = p
	return next
}

// WithLookUpModel is the fallback for a plan without the small model.
func (profiles Profiles) WithLookUpModel(model string) Profiles {
	return profiles.with(lookUpWork, Preference{Model: model})
}

// WithoutSol is the fallback for a plan without Sol. Calls have no setting that
// could avoid it. A topic, small choices for briefs and public research must
// not fail while the owner chose no model.
func (profiles Profiles) WithoutSol(r turn.Request) (Profiles, bool) {
	switch work := workOf(r); work {
	case spokenWork:
		return profiles.with(work, Preference{Model: astra, Effort: "high"}), true
	case pickWork:
		lark := profiles[string(turn.Lark)]
		if chosen(lark.Model) || chosen(lark.Effort) {
			return profiles, false
		}
		return profiles.with(work, recommended[string(turn.Lark)]), true
	case sourceWork:
		if profiles.choseKite() {
			return profiles, false
		}
		return profiles.with(work, recommended[string(turn.Kite)]), true
	case leadWork:
		if profiles.choseResearch() {
			return profiles, false
		}
		return profiles.with(work, recommended[combineWork]), true
	case string(turn.Robin):
		own := profiles[work]
		if chosen(own.Model) {
			return profiles, false
		}
		if own.Model = astra; !chosen(own.Effort) {
			own.Effort = "medium"
		}
		return profiles.with(work, own), true
	}
	return profiles, false
}
