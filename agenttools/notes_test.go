package agenttools

import "testing"

func TestMomentary(t *testing.T) {
	for note, want := range map[string]bool{
		"Of the recent work updates, only the printer invoice qualifies.": true,
		"Only the last message about the venue matters.":                  true,
		"Heute nur die Rechnung melden.":                                  true,
		"Cette semaine, je commence à dix heures.":                        true,
		"Oggi solo la fattura.":                                           true,
		"Esta semana empiezo a las diez.":                                 true,
		"Whenever I'm away, hold work. Only today's invoice qualifies.":   true,
		"Every morning, tell me what is on today.":                        false,
		"Wenn ich frage, was heute ansteht, beginne mit Fixterminen.":     false,
		"On vacation, only send me work topics that are important.":       false,
		"Ich arbeite hier in Bern.":                                       false,
		"I take the last train home on Fridays.":                          false,
		"Put current prices in Swiss francs.":                             false,
		"Je n'aime pas les réunions le lundi.":                            false,
	} {
		if Momentary(note) != want {
			t.Errorf("%q: want %t", note, want)
		}
	}
}
