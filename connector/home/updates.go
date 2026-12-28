package home

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/connector"
)

// Bits of supported_features on an update entity.
const (
	updateInstall = 1 << iota
	updateVersion
	updateProgress
	updateBackup
	updateNotes
)

type update struct {
	ID         string `json:"entity_id"`
	State      string `json:"state"`
	Attributes struct {
		Name      string   `json:"friendly_name"`
		Title     string   `json:"title"`
		Installed string   `json:"installed_version"`
		Latest    string   `json:"latest_version"`
		Skipped   string   `json:"skipped_version"`
		Summary   string   `json:"release_summary"`
		URL       string   `json:"release_url"`
		Progress  any      `json:"in_progress"`
		Percent   *float64 `json:"update_percentage"`
		Features  int      `json:"supported_features"`
	} `json:"attributes"`
}

func (u update) can(feature int) bool { return u.Attributes.Features&feature != 0 }
func (u update) label() string {
	return cmp.Or(u.Attributes.Title, u.Attributes.Name, u.ID)
}

// busy reports a running installation. Older integrations send a percentage.
func (u update) busy() bool {
	switch v := u.Attributes.Progress.(type) {
	case bool:
		return v
	case float64:
		return true
	}
	return false
}

// open means there is another version that could be installed, even if the
// owner skipped it.
func (u update) open() bool {
	a := u.Attributes
	return available(u.State) && a.Latest != "" && a.Latest != a.Installed && (u.State == "on" || a.Skipped != "")
}

func (s *session) updates(ctx context.Context) ([]update, error) {
	var all []update
	if err := s.call(ctx, "get_states", nil, &all); err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(u update) bool { return !strings.HasPrefix(u.ID, "update.") || !ValidDevice(u.ID) })
	slices.SortFunc(all, func(a, b update) int { return strings.Compare(a.ID, b.ID) })
	return all, nil
}

func (s *session) update(ctx context.Context, id string) (update, error) {
	all, err := s.updates(ctx)
	if err != nil {
		return update{}, err
	}
	i := slices.IndexFunc(all, func(u update) bool { return u.ID == id })
	if i < 0 {
		return update{}, ErrRequest
	}
	return all[i], nil
}

// withUpdates keeps the IDs of updates. Their feature shares all of them.
func (r scrubber) withUpdates() scrubber {
	visible := map[string]bool{}
	for id := range r.known {
		visible[id] = r.visible[id] || strings.HasPrefix(id, "update.")
	}
	return scrubber{r.known, visible}
}

func (c *Client) listUpdates(ctx context.Context, s *session, _ arguments, _ *time.Location) (any, error) {
	all, err := s.updates(ctx)
	if err != nil {
		return nil, err
	}
	scrub, _, err := c.scrubber(ctx, s)
	if err != nil {
		return nil, err
	}
	scrub = scrub.withUpdates()
	type item struct {
		ID        string   `json:"update"`
		Name      string   `json:"name"`
		Title     string   `json:"title,omitempty"`
		Installed string   `json:"installed"`
		Version   string   `json:"version"`
		Skipped   bool     `json:"skipped,omitzero"`
		Busy      bool     `json:"installing,omitzero"`
		Percent   *float64 `json:"percent,omitempty"`
		Install   bool     `json:"canInstall"`
		Backup    bool     `json:"offersBackup"`
		// Exact is false if Home Assistant installs whatever is newest then.
		Exact   bool   `json:"installsExactVersion"`
		Summary string `json:"summary,omitempty"`
		URL     string `json:"releaseUrl,omitempty"`
	}
	out := struct {
		Updates []item `json:"updates"`
		Current int    `json:"upToDate"`
		Unknown int    `json:"unavailable,omitzero"`
		Omitted int    `json:"omitted,omitzero"`
		Note    string `json:"note,omitempty"`
	}{Updates: []item{}}
	for _, u := range all {
		a := u.Attributes
		switch {
		case u.open() || u.busy():
			out.Updates = append(out.Updates, item{u.ID, scrub.text(cmp.Or(a.Name, u.ID), 100), scrub.text(a.Title, 100), clip(a.Installed, 64), clip(a.Latest, 64), a.Skipped != "" && a.Skipped == a.Latest, u.busy(), a.Percent, u.can(updateInstall) && !u.busy(), u.can(updateBackup), u.can(updateVersion), scrub.text(a.Summary, 600), scrub.text(a.URL, 300)})
		case !available(u.State):
			out.Unknown++
		default:
			out.Current++
		}
	}
	if !s.admin {
		out.Note = "The connected token has no administrator rights, so Home Assistant refuses full release notes and installations."
	}
	out.Updates, out.Omitted = fit(out.Updates, answerLimit)
	return out, nil
}

