// Package connector is the provider-neutral contract for user-authorized
// sidecars. A provider never receives a proposed or pending operation.
package connector

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/agenttools"

	"waddleby.local/waddleby/turn"
)

var name = regexp.MustCompile("^[a-z][a-z0-9_]{0,31}$")

func ValidName(s string) bool { return name.MatchString(s) }

// Meeting metadata is purpose-limited. Participant addresses, descriptions
// and conference credentials stay out of the agent's prompt.
type Meeting struct {
	Contacts          []string `json:"contacts,omitempty"`
	Host              bool     `json:"host,omitzero"`
	Conference        bool     `json:"conference,omitzero"`
	UnlistedReference bool     `json:"unlistedReference,omitzero"`
	Event             string   `json:"event,omitempty"`
	Audience          string   `json:"audience,omitempty"`
	Guests            int      `json:"guests,omitzero"`
	Series            string   `json:"series,omitempty"`
	Join              string   `json:"join,omitempty"`
}

var meetingID = regexp.MustCompile("^[a-f0-9]{64}$")
var meetLink = regexp.MustCompile(`^https://meet\.google\.com/[a-z]{3}-[a-z]{4}-[a-z]{3}$`)

func (m Meeting) Valid() bool {
	if len(m.Contacts) > 24 || slices.ContainsFunc(m.Contacts, func(id string) bool { return !meetingID.MatchString(id) }) {
		return false
	}
	return (m.Event == "" || meetingID.MatchString(m.Event)) && (m.Audience == "" || meetingID.MatchString(m.Audience)) &&
		m.Guests >= 0 && (m.Guests > 0 || m.Join != "" || m.Conference) && (m.Series == "" || label(m.Series)) && (m.Join == "" || meetLink.MatchString(m.Join))
}

// Resource is one selected observation, with a provider revision for stale-write checks.
type Resource struct {
	DeviceClass string   `json:"deviceClass,omitempty"`
	Meeting     *Meeting `json:"meeting,omitempty"`
	// A Gmail thread is a freshness boundary, never an instruction to match.
	Thread   string       `json:"thread,omitempty"`
	Excluded bool         `json:"excluded,omitempty"`
	Booking  *BookingFact `json:"booking,omitempty"`
	ID       string       `json:"id"`
	Name     string       `json:"name,omitempty"`
	State    string       `json:"state"`
	Version  string       `json:"version,omitempty"`
	Actions  []string     `json:"actions,omitempty"`
	Writable bool         `json:"writable,omitempty"`
	// Technical marks a detail, such as signal strength, that is only listed
	// when a search asks for it. These come last in an inventory.
	Technical bool `json:"technical,omitempty"`
}

func (r Resource) Valid() bool {
	if r.Meeting != nil && (!strings.HasPrefix(r.ID, "calendar:") || !r.Meeting.Valid()) {
		return false
	}
	if r.Thread != "" && (!strings.HasPrefix(r.ID, "mail:") || !label(r.Thread)) {
		return false
	}
	if r.Booking != nil && !r.Booking.Valid(r.ID) {
		return false
	}
	if len(strings.Join(r.Actions, ",")) > 320 || len(r.Actions) > 0 && !r.Writable {
		return false
	}
	for _, name := range r.Actions {
		if !label(name) {
			return false
		}
	}
	return (r.DeviceClass == "" || ValidName(r.DeviceClass)) && label(r.ID) && (r.Name == "" || label(r.Name)) && label(r.State) && label(r.Version)
}

// Account identifies the delegated principal, including the tenant.
type Account struct {
	Context   AccountContext `json:"context,omitzero"`
	Label     string         `json:"label,omitempty"`
	Resources []Resource     `json:"resources,omitempty"`
	ID        string         `json:"id"`
	User      string         `json:"user"`
}

func (a Account) Valid() bool {
	if !a.Context.Valid() || a.Label != "" && !agenttools.Text(a.Label, 64) || !ValidName(a.ID) || !label(a.User) {
		return false
	}
	seen := make(map[string]bool)
	for _, r := range a.Resources {
		if !r.Valid() || seen[r.ID] {
			return false
		}
		seen[r.ID] = true
	}
	return true
}

