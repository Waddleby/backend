// Package turn defines the messages shared by the worker and inference agent.
package turn

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

type Line struct {
	Author string `json:"author"`
	Body   string `json:"body"`
}

// Lookup is bound to the worker's immutable snapshot for this turn.
// Device inventories never enter chat history or the initial model prompt.
// Tool names map to existing lookup requests. Only Main Chat has access
// to the project directory. All other results are conversation-local.
func ContextSource(kind string, main bool) bool {
	onlyMain, known := ContextKinds[kind]
	return known && (main || !onlyMain)
}

// ContextKinds are what search_context can look through. The value is true for
// a kind that only Main Chat has.
var ContextKinds = map[string]bool{"topics": true, "people": true, "briefs": false, "calls": false, "pictures": false, "images": false, "conversation": false, "outcomes": false,
	"decisions": false, "documents": false, "research": false, "records": false, "alerts": false, "recommendations": false, "changes": false, "timeline": false, "open": false}

// ProjectSections are compact, read-only answers for a named project.
var ProjectSections = []string{"budget", "dates", "progress", "selections", "history", "impact"}

// ResearchSection holds the latest public reports of a project, ImagesSection
// what the owner sent there. Only a call reads them this way. A chat hands the
// question to the project instead.
const (
	ResearchSection = "research"
	ImagesSection   = "images"
)

// SectionsFor lists what a conversation can ask about another project.
func SectionsFor(call bool) []string {
	if call {
		return append(slices.Clone(ProjectSections), ResearchSection, ImagesSection)
	}
	return ProjectSections
}

