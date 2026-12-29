package gateway

// ToolWords is one tool definition as a model reads it. Evaluations put made-up
// accounts behind the real words, without a connection.
type ToolWords struct {
	Name, Description string
	Read, Blocked     bool
	Schema            []byte
}

// Words lists the tools of one Google service.
func Words(service string) []ToolWords {
	var out []ToolWords
	for _, spec := range googleTools[service] {
		t := fixedTools[spec]
		out = append(out, ToolWords{t.Name, t.Description, spec.mode == "allow", spec.mode == "blocked", t.Schema})
	}
	return out
}
