package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPython(t *testing.T) {
	env := Environment{State: map[string]any{}, Tasks: []map[string]string{{"title": "Example"}}}
	p := Program{Language: "python", Code: `values = [2, 4, 6]
{"html": "<b>"+tasks[0]["title"]+"</b>", "state":{"total":sum(values)}, "log":["Calculated"]}`}
	got, err := p.Run(t.Context(), env)
	if err != nil || got.HTML != "<b>Example</b>" || got.State["total"] != float64(12) {
		t.Fatal(got, err)
	}
	for _, code := range []string{`open("/etc/passwd").read()`, `import socket`, `while True: pass`, `{"html":"<script>bad</script>"}`} {
		p.Code = code
		if _, err = p.Run(t.Context(), env); err == nil {
			t.Fatal("unexpected success")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Run(ctx, env); err == nil {
		t.Fatal("ignored cancellation")
	}
}
func TestExportFormats(t *testing.T) {
	for _, format := range []string{"pdf", "docx", "xlsx", "pptx"} {
		e := Export{Title: "Quarterly report", Format: format, Rows: [][]string{{"Studio & workshop", "Zurich"}, {"Next steps", "=1+2"}}}
		file, err := e.Render()
		if err != nil || len(file.Data) < 100 || format == "pdf" && !strings.HasPrefix(string(file.Data), "%PDF") {
			t.Fatal(format, err)
		}
		if dir := os.Getenv("WADDLEBY_EXPORT_FIXTURES"); dir != "" {
			if err = os.WriteFile(filepath.Join(dir, "test."+format), file.Data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
func TestPersonalDashboard(t *testing.T) {
	body, err := os.ReadFile("testdata/project-board.md")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(string(body))
	if err != nil {
		t.Fatal(err)
	}
	env := Environment{Tasks: []map[string]string{{"state": "open", "title": "First"}, {"state": "done", "title": "Last"}}, Commitments: []map[string]string{{"title": "Ask <Jo>", "waitingOn": "owner"}}, State: map[string]any{}}
	for _, action := range []string{"", "all", ""} {
		env.Action = action
		result, err := p.Run(t.Context(), env)
		if err != nil || !strings.Contains(result.HTML, "Ask &lt;Jo&gt;") || strings.Contains(result.HTML, "Last") != (action == "all" || env.State["mode"] == "all") {
			t.Fatal("dashboard", err, result.HTML)
		}
		env.State = result.State
		if f, err := result.Export.Render(); err != nil || f == nil {
			t.Fatal("missing workbook", err)
		}
	}
}
func TestVirtualFiles(t *testing.T) {
	env := Environment{Storage: map[string]string{}}
	code := `from pathlib import Path
Path("/tmp/temp.txt").write_text("temp")
Path("/project/data.txt").write_text("saved")
{"html": Path("/tmp/temp.txt").read_text()}`
	p := Program{Language: "python", Code: code}
	r, err := p.Run(t.Context(), env)
	if err != nil || r.HTML != "temp" {
		t.Fatal(err)
	}
	p.Code = `from pathlib import Path
{"html": Path("/project/data.txt").read_text() if not Path("/tmp/temp.txt").exists() else "leaked"}`
	r, err = p.Run(t.Context(), env)
	if err != nil || r.HTML != "saved" {
		t.Fatal(err, r.HTML)
	}
	for _, path := range []string{"/etc/passwd", "/tmp/../../etc/passwd", "/project/nested/x"} {
		p.Code = "from pathlib import Path\nPath('" + path + "').write_text('test')\n{'html':'ok'}"
		if _, err = p.Run(t.Context(), env); err == nil {
			t.Fatal("unbounded path", path)
		}
	}
}

func TestExhibitApp(t *testing.T) {
	raw, err := os.ReadFile("testdata/exhibit.md")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	env := Environment{State: map[string]any{}, Input: map[string]string{}, Preview: true}
	first, err := p.Run(t.Context(), env)
	if err != nil || first.Alert || !strings.Contains(first.HTML, "12") {
		t.Fatal("preview", err)
	}
	env.State = first.State
	env.Action = "add"
	env.Preview = false
	next, err := p.Run(t.Context(), env)
	if err != nil || !next.Alert || !strings.Contains(next.HTML, "9") {
		t.Fatal("visitor threshold", err)
	}
}