type SkillRef struct {
	Helpful bool   `json:"helpful,omitzero"`
	ID      string `json:"id"`
	Name    string `json:"name"`
}
type SnapshotQuery struct {
	Area         string `json:"area,omitempty"`
	ShiftEndDays int    `json:"shiftEndDays,omitzero"`
	CompareWith  string `json:"compareWith,omitempty"`
	Since        string `json:"since,omitempty"`
	Source       string `json:"source,omitempty"`
	Query        string `json:"query"`
	Offset       int    `json:"offset"`
}
type SnapshotItem struct {
	Integration string   `json:"integration,omitempty"`
	DeviceClass string   `json:"deviceClass,omitempty"`
	Names       []string `json:"names,omitempty"`
	Citation    string   `json:"citation,omitempty"`
	ID          string   `json:"id"`
	State       string   `json:"state"`
	Actions     []string `json:"actions,omitempty"`
	Writable    bool     `json:"writable,omitempty"`
}
type ContextHit struct {
	Ref     string `json:"ref,omitempty"`
	Kind    string `json:"kind"`
	Date    string `json:"date"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Excerpt string `json:"excerpt"`
	// Only a picture that the turn opened by its ref.
	JPEG []byte `json:"jpeg,omitempty"`
}
type SnapshotPage struct {
	Classes map[string]int `json:"deviceClasses,omitempty"`
	Hits    []ContextHit   `json:"hits,omitempty"`
	// Overview counts the entire snapshot, not just the returned page.
	Overview map[string]map[string]int `json:"overview,omitempty"`
	// Technical counts diagnostic, configuration and hidden entities that the
	// overview and an empty search leave out.
	Technical int            `json:"technicalNotListed,omitempty"`
	Entities  []SnapshotItem `json:"entities"`
	Total     int            `json:"total"`
	Next      int            `json:"next,omitempty"`
}
type Lookup func(SnapshotQuery) (SnapshotPage, error)

// ConnectorStage is empty for a direct incident or a one-pass assessment.
// Routing is tool-free. Investigation can only query the worker's read scope.
type ConnectorStage string

const (
	Route       ConnectorStage = "route"
	Investigate ConnectorStage = "investigate"
)

const MeetingLimit = 192 << 10

// Attachment holds an ordinary preview or the full owner-reviewed meeting text.
type Attachment struct {
	Meeting bool   `json:"meeting,omitzero"`
	Indexed bool   `json:"indexed,omitzero"`
	Name    string `json:"name"`
	Text    string `json:"text,omitempty"`
	JPEG    []byte `json:"jpeg,omitempty"`
	Clipped bool   `json:"clipped,omitempty"`
	// More holds the further pictures of the same message in order.
	More []Attachment `json:"more,omitempty"`
}

// All lists every file of the message, starting with this one.
func (f Attachment) All() []Attachment {
	first := f
	first.More = nil
	return append([]Attachment{first}, f.More...)
}

// Source is the text a record can quote. Each picture is a page of its own.
func (f Attachment) Source() string {
	var pages []string
	for _, v := range f.All() {
		pages = append(pages, v.Text)
	}
	return JoinPages(pages)
}

// JoinPages puts the text of several pictures into one source. A form feed
// separates pages, as in a document.
func JoinPages(pages []string) string { return strings.Join(pages, "\f") }

func (f Attachment) MeetingLines() []string {
	var out []string
	for line := range strings.SplitSeq(f.Text, "\n") {
		if v := strings.TrimSpace(line); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (f Attachment) Extract() string {
	if !f.Meeting {
		return f.Text
	}
	var b strings.Builder
	for i, v := range f.MeetingLines() {
		b.WriteString("L" + strconv.Itoa(i+1) + " " + v + "\n")
	}
	return b.String()
}

// Phase contains no message, argument, provider error or reasoning text.
type Phase string

const (
	Starting  Phase = "starting"
	Waiting   Phase = "model"
	Reading   Phase = "reading"
	Preparing Phase = "preparing"
	Writing   Phase = "writing"
	Retrying  Phase = "retrying"
	Finishing Phase = "finishing"
)

func (p Phase) Valid() bool {
	switch p {
	case Starting, Waiting, Reading, Preparing, Writing, Retrying, Finishing:
		return true
	}
	return false
}

// TeamPart is one job in a research team. The lead and the writer have no
// tools. The checker opens public pages like a researcher.
type TeamPart string

const (
	Lead   TeamPart = "lead"
	Writer TeamPart = "writer"
	Check  TeamPart = "check"
)

type Request struct {
	// Sorts marks private work that only picks: the type of a day, which requests
	// still need an answer, or articles. Nobody reads its words.
	Sorts bool `json:"sorts,omitzero"`
	// Call is work that someone on the phone is waiting for.
	Call bool `json:"call,omitzero"`
	// Long work has no time limit. Both sides watch each other instead.
	Long bool     `json:"long,omitzero"`
	Team TeamPart `json:"team,omitempty"`
	// Side is a question beside a conversation. It offers reads and no actions.
	Side   bool                            `json:"side,omitzero"`
	Resume bool                            `json:"resume,omitzero"`
	MCP    bool                            `json:"mcp,omitzero"`
	Invoke func(ToolQuery) (string, error) `json:"-"`
	// Only the isolated simulator supplies a clock. Never accept one on the wire.
	AsOf    time.Time `json:"-"`
	Context bool      `json:"context,omitzero"`
	// IDs for preview delivery stay with the worker. Only fixed phase codes
	// cross the attempt channel. Reply text is withheld until commit.
	PreviewID   string         `json:"-"`
	Report      func(Progress) `json:"-"`
	Search      func([]string) `json:"-"`
	Visit       func(string)   `json:"-"` // A completed page action on the private attempt channel.
	Review      bool           `json:"review,omitzero"`
	Records     bool           `json:"records,omitempty"`
	Monitor     bool           `json:"monitor,omitzero"`
	File        *Attachment    `json:"file,omitempty"`
	Role        Role           `json:"role,omitempty"`
	Difficult   bool           `json:"difficult,omitempty"`
	Memory      *MemoryScope   `json:"memory,omitempty"`
	Recall      Recall         `json:"-"`
	Preparation bool           `json:"preparation,omitempty"`
	Private     bool           `json:"private,omitempty"`
	Stage       ConnectorStage `json:"stage,omitempty"`
	Google      bool           `json:"google,omitempty"`
	Lookup      Lookup         `json:"-"`
	Browsed     bool           `json:"browsed,omitzero"`
	Home        bool           `json:"home,omitempty"`
	Connector   bool           `json:"connector,omitempty"`
	Owner       string         `json:"owner,omitempty"`
	ID          string         `json:"id"`
	AdmitBefore int64          `json:"admitBefore"`
	History     []Line         `json:"history"`
	Interactive bool           `json:"interactive"`
	// Waited is set while someone waits for the answer. Only then is speed worth more of the plan.
	Waited bool `json:"waited,omitzero"`
	// Offers are likely tools of the connected accounts.
	Offers   *Offers `json:"offers,omitempty"`
	Research bool    `json:"research"`
	// Quick research answers one question for a running turn. It never leaves the agent.
	Quick bool `json:"-"`
	// Fact asks a side question for one detail that a website needs. It reads the
	// conversation and nothing else, and its answer is no reply to the owner.
	Fact bool `json:"fact,omitzero"`
	// Browse is a job for the shared browser. The agent offers browser actions and no others.
	Browse bool `json:"browse,omitzero"`
	// Alone is a browser job for research or background work. Nobody watches it, so it
	// only reads: no form, no question and no sign-in.
	Alone bool `json:"alone,omitzero"`
	// Browser lets a researcher send the browsing agent to a page. Ask runs one job and
	// returns its report.
	Browser bool                              `json:"browser,omitzero"`
	Ask     func(BrowserTask) (string, error) `json:"-"`
	// Act performs one browser action. The worker decides which run it belongs to.
	Act   func(BrowserAction) (BrowserView, error) `json:"-"`
	Tools bool                                     `json:"tools"`
}

// SteerFor is how long a turn takes in new messages. Later there is too little
// time to work one in. The turn then ends with its reply, and the next one has both.
const SteerFor = time.Minute

// A long reply of a conversation leaves it after MoveAfter. MostMoved of them
// run at once in the whole installation, and none longer than LongestTurn.
const (
	MoveAfter   = 45 * time.Second
	MostMoved   = 3
	LongestTurn = 20 * time.Minute
	// LargestTurn is counted in fresh input tokens. It leaves room for about 25
	// steps that read 400 KB, and stops a turn that goes in circles.
	LargestTurn = 200_000
)

// Size weighs what a turn used the way the plan does: a cached token counts a
// twentieth of a fresh one, and a written one five times as much.
func (m Metrics) Size() int64 { return m.Input - m.Cached + m.Cached/20 + 5*m.Output }

// Patient is a reply to someone who types. It has no two-minute limit.
func (r Request) Patient() bool { return r.Long && r.Interactive }

type Update struct {
	Seq  int64  `json:"seq"`
	Body string `json:"body"`
	Note bool   `json:"note"`
}

// Metrics contains only counts and the model identifier. Each inference
// session is ephemeral, so its final cumulative usage belongs to one turn.
type Metrics struct {
	// ModelRounds counts distinct advances in cumulative provider usage.
	ModelRounds      int    `json:"modelRounds,omitzero"`
	Prepared         bool   `json:"prepared,omitzero"`
	ContextReads     int    `json:"contextReads,omitzero"`
	StoppedAt        Phase  `json:"stoppedAt,omitempty"`
	SetupMS          int64  `json:"setupMs,omitzero"`
	FirstEventMS     int64  `json:"firstEventMs,omitzero"`
	ProviderRetries  int    `json:"providerRetries,omitzero"`
	InstructionBytes int    `json:"instructionBytes,omitzero"`
	ContextBytes     int    `json:"contextBytes,omitzero"`
	ToolBytes        int    `json:"toolBytes,omitzero"`
	Role             Role   `json:"role,omitempty"`
	Effort           string `json:"effort,omitempty"`
	Tier             string `json:"tier,omitempty"`
	MemoryReads      int    `json:"memoryReads,omitzero"`
	MemorySearches   int    `json:"memorySearches,omitzero"`
	Model            string `json:"model,omitempty"`
	FirstPreviewMS   *int64 `json:"firstPreviewMs,omitempty"`
	Tokens           int64  `json:"tokens,omitzero"`
	Input            int64  `json:"input,omitzero"`
	Output           int64  `json:"output,omitzero"`
	Cached           int64  `json:"cached,omitzero"`
	Searches         int    `json:"searches,omitzero"`
	Reads            int    `json:"reads,omitzero"`
	// Operators only. Activity and traces leave both out.
	Cache CacheUse `json:"cache,omitzero"`
	// Work is the job within a role, such as the writer of a research team.
	Work string `json:"work,omitempty"`
	// LookUp is the part of the totals above that quick web lookups used. The
	// usage report and the trace price it on its own.
	LookUp Share `json:"lookUp,omitzero"`
}

// Share is usage that a turn had with another model or tier.
type Share struct {
	Model  string `json:"model,omitempty"`
	Tier   string `json:"tier,omitempty"`
	Effort string `json:"effort,omitempty"`
	Tokens int64  `json:"tokens,omitzero"`
	Input  int64  `json:"input,omitzero"`
	Cached int64  `json:"cached,omitzero"`
	Output int64  `json:"output,omitzero"`
}

// CacheUse separates reuse between turns from reuse within one. Later requests
// of a turn repeat its first one, so only the first shows what earlier turns
// left behind. Equal prefixes that still miss point to routing or expiry.
type CacheUse struct {
	Input  int64  `json:"firstInput,omitzero"`
	Cached int64  `json:"firstCached,omitzero"`
	Prefix string `json:"prefix,omitempty"` // Fingerprint of the model, tools and instructions.
}

type Answer struct {
	Queries   []string              `json:"queries,omitempty"`
	Steps     []Step                `json:"steps,omitempty"`
	Sites     []string              `json:"sites,omitempty"`
	Metrics   Metrics               `json:"-"` // Optional JetStream header, separate from the strict result contract.
	Final     string                `json:"final"`
	Proposals []agenttools.Proposal `json:"proposals,omitempty"`
	// Accepted contains each confirmed steering input in order. Cursors are
	// global, so a high-water mark alone cannot prove delivery.
	Accepted []int64 `json:"accepted,omitempty"`
}

// NoteMark precedes the reference of a saved note whose text a search returned.
// The text itself never enters a step.
const NoteMark = " · note "

// Step describes an observable provider event with bounded display fields.
type Step struct {
	Input      map[string]string `json:"input,omitempty"`
	Output     map[string]string `json:"output,omitempty"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	StartMS    int64             `json:"startMs"`
	DurationMS int64             `json:"durationMs,omitzero"`
	Failed     bool              `json:"failed,omitzero"`
}