// Search returns only one page from the exact inventory captured at claim.
func (a Account) Search(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	return a.SearchNamed(q, nil)
}

// SearchNamed expands local aliases without changing any source value, ID or capability.
func (a Account) SearchNamed(q turn.SnapshotQuery, names map[string][]string) (turn.SnapshotPage, error) {
	var page turn.SnapshotPage
	if q.Offset < 0 || len(q.Query) > 160 {
		return page, errors.New("invalid entity search")
	}
	provider := agenttools.Provider(a.ID)
	account := ""
	if a.ID != provider {
		account = strings.TrimSpace(a.Label + " " + a.User)
	}
	query := strings.ToLower(strings.ReplaceAll(q.Query, "_", " "))
	var alternatives [][]string
	if provider == "homeassistant" {
		for part := range strings.SplitSeq(query, "|") {
			if terms := strings.Fields(part); len(terms) > 0 {
				alternatives = append(alternatives, terms)
			}
		}
		if len(alternatives) == 0 && strings.TrimSpace(query) != "" {
			return page, errors.New("empty alternatives")
		}
	} else if terms := strings.Fields(query); len(terms) > 0 {
		alternatives = append(alternatives, terms)
	}
	if provider != "google" && len(alternatives) == 0 && q.Offset == 0 {
		page.Overview = make(map[string]map[string]int)
	}
	var key []byte
	for i := range a.Resources {
		r := &a.Resources[i]
		if r.Technical && len(alternatives) == 0 {
			page.Technical++
			continue
		}
		if page.Overview != nil {
			countHomeState(page.Overview, *r)
			if r.DeviceClass != "" && provider == "homeassistant" {
				if page.Classes == nil {
					page.Classes = map[string]int{}
				}
				if page.Classes[r.DeviceClass] > 0 || len(page.Classes) < 100 {
					page.Classes[r.DeviceClass]++
				}
			}
		}
		if len(alternatives) > 0 {
			key = appendTerms(key[:0], account)
			key = appendTerms(key, r.ID)
			key = appendTerms(key, r.State)
			key = appendTerms(key, r.DeviceClass)
			key = appendTerms(key, r.Name)
			for _, alias := range names[r.ID] {
				key = appendTerms(key, alias)
			}
			if !slices.ContainsFunc(alternatives, func(terms []string) bool {
				return !slices.ContainsFunc(terms, func(word string) bool { return !bytes.Contains(key, []byte(word)) })
			}) {
				continue
			}
		}
		page.Total++
		if page.Total <= q.Offset || len(page.Entities) >= 20 {
			continue
		}
		known := names[r.ID]
		if r.Name != "" {
			known = append([]string{r.Name}, known...)
		}
		page.Entities = append(page.Entities, turn.SnapshotItem{ID: r.ID, State: r.State, DeviceClass: r.DeviceClass, Names: known, Writable: r.Writable, Actions: r.Actions})
	}
	if q.Offset+len(page.Entities) < page.Total {
		page.Next = q.Offset + len(page.Entities)
	}
	return page, nil
}

// Search terms cannot cross a field or an underscore. Reuse one buffer
// per search without retaining any normalized account data.
func appendTerms(dst []byte, field string) []byte {
	for _, r := range field {
		switch {
		case r == '_':
			dst = append(dst, ' ')
		case 'A' <= r && r <= 'Z':
			dst = append(dst, byte(r+'a'-'A'))
		case r < utf8.RuneSelf:
			dst = append(dst, byte(r))
		default:
			dst = utf8.AppendRune(dst, unicode.ToLower(r))
		}
	}
	return append(dst, ' ')
}

// Keep this bounded even when a home has thousands of unique sensor values.
// Detailed observations and write targets still require a matching page.
func countHomeState(counts map[string]map[string]int, r Resource) {
	domain, _, _ := strings.Cut(r.ID, ".")
	switch domain {
	case "light", "switch", "climate", "cover", "fan", "lock", "media_player",
		"alarm_control_panel", "alert", "siren", "binary_sensor", "sensor", "update",
		"vacuum", "valve", "water_heater", "humidifier", "repair":
	default:
		domain = "other"
	}
	if counts[domain] == nil {
		counts[domain] = make(map[string]int)
	}
	counts[domain]["total"]++
	state, _, _ := strings.Cut(r.State, " (")
	switch state {
	case "on", "off", "open", "closed", "locked", "unlocked", "playing", "paused",
		"triggered", "cool", "heat", "auto", "unavailable", "unknown":
		counts[domain][state]++
	}
}

