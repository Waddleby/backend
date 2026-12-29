package evals

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/chat"
)

// Some roles have more rules than a list of words can hold. Their graders are
// small programs in evals/graders. Each answers one JSON line per turn with a
// list of mistakes. One that starts with "minor: " never fails a case.
var graders = struct {
	sync.Mutex
	running map[string]*grader
}{running: map[string]*grader{}}

type grader struct {
	sync.Mutex
	in  io.Writer
	out *bufio.Reader
}

// GraderDir finds evals/graders and evals/jay. The default fits a run from the
// root of the checkout.
func evalsDir(name string) string {
	return filepath.Join(os.Getenv("WADDLEBY_EVALS_ROOT"), "evals", name)
}

func startGrader(name string) (*grader, error) {
	graders.Lock()
	defer graders.Unlock()
	if g := graders.running[name]; g != nil {
		return g, nil
	}
	file := filepath.Join(evalsDir("graders"), name, "serve.py")
	if _, err := os.Stat(file); err != nil || strings.ContainsAny(name, "/\\.") {
		return nil, fmt.Errorf("no grader %q. Run from the root of the checkout or set WADDLEBY_EVALS_ROOT", name)
	}
	cmd := exec.Command("python3", "-B", file)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	g := &grader{in: in, out: bufio.NewReaderSize(out, 1<<20)}
	graders.running[name] = g
	return g, nil
}

// program returns the mistakes that the grader of a case finds in one turn.
func (c scenario) program(p part) ([]string, error) {
	g, err := startGrader(c.Grader)
	if err != nil {
		return nil, err
	}
	question := map[string]any{"case": c, "part": p}
	if c.Grader == "owl" {
		// What the worker would store of this answer.
		var job struct {
			Task      string         `json:"memoryTask"`
			Objective string         `json:"objective"`
			Evidence  jsontext.Value `json:"evidence"`
		}
		at, err := time.Parse(time.RFC3339, c.At)
		if err = errors.Join(err, json.Unmarshal([]byte(c.Owner), &job)); err != nil {
			return nil, err
		}
		if job.Task == "" {
			// A closed topic is reviewed from its saved notes.
			var saved []struct{ ID, Text string }
			for _, n := range c.Memory {
				saved = append(saved, struct{ ID, Text string }{n.Ref, n.Body})
			}
			if job.Evidence, err = json.Marshal(saved); err != nil {
				return nil, err
			}
		}
		question["effect"] = chat.OwlEffect(job.Task, job.Evidence, !strings.HasPrefix(job.Objective, "This project is active."), at, p.Reply)
	}
	data, err := json.Marshal(question, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	g.Lock()
	defer g.Unlock()
	if _, err := g.in.Write(append(data, '\n')); err != nil {
		return nil, err
	}
	line, err := g.out.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("the grader %s stopped: %w", c.Grader, err)
	}
	var all, problems []string
	if err := json.Unmarshal(line, &all); err != nil {
		return nil, err
	}
	for _, v := range all {
		if !strings.HasPrefix(v, "minor: ") {
			problems = append(problems, v)
		}
	}
	return problems, nil
}

// checked asks the program and never blames a model for a broken one.
func (c scenario) checked(p part) []string {
	problems, err := c.program(p)
	if err != nil {
		panic(fmt.Sprintf("%s: %v", c.ID, err))
	}
	return problems
}
