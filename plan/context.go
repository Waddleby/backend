package plan

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"waddleby.local/waddleby/turn"
)

// The provider reuses input up to the end of an earlier message. Send each past
// exchange as its own message. The workspace snapshot holds the time and
// changes with every turn, so it goes last, with the message it belongs to.
func messages(text string) []any {
	var lines []json.RawMessage
	var first turn.Line
	if json.Unmarshal([]byte(text), &lines) != nil || len(lines) < 3 || json.Unmarshal(lines[0], &first) != nil {
		return []any{message(text)}
	}
	last := len(lines) - 1
	past, current := lines[:last], lines[last:]
	if first.Author == "workspace" {
		past, current = lines[1:last], []json.RawMessage{lines[0], lines[last]}
	}
	var out []any
	for part := range slices.Chunk(past, 2) {
		out = append(out, message(jsonList(part)))
	}
	return append(out, message(jsonList(current)))
}

func jsonList(items []json.RawMessage) string {
	parts := make([][]byte, len(items))
	for i, item := range items {
		parts[i] = item
	}
	return "[" + string(bytes.Join(parts, []byte(","))) + "]"
}

// Rank complete question/answer pairs only within an already authorized
// snapshot. Leave the source transcript intact for validation and receipts.
// Missing history remains available through the scoped context reader.
func compactHistory(r turn.Request, original string) (string, bool) {
	if !r.Context || r.Lookup == nil || !r.Interactive || r.Connector || r.Research || r.Private || r.File != nil || r.Callback != "" || len(original) < 18000 {
		return original, false
	}
	lines := r.History
	lo := 0
	if len(lines) > 0 && lines[0].Author == "workspace" {
		lo = 1
	}
	end := len(lines) - 1
	if end-lo <= 8 || (end-lo)%2 != 0 {
		return original, false
	}
	type pair struct{ at, score, size int }
	words := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, word := range strings.FieldsFunc(strings.ToLower(s), func(c rune) bool { return !unicode.IsNumber(c) && !unicode.IsLetter(c) }) {
			if len(word) > 2 || strings.ContainsAny(word, "0123456789") {
				out[word] = true
			}
		}
		return out
	}
	terms := words(lines[end].Body)
	var ranked []pair
	for i := lo; i < end; i += 2 {
		if lines[i].Author != "owner" || lines[i+1].Author != "assistant" {
			return original, false
		}
		if i >= end-6 {
			continue
		}
		score := 0
		for k := range words(lines[i].Body + " " + lines[i+1].Body) {
			if terms[k] {
				score++
			}
		}
		ranked = append(ranked, pair{i, score, len(lines[i].Body) + len(lines[i+1].Body)})
	}
	slices.SortFunc(ranked, func(a, b pair) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return b.at - a.at
	})
	left := 8192
	keep := map[int]bool{}
	for _, p := range ranked {
		if p.size <= left {
			keep[p.at] = true
			left -= p.size
		}
	}
	if len(keep) == len(ranked) {
		return original, false
	}
	out := slices.Clone(lines[:lo])
	for i := lo; i < end-6; i += 2 {
		if keep[i] {
			out = append(out, lines[i], lines[i+1])
		}
	}
	out = append(out, lines[end-6:]...)
	data, err := json.Marshal(out)
	if err != nil {
		return original, false
	}
	return string(data), true
}