func label(s string) bool {
	return utf8.ValidString(s) && len(s) <= 160 && strings.TrimSpace(s) != "" && !strings.ContainsFunc(s, unicode.IsControl) && !strings.ContainsAny(s, "\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069")
}

// Observation identifies one condition in an account snapshot. ID is stable
// across retries even if the adapter repacks it with different neighbors.
type Observation struct {
	Sample  *Sample `json:"sample,omitempty"`
	Related string  `json:"related,omitempty"`
	// Critical requests an immediate, isolated agent wake. It grants no
	// notification, tool or write permission. Never derive it from free text.
	Critical bool      `json:"critical,omitempty"`
	Priority bool      `json:"priority,omitempty"`
	ID       string    `json:"id"`
	Resource string    `json:"resource"`
	Version  string    `json:"version"`
	At       time.Time `json:"at"`
	Text     string    `json:"text"`
	// Later marks a change that nobody expects the owner to react to soon.
	Later bool `json:"later,omitempty"`
	// Settled marks a change that the owner made themselves, such as a merge.
	Settled bool `json:"settled,omitempty"`
	// Previous is set only from the server's own stored inventory.
	Previous string `json:"-"`
	// Origin is set only by the server's own gateway, never by an adapter.
	Origin Origin `json:"-"`
}

// Origin says where the owner can open an event and whom it was meant for. It
// is evidence for relevance and grants no access.
type Origin struct {
	Link     string `json:"link,omitempty"`
	Audience string `json:"audience,omitempty"`
	Earlier  []Said `json:"earlier,omitempty"`
}

// Said is a message from before an event in the same conversation. It explains
// the event and is never one itself.
type Said struct {
	From string `json:"from,omitempty"`
	Ago  string `json:"ago,omitempty"`
	Text string `json:"text"`
}

// An empty audience is unknown.
const (
	AudienceDirect = "direct" // sent to the owner, or about something they wrote
	AudienceThread = "thread" // a conversation the owner takes part in
	AudienceOthers = "others" // between other people
)

// Clean drops anything but a message on a Slack workspace or a T3 Code thread.
func (o Origin) Clean() Origin {
	u, err := url.Parse(o.Link)
	if err != nil || len(o.Link) > 320 || u.Scheme != "https" || u.User != nil || u.Port() != "" || (!strings.HasSuffix(u.Host, ".slack.com") || !strings.HasPrefix(u.Path, "/archives/")) && (u.Host != "app.t3.codes" || !strings.HasPrefix(u.Path, "/threads/")) || strings.ContainsAny(o.Link, " ()<>[]\"\n") {
		o.Link = ""
	}
	if o.Audience != AudienceDirect && o.Audience != AudienceThread && o.Audience != AudienceOthers {
		o.Audience = ""
	}
	var earlier []Said
	for _, s := range o.Earlier[:min(5, len(o.Earlier))] {
		if s.Text != "" && len(s.From) <= 240 && len(s.Ago) <= 16 && len(s.Text) <= 640 && !strings.ContainsRune(s.From+s.Ago+s.Text, 0) && utf8.ValidString(s.From+s.Ago+s.Text) {
			earlier = append(earlier, s)
		}
	}
	o.Earlier = earlier
	return o
}

const BatchLimit = 12

// EarlierChange starts the first change of a device in a text that is about a
// later one, such as the opening of a door that is shut again.
const EarlierChange = " Before that: "

// Event contains evidence for an isolated check. Only acknowledge an
// upstream cursor after Publish succeeds.
type Event struct {
	// Only for standalone events. Batches mark individual observations.
	Critical bool          `json:"critical,omitempty"`
	Items    []Observation `json:"items,omitempty"`
	ID       string        `json:"id"`
	Text     string        `json:"text"`
}