// Keep operation labels separate from bounded details. Never use provider text as a label.
func ToolLabel(name string) string {
	switch name {
	case "read_skill", "memory_search", "memory_read", "search_context", "read_context", "consult_topic", "read_today", "look_up", "read_browser", "search_records", "list_mcp_tools", "inspect_mcp_tool", "call_mcp_tool", "mcp_result", Withdraw, "search_workspace", "search_home", "search_evidence":
		return name
	}
	for _, spec := range agenttools.Specs("Proactive") {
		if spec.Name == name {
			return name
		}
	}
	return "unrecognized_tool"
}

// A tool or restored broker result cannot inject arbitrary display properties
// (in particular, the note field is reserved for a fresh owner-side lookup).
func traceField(key string) bool {
	switch key {
	case "tool", "account", "description", "mode", "read only", "parameters", "required", "accounts", "result", "stage", "scope", "category", "kind", "section", "background", "cadence", "offset", "status", "operation", "integration",
		"ref", "query", "name", "title", "hidden fields", "arguments", "reason", "matches", "revision", "next offset",
		"entities", "results", "items", "total", "next", "response bytes", "site", "input tokens", "cached tokens", "output tokens", "total so far":
		return true
	}
	return len(key) == 7 && (strings.HasPrefix(key, "query ") || strings.HasPrefix(key, "match ")) && key[6] >= '1' && key[6] <= '8'
}

