package inference

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestLocalSkillSnapshot(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "theater")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "SKILL.md")
	save := func(text string) Skills {
		t.Helper()
		data := "---\nname: theater\ndescription: Stage setup.\nroles: [robin]\n---\n" + text
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		v, err := LoadSkills(dir)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	a := save("Original scene notes")
	b := save("Corrected scene notes")
	read := func(g Skills, role turn.Role) string {
		t.Helper()
		var buf bytes.Buffer
		s := session{role: role, guidance: g, interactive: true, tools: true, out: &buf}
		if err := s.readSkill(frame{ID: []byte("1")}, []byte(`{"name":"theater"}`)); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if !strings.Contains(read(a, turn.Robin), "Original scene notes") || !strings.Contains(read(b, turn.Robin), "Corrected scene notes") {
		t.Fatal("skill reload changed an active turn or missed the next one")
	}
	if strings.Contains(read(a, turn.Pip), "scene notes") || strings.Contains(read(b, turn.Kite), "scene notes") {
		t.Fatal("role scope leaked")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".old", path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSkills(dir); err == nil {
		t.Fatal("followed an indirect skill file")
	}
}

func BenchmarkPrompt(b *testing.B) {
	for _, tc := range []struct {
		name string
		file *turn.Attachment
	}{
		{"project", nil}, {"document", &turn.Attachment{Name: "invoice.txt", Text: "Studio bill"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			r := turn.Request{History: []turn.Line{{Author: "owner", Body: "How much remains?"}}, Role: turn.Robin, Tools: true, Interactive: true, File: tc.file}
			input, err := transcript(r.History, 16<<10)
			if err != nil {
				b.Fatal(err)
			}
			var metrics turn.Metrics
			for b.Loop() {
				s := newSession(r, Options{})
				if _, err := s.threadParams(input); err != nil {
					b.Fatal(err)
				}
				metrics = s.metrics
			}
			b.ReportMetric(float64(metrics.InstructionBytes), "instruction-bytes")
			b.ReportMetric(float64(metrics.ToolBytes), "tool-bytes")
		})
	}
}
