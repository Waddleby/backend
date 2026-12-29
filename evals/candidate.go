package evals

import (
	"errors"
	"slices"
	"strings"

	"waddleby.local/waddleby/inference"
)

// contender is a model that a comparison can try.
type contender struct {
	Model  string   `json:"model"`
	Levels []string `json:"levels"` // From the least to the most reasoning.
	// Credits per million tokens for input, cached input and output.
	Credits [3]float64 `json:"credits"`
}

// The first comparison tried these at every documented level but max.
var contenders = []contender{
	{"gpt-6.3-astra", documentedLevels("gpt-6.3-astra"), [3]float64{200, 10, 1000}},
	{"gpt-6.2-sol", documentedLevels("gpt-6.2-sol"), [3]float64{50, 2.5, 250}},
	{"gpt-6.1-terra", documentedLevels("gpt-6.1-terra"), [3]float64{25, 1.25, 125}},
	{"gpt-6-luna", documentedLevels("gpt-6-luna"), [3]float64{2.5, 0.25, 12.5}},
}

func documentedLevels(model string) []string {
	return slices.DeleteFunc(inference.Levels(model), func(l string) bool { return l == "max" })
}

// candidate is a later model in a folder of its own. It meets stored answers
// of the reference, which do not run again.
type candidate struct {
	contender
	// Instructions is frozen or current.
	Instructions string `json:"instructions"`
	// Run names the stored results it is compared with.
	Run        string           `json:"run"`
	References map[string]combo `json:"references"`
	// Known has the prices of the references.
	Known []contender `json:"known"`
}

func (c contender) check() error {
	if !inference.ValidModelID(c.Model) || strings.Contains(c.Model, "/") || len(c.Levels) == 0 {
		return errors.New("a new model needs its exact name and its reasoning levels, from the least to the most")
	}
	for i, l := range c.Levels {
		if l == "" || strings.ContainsAny(l, "/ ") || slices.Contains(c.Levels[:i], l) {
			return errors.New("invalid or repeated reasoning level")
		}
	}
	if c.Credits[0] <= 0 || c.Credits[1] < 0 || c.Credits[2] <= 0 {
		return errors.New("a new model needs its price as input,cached,output in credits per million tokens")
	}
	return nil
}

func (m *Comparison) field() []contender {
	if m.candidate != nil {
		return []contender{m.candidate.contender}
	}
	return contenders
}

func (m *Comparison) models() []string {
	var names []string
	for _, c := range m.field() {
		names = append(names, c.Model)
	}
	return names
}

func (m *Comparison) known(model string) contender {
	list := m.field()
	if m.candidate != nil {
		list = slices.Concat(list, m.candidate.Known)
	}
	for _, c := range slices.Concat(list, contenders) {
		if c.Model == model {
			return c
		}
	}
	return contender{}
}

func (m *Comparison) levels(model string) []string  { return m.known(model).Levels }
func (m *Comparison) rates(model string) [3]float64 { return m.known(model).Credits }

func middleOf(levels []string) string {
	if len(levels) == 0 || slices.Contains(levels, "medium") {
		return "medium"
	}
	return levels[len(levels)/2]
}