// Research can run for hours. This only refuses nonsense.
const maxStepMS = 30 * 24 * 60 * 60 * 1000

func (s Step) Valid() bool {
	for _, fields := range []map[string]string{s.Input, s.Output} {
		if len(fields) > 14 {
			return false
		}
		for key, value := range fields {
			if !traceField(key) || len(value) > 256 || strings.ContainsRune(value, 0) {
				return false
			}
		}
	}
	if s.StartMS < 0 || s.DurationMS < 0 || s.StartMS > maxStepMS || s.DurationMS > maxStepMS {
		return false
	}
	switch s.Kind {
	case "phase":
		return Phase(s.Name).Valid()
	case "model":
		return s.Name == "usage_update"
	case "web":
		return s.Name == "web_search" || s.Name == "open_page" || s.Name == "find_in_page"
	case "tool":
		return s.Name == ToolLabel(s.Name)
	}
	return false
}

func AddQuery(queries *[]string, text string) {
	q := strings.TrimSpace(text)
	if len(*queries) < 24 && len(q) <= 512 && agenttools.Text(q, 512) && !slices.Contains(*queries, q) {
		*queries = append(*queries, q)
	}
}

// AddSite bounds the public research trail on both sides of the bus.
// No paths, queries, credentials or IP addresses enter this projection.
func AddSite(sites *[]string, host string) bool {
	if len(*sites) >= 32 || len(host) > 253 || !strings.Contains(host, ".") || slices.Contains(*sites, host) {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	*sites = append(*sites, host)
	return true
}

// ErrOverloaded is a terminal capacity refusal before work or output began.
var ErrOverloaded = errors.New("model server overloaded")

// ErrFailed signals an acknowledged terminal failure, distinct from losing the response.
var ErrFailed = errors.New("agent returned an invalid or failed result")

// ErrProvider joins ErrFailed when the provider itself reported the failure. A
// lost connection or a timeout leaves its outcome unknown and never counts.
var ErrProvider = errors.New("model provider reported a failure")

// ErrBusy means the request was definitely refused before execution.
var ErrBusy = errors.New("agent admission refused")

// Spoken is a request from a call to Pip or Robin. The caller waits for it.
func (r Request) Spoken() bool {
	return r.Call && r.Difficult && r.Interactive && (r.Role == Pip || r.Role == Robin) && (r.File == nil || !r.File.Meeting)
}

// Bound applies a time limit unless the request is long research.
func (r Request) Bound(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if r.Long {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, limit)
}

type Runner func(context.Context, Request, <-chan Update, func(string)) (Answer, error)