func (c *Client) readNotes(ctx context.Context, s *session, in arguments, _ *time.Location) (any, error) {
	u, err := s.update(ctx, in["update"])
	if err != nil {
		return nil, err
	}
	scrub, _, err := c.scrubber(ctx, s)
	if err != nil {
		return nil, err
	}
	a := u.Attributes
	out := struct {
		ID        string   `json:"update"`
		Name      string   `json:"name"`
		Installed string   `json:"installed"`
		Version   string   `json:"version"`
		Notes     string   `json:"notes,omitempty"`
		Warnings  []string `json:"warnings,omitempty"`
		Summary   string   `json:"summary,omitempty"`
		URL       string   `json:"releaseUrl,omitempty"`
		Note      string   `json:"note,omitempty"`
	}{ID: u.ID, Name: scrub.text(u.label(), 100), Installed: clip(a.Installed, 64), Version: clip(a.Latest, 64), Summary: scrub.text(a.Summary, 1000), URL: scrub.text(a.URL, 300)}
	if !u.can(updateNotes) {
		out.Note = "This update has no full release notes in Home Assistant. Its link can have more."
		return out, nil
	}
	var page struct {
		Notes    string `json:"release_notes"`
		Messages []struct {
			Message string `json:"message"`
		} `json:"messages"`
	}
	switch err := s.adminCall(ctx, "update/release_notes", map[string]any{"entity_id": u.ID}, &page); err {
	case nil:
		out.Notes = scrub.text(page.Notes, answerLimit/2)
		for _, m := range page.Messages[:min(len(page.Messages), 10)] {
			out.Warnings = append(out.Warnings, scrub.text(m.Message, 400))
		}
	case ErrAdmin:
		out.Note = "Home Assistant only gives the full release notes to an administrator’s token."
	case ErrRejected:
		out.Note = "Home Assistant could not load the full release notes."
	default:
		return nil, err
	}
	return out, nil
}

func (c *Client) planUpdate(ctx context.Context, s *session, in arguments) (plan, error) {
	if !s.admin {
		return plan{}, ErrAdmin
	}
	u, err := s.update(ctx, in["update"])
	if err != nil {
		return plan{}, err
	}
	a := u.Attributes
	backup := u.can(updateBackup)
	switch in["backup"] {
	case "", "true":
		// Asking for a backup nobody makes must not look like one.
		if in["backup"] == "true" && !backup {
			return plan{}, ErrRequest
		}
	case "false":
		backup = false
	default:
		return plan{}, ErrRequest
	}
	if !u.open() || u.busy() || !u.can(updateInstall) || in["version"] != a.Latest || !validName(a.Latest) {
		return plan{}, ErrRequest
	}
	what, version := "Home Assistant installs this version now.", a.Latest
	if !u.can(updateVersion) {
		what = "Home Assistant installs whatever version is newest at that moment. That can be a newer one than shown here, because this update does not accept a version."
		version += " or newer"
	}
	p := plan{Title: "Install update", Destructive: true, Subject: u.label(),
		Effect: what + " It, the app or the device can restart and be unavailable for a while. Home Assistant cannot undo an update without a backup."}
	p.add("Update", clip(u.label(), 200))
	if a.Name != u.label() {
		p.add("Device", clip(a.Name, 200))
	}
	p.add("ID", u.ID)
	p.add("Installed now", cmp.Or(clip(a.Installed, 64), "Unknown"))
	p.add("New version", version)
	switch {
	case backup:
		p.add("Backup first", "Yes")
	case u.can(updateBackup):
		p.add("Backup first", "No, although this update offers one")
	default:
		p.add("Backup first", "No, this update does not offer one")
	}
	p.add("Release summary", clip(a.Summary, 1000))
	p.add("Release notes", clip(a.URL, 300))
	p.State = hash(u.ID, u.label(), a.Installed, a.Latest, a.Summary, a.URL, fmt.Sprint(a.Features, backup))
	p.run = func(ctx context.Context, s *session) connector.Receipt { return c.install(ctx, s, u, backup) }
	return p, nil
}

