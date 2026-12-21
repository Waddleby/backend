package chat

import (
	"regexp"
	"strings"
)

// Row positions refer to the editable body, never a generated decision
// banner. Edits still use the normal whole-document revision check.
type Sheet struct {
	Header []string   `json:"header"`
	First  int        `json:"first"`
	Rows   [][]string `json:"rows"`
}

var dividerCell = regexp.MustCompile(`^:?-{2,}:?$`)

func sheetCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.Contains(line, "|") || strings.Contains(line, "\\") {
		return nil
	}
	cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|"), "|")
	if len(cells) < 2 || len(cells) > 12 {
		return nil
	}
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func documentTables(body string) []Sheet {
	lines := strings.Split(body, "\n")
	var out []Sheet
	fence := ""
	for i := 0; i+2 < len(lines) && len(out) < 8; i++ {
		line := strings.TrimSpace(lines[i])
		if fence != "" {
			if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[:3]
			continue
		}
		h := sheetCells(line)
		if h == nil {
			continue
		}
		div := sheetCells(lines[i+1])
		if len(div) != len(h) {
			continue
		}
		valid := true
		for j, s := range div {
			if h[j] == "" || !dividerCell.MatchString(s) {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		table := Sheet{Header: h, First: i + 2}
		for n := table.First; n < len(lines) && strings.Contains(lines[n], "|"); n++ {
			cells := sheetCells(lines[n])
			if len(cells) != len(h) || len(table.Rows) == 150 {
				valid = false
				break
			}
			table.Rows = append(table.Rows, cells)
		}
		if valid && len(table.Rows) > 0 {
			out = append(out, table)
			i += 1 + len(table.Rows)
		}
	}
	return out
}
