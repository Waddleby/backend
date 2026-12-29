package inference

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

type object = map[string]any

// A frame carries one tool call to its handler and the answer back.
type frame struct {
	ID     jsontext.Value `json:"id"`
	Params jsontext.Value `json:"params"`
}

type session struct {
	team                            turn.TeamPart
	resume                          bool
	alertRefs                       map[string]bool
	dayMoves                        map[string][]string
	asOf                            time.Time
	contextLookup                   turn.Lookup
	fact                            bool
	started                         time.Time
	report                          func(turn.Progress)
	visit                           func(string)
	search                          func([]string)
	queries                         []string
	steps                           []turn.Step
	toolFailed                      bool
	problem                         string
	exposed, stated, projects       string
	sources                         []source
	workspace                       string
	lookUp                          func(string) (turn.Answer, error)
	lookUps                         int
	settled                         string
	browsed, quick                  bool
	toolResponse                    string
	sites                           []string
	phase                           turn.Phase
	activity                        turn.Activity
	trace                           *Trace
	checkedRecords                  bool
	guidance                        Skills
	review                          bool
	readRecords                     []string
	monitor                         bool
	file                            *turn.Attachment
	profiles                        Profiles
	role                            turn.Role
	difficult, private, preparation bool
	memory                          *turn.MemoryScope
	opened                          map[string]bool
	openedHere                      map[string]bool
	notesReviewed                   map[string]bool
	reviewedAll                     bool
	receivedRefs                    map[string]bool
	recall                          turn.Recall
	home, google, worker, records   turn.Lookup
	sessions                        turn.Lookup
	stage                           turn.ConnectorStage
	evidence                        turn.Lookup
	metrics                         turn.Metrics
	invoke                          func(turn.ToolQuery) (string, error)
	early                           map[turn.ToolQuery]func() (string, error)
	earlyAnswers                    map[string]func() (turn.Answer, error)
	hold                            bool
	requests                        []string
	patient                         bool
	readBytes                       int
	connector, research, searched   bool
	interactive, tools              bool
	scope                           toolScope
	proposals                       []agenttools.Proposal
	calls                           map[string]bool
	asked                           bool
	out                             io.Writer
}

func (s *session) send(msg object) error {
	b, err := json.Marshal(msg)
	if err != nil || len(b) > 1<<20 {
		return errors.New("invalid tool result")
	}
	_, err = s.out.Write(append(b, '\n'))
	return err
}

// Only bounded stage names and elapsed times leave the session. Neither
// provider diagnostics nor intermediate reasoning belong in UI or telemetry.
func (s *session) progress(p turn.Phase) {
	if p == s.phase {
		return
	}
	previous := string(s.phase)
	if previous == "" {
		previous = "Ready"
	}
	s.phase = p
	s.step("phase", string(p), time.Time{}, false, fields{"stage": previous}, fields{"stage": string(p)})
	if s.report != nil {
		s.report(turn.Progress{Phase: p, Activity: s.activity})
	}
}

// looksAt names what the turn reads now. It stays until the turn reads
// something else, because the model still works with the result.
func (s *session) looksAt(tool string, args []byte) {
	var q struct {
		Account string `json:"account"`
		Tool    string `json:"tool"`
	}
	_ = json.Unmarshal(args, &q)
	a := turn.ActivityOf(tool, q.Account, q.Tool)
	if a == "" || a == s.activity {
		return
	}
	s.activity = a
	if s.report != nil && s.phase == turn.Reading {
		s.report(turn.Progress{Phase: s.phase, Activity: a})
	}
}

// decline ends the turn. A call outside the offered tools is never a mistake
// the model can correct.
func (s *session) decline(f frame) error {
	if err := s.send(object{"id": f.ID, "result": object{"success": false, "contentItems": []object{}}}); err != nil {
		return err
	}
	return errors.New("unavailable or invalid tool call")
}

type webAction struct {
	Type    string   `json:"type"`
	URL     string   `json:"url"`
	Query   string   `json:"query"`
	Queries []string `json:"queries"`
}

// web records one completed search or page visit. Result candidates and search
// terms do not establish a page visit.
func (s *session) web(action webAction) {
	s.searched = true
	s.metrics.Searches++
	name := "web_search"
	switch action.Type {
	case "openPage":
		name = "open_page"
	case "findInPage":
		name = "find_in_page"
	}
	var input fields
	output := fields{"status": "Completed"}
	if !s.monitor {
		if action.Type == "search" {
			qs := action.Queries
			if len(qs) == 0 && action.Query != "" {
				qs = []string{action.Query}
			}
			input = fields{}
			for i, q := range qs[:min(len(qs), 8)] {
				input[fmt.Sprintf("query %d", i+1)] = displayValue(q)
			}
			output["results"] = "The search provider did not return a result list."
		} else if u, err := url.Parse(action.URL); err == nil && u.User == nil && u.Hostname() != "" {
			input = fields{"site": displayValue(u.Hostname())}
		}
	}
	s.step("web", name, time.Time{}, false, input, output)
	if action.Type == "search" && !s.monitor {
		before := len(s.queries)
		for _, q := range action.Queries {
			turn.AddQuery(&s.queries, q)
		}
		if len(action.Queries) == 0 {
			turn.AddQuery(&s.queries, action.Query)
		}
		if before < len(s.queries) && s.search != nil {
			s.search(s.queries[before:])
		}
	}
	if action.Type == "openPage" || action.Type == "findInPage" {
		if u, err := url.Parse(action.URL); err == nil && u.User == nil && (u.Scheme == "https" || u.Scheme == "http") {
			host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
			if turn.AddSite(&s.sites, host) && s.visit != nil {
				s.visit(host)
			}
		}
	}
}