// An installation can take many minutes. Wait only until it is clearly
// running, so a short one still gets a final answer. Tests wait less.
var installPoll, installStart, installWait = time.Second, 5 * time.Second, 20 * time.Second

func (c *Client) install(ctx context.Context, s *session, u update, backup bool) connector.Receipt {
	unknown := connector.Receipt{Outcome: "unknown", Reason: "unconfirmed"}
	data := map[string]any{}
	if u.can(updateBackup) {
		data["backup"] = backup
	}
	if u.can(updateVersion) {
		// Pin what the owner saw, should a newer one appear this second.
		data["version"] = u.Attributes.Latest
	}
	id, err := s.request(ctx, "call_service", map[string]any{"domain": "update", "service": "install", "target": map[string]string{"entity_id": u.ID}, "service_data": data})
	if err != nil {
		return unknown
	}
	ctx, cancel := context.WithTimeout(ctx, installWait)
	defer cancel()
	installed := func(now update) bool {
		if u.can(updateVersion) {
			return now.Attributes.Installed == u.Attributes.Latest
		}
		return now.Attributes.Installed != "" && now.Attributes.Installed != u.Attributes.Installed
	}
	// Home Assistant answers only when the installation ends, and it goes on if
	// this connection does not.
	answer := make(chan *bool, 1)
	go func() {
		for {
			f, err := s.read(ctx)
			if err != nil {
				answer <- nil
				return
			}
			if f.ID == id && f.Type == "result" {
				answer <- f.Success
				return
			}
		}
	}()
	started := time.Now()
	ticker := time.NewTicker(installPoll)
	defer ticker.Stop()
	// Home Assistant can finish before the new version shows. Remember that and
	// keep looking.
	ended, version := false, u.Attributes.Installed
	for {
		select {
		case <-ctx.Done():
			if ended {
				return connector.Receipt{Outcome: "completed", Reason: "accepted", Observed: "still reports " + clip(cmp.Or(version, "no version"), 64)}
			}
			return unknown
		case ok := <-answer:
			if ok != nil && !*ok {
				// It may have failed halfway. Never call that unchanged.
				return unknown
			}
			answer, ended = nil, ended || ok != nil
		case <-ticker.C:
		}
		now, err := c.updateState(ctx, u.ID)
		if err != nil {
			continue // Home Assistant can restart for its own update
		}
		version = now.Attributes.Installed
		if installed(now) && !now.busy() {
			observed := "installed " + clip(version, 64)
			if version != u.Attributes.Latest {
				observed += " instead of " + u.Attributes.Latest + ", which was the newest when the owner approved"
			}
			return connector.Receipt{Outcome: "completed", Reason: "verified", Observed: observed}
		}
		if now.busy() && time.Since(started) > installStart {
			return connector.Receipt{Outcome: "completed", Reason: "started", Observed: "installing, not finished yet"}
		}
	}
}

// updateState asks for one entity, since a whole home is large to poll.
func (c *Client) updateState(ctx context.Context, id string) (update, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if c.refused.Load() {
		return update{}, ErrSignIn
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/states/"+id, nil)
	if err != nil {
		return update{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	res, err := c.http.Do(req)
	if err != nil {
		return update{}, ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusUnauthorized {
		c.refused.Store(true)
	}
	var u update
	if res.StatusCode != http.StatusOK || json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &u) != nil || u.ID != id {
		return update{}, ErrUnavailable
	}
	return u, nil
}