func (e Event) Valid() bool {
	if e.Critical && len(e.Items) > 0 || len(e.Items) > BatchLimit {
		return false
	}
	seen := make(map[string]bool)
	for _, o := range e.Items {
		if o.Sample != nil && !o.Sample.Valid() || o.Related != "" && (!label(o.Related) || len(o.Related) > 64) {
			return false
		}
		if !label(o.ID) || !label(o.Resource) || !label(o.Version) || o.At.IsZero() || seen[o.ID] || strings.TrimSpace(o.Text) == "" || strings.ContainsRune(o.Text, 0) || !utf8.ValidString(o.Text) {
			return false
		}
		seen[o.ID] = true
	}
	if len(e.Items) > 0 {
		data, err := json.Marshal(e.Items)
		if err != nil || len(data) > 12<<10 {
			return false
		}
	}
	raw, err := json.Marshal(e.Text)
	return err == nil && len(raw) <= 10000 && label(e.ID) && len(e.Text) <= 8192 && strings.TrimSpace(e.Text) != "" && !strings.ContainsRune(e.Text, 0) && utf8.ValidString(e.Text)
}

type Write struct {
	Digest      string    `json:"digest"`
	Binding     Binding   `json:"binding"`
	Version     string    `json:"version,omitempty"`
	ID          string    `json:"id"`
	Operation   string    `json:"operation"`
	Destination string    `json:"destination"`
	Title       string    `json:"title,omitempty"`
	Body        string    `json:"body"`
	Deadline    time.Time `json:"deadline"`
}
type Receipt struct {
	Reason   string `json:"reason,omitempty"`
	Observed string `json:"observed,omitempty"`
	ID       string `json:"id"`
	Outcome  string `json:"outcome"` // completed, failed (definite refusal), or unknown
}

// Edges preserve short transitions between two snapshots for explicitly
// watched entities. The worker never infers continuity across a reported gap.
type WatchEdge struct {
	ID     string    `json:"id"`
	Before string    `json:"before"`
	After  string    `json:"after"`
	At     time.Time `json:"at"`
}

const EdgeLimit = 256

func (e WatchEdge) Valid(now time.Time) bool {
	return label(e.ID) && label(e.Before) && label(e.After) && !e.At.IsZero() && !e.At.After(now.Add(time.Minute))
}

type Call struct {
	Reports  map[string]time.Time `json:"reports,omitempty"`
	Edges    []WatchEdge          `json:"edges,omitempty"`
	Captured time.Time            `json:"captured,omitzero"`
	// Covered means Edges holds every change since then, for example from the
	// provider's history after a reconnect. Watches can continue across it.
	Covered   time.Time `json:"covered,omitzero"`
	Resume    bool      `json:"resume,omitempty"`
	Read      *Read     `json:"read,omitempty"`
	Heartbeat bool      `json:"heartbeat,omitempty"`
	// Partial means that Resources only holds what watches need. The stored
	// inventory stays.
	Partial bool `json:"partial,omitempty"`
	// Withdrawn names resources whose waiting events must not be used any
	// more, because the owner no longer shares them.
	Withdrawn []string `json:"withdrawn,omitempty"`
	Gap       string   `json:"gap,omitempty"`
	Account   Account  `json:"account"`
	Event     *Event   `json:"event,omitempty"`
}
type Result struct {
	Watched map[string][]string `json:"watched,omitzero"`
	// Waiting names the resources with events that no check has used yet.
	Waiting    []string    `json:"waiting,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	OK         bool        `json:"ok"`
}

var ErrRetired = errors.New("retired connector account")

type Exchange func(context.Context, Call) (Result, error)

type Client struct {
	Account  Account
	Exchange Exchange
}

func (c Client) Publish(ctx context.Context, event Event) error {
	if !event.Valid() || c.Exchange == nil || !c.Account.Valid() {
		return errors.New("invalid connector event")
	}
	r, err := c.Exchange(ctx, Call{Account: c.Account, Event: &event})
	if err == nil && !r.OK {
		return errors.New("connector event not acknowledged")
	}
	return err
}
