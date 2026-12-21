package contracts_test

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Check both production Linux targets. The protocol packages are deliberately
// independent of persistence and transports. The shared waddleby executable wires
// them together and contains all the role dependencies.
func TestDependencyBoundary(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			const module = "waddleby.local/waddleby/"
			cmd := exec.CommandContext(t.Context(), "go", "list", "-mod=readonly", "-deps", "-f", "{{.Standard}} {{.ImportPath}} {{join .Deps \" \"}}", "./cmd/waddleby", "./cmd/assistant", "./cmd/fixture-peer")
			cmd.Dir = ".."
			cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
			out, err := cmd.Output()
			if err != nil {
				if e, ok := errors.AsType[*exec.ExitError](err); ok {
					t.Log(string(e.Stderr))
				}
				t.Fatal(err)
			}
			standard := make(map[string]bool)
			graph := make(map[string][]string)
			for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
				fields := strings.Fields(line)
				path := fields[1]
				standard[path] = fields[0] == "true" && !strings.HasPrefix(path, "database/")
				if name, ok := strings.CutPrefix(path, module); ok {
					graph[name] = fields[2:]
				}
			}
			isolated := []string{"integration", "evals", "codex", "cmd/fixture-peer", "inference", "turn", "agenttools", "contracts"}
			for _, name := range isolated {
				deps, ok := graph[name]
				if !ok {
					t.Errorf("missing package %s", name)
				}
				for _, dep := range deps {
					// Only the prompt loader and its offline evaluator need
					// the existing YAML decoder for SKILL.md front matter.
					if (name == "evals" || name == "inference") && dep == "go.yaml.in/yaml/v3" {
						continue
					}
					if !standard[dep] && !slices.Contains(isolated, strings.TrimPrefix(dep, module)) {
						t.Errorf("%s depends on %s", name, dep)
					}
				}
			}
			for _, dep := range graph["gateway"] {
				if dep == module+"chat" || dep == module+"content" || dep == module+"migrations" || strings.HasPrefix(dep, "github.com/jackc/pgx/") {
					t.Errorf("gateway depends on %s, use shared integration records", dep)
				}
			}
			for _, name := range []string{"api", "worker", "chat"} {
				if _, ok := graph[name]; !ok {
					t.Errorf("missing package %s", name)
				}
				for _, dep := range graph[name] {
					if strings.HasPrefix(dep, "github.com/nats-io/") || dep == module+"inference" || dep == module+"mcpclient" {
						t.Errorf("%s depends on %s, wire the role in cmd", name, dep)
					}
				}
			}
		})
	}
}
