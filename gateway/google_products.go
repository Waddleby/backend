package gateway

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"

	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
)

var googleProducts = []string{"gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides"}

func googleService(service string) bool { return slices.Contains(googleProducts, service) }
func callbackFor(service string) string {
	if googleService(service) {
		return callbackPath
	}
	return "/oauth/" + service + "/callback"
}
func (c *Service) accountDir(service string) string {
	if daily.Known(service) {
		return filepath.Join(c.policyDir(), service)
	}
	if googleService(service) {
		return filepath.Join(c.Root, "google", "services", service)
	}
	return filepath.Join(c.Root, service)
}

const scopePrefix = "https://www.googleapis.com/auth/"

func productScopes(product string, e settings.Entry) []string {
	var scopes []string
	switch product {
	case "docs", "sheets", "slides":
		scope := editorScopes[product]
		if !e.Write {
			scope += ".readonly"
		}
		scopes = []string{scope}
	case "tasks":
		scopes = []string{"tasks.readonly"}
		if e.Write {
			scopes = []string{"tasks"}
		}
	case "contacts":
		scopes = []string{"contacts.readonly"}
		if e.OtherContacts {
			scopes = append(scopes, "contacts.other.readonly")
		}
		if e.Directory {
			scopes = append(scopes, "directory.readonly")
		}
	case "meet":
		scopes = []string{"meetings.space.readonly"}
	case "gmail":
		if e.Write {
			scopes = append(scopes, "gmail.modify")
		} else {
			scopes = append(scopes, "gmail.readonly")
		}
		if e.Filters {
			scopes = append(scopes, "gmail.settings.basic")
		}
	case "calendar":
		scopes = []string{"calendar.calendarlist.readonly", "calendar.events.freebusy"}
		if e.Write {
			scopes = append(scopes, "calendar.events")
		} else {
			scopes = append(scopes, "calendar.events.readonly")
		}
	case "drive":
		scopes = []string{"drive.readonly"}
		if e.Write {
			scopes = append(scopes, "drive.file")
		}
	}
	for i := range scopes {
		scopes[i] = scopePrefix + scopes[i]
	}
	return scopes
}

// Recheck OAuth scope on every invocation, including after a local approval.
func (t target) restriction(tool mcpclient.Tool) string {
	return t.restrictions()(tool)
}

func (t target) restrictions() func(mcpclient.Tool) string {
	if !googleService(t.Service) {
		return func(mcpclient.Tool) string { return "" }
	}
	var g grant
	if json.Unmarshal([]byte(t.Token), &g) != nil {
		return func(mcpclient.Tool) string { return "Reconnect account" }
	}
	return func(tool mcpclient.Tool) string { return t.googleRestriction(tool, g) }
}

func (t target) googleRestriction(tool mcpclient.Tool, g grant) string {
	has := func(s string) bool { return slices.Contains(g.Scopes, scopePrefix+s) }
	switch t.Service {
	case "docs", "sheets", "slides":
		scope := editorScopes[t.Service]
		if !has(scope) && !has(scope+".readonly") {
			return "Reconnect account"
		}
		if !t.read(tool) && (!t.Entry.Write || !has(scope)) {
			return "Enable editing"
		}
	case "tasks":
		if !has("tasks") && !has("tasks.readonly") {
			return "Reconnect account"
		}
		if !t.read(tool) && (!t.Entry.Write || !has("tasks")) {
			return "Enable task management"
		}
	case "contacts":
		if !has("contacts.readonly") {
			return "Reconnect account"
		}
		if tool.Name == "search_other_contacts" && (!t.Entry.OtherContacts || !has("contacts.other.readonly")) {
			return "Enable Other Contacts"
		}
		if tool.Name == "search_directory" && (!t.Entry.Directory || !has("directory.readonly")) {
			return "Enable Workspace directory"
		}
	case "meet":
		if !has("meetings.space.readonly") {
			return "Reconnect account"
		}
	case "gmail":
		switch tool.Name {
		case "list_filters", "create_filter":
			if !has("gmail.settings.basic") {
				return "Enable mail filters"
			}
			return ""
		case "send_message", "reply":
			if has("gmail.send") {
				return ""
			}
		}
		if t.read(tool) && !has("gmail.readonly") && !has("gmail.modify") {
			return "Reconnect account"
		}
		if !t.read(tool) && !has("gmail.modify") {
			return "Enable mail management"
		}
	case "calendar":
		if tool.Name == "list_calendars" && !has("calendar.calendarlist.readonly") || tool.Name == "suggest_time" && !has("calendar.events.freebusy") {
			return "Sign in again for calendar access"
		}
		if tool.Name != "list_calendars" && tool.Name != "suggest_time" && t.read(tool) && !has("calendar.events.readonly") && !has("calendar.events") {
			return "Reconnect account"
		}
		if !t.read(tool) && !has("calendar.events") {
			return "Enable event management"
		}
	case "drive":
		if t.read(tool) && !has("drive.readonly") {
			return "Reconnect account"
		}
		if !t.read(tool) && !has("drive.file") {
			return "Enable file management"
		}
	}
	return ""
}

// PrepareGoogle transfers existing choices only for an exact account binding.
// No endpoint from a stored policy is ever used for dispatch.
func (c *Service) PrepareGoogle() error {
	if slices.Contains(c.apps.unmounted, "google") {
		return nil
	}
	for _, service := range googleProducts {
		if err := os.MkdirAll(c.accountDir(service), 0700); err != nil {
			return err
		}
		file, err := settings.Read[settings.File](c.accountDir(service), "config")
		if err != nil {
			return err
		}
		for _, e := range file.Entries {
			t := googleTarget(service, e)
			key := "permissions-" + t.ID
			p, err := settings.Read[policy](c.policyDir(), key)
			if err != nil {
				return err
			}
			if p.Rev == "" || p.Binding == t.binding() {
				continue
			}
			old := t
			old.URL = "https://" + service + "mcp.googleapis.com/mcp/v1"
			if p.Binding != old.binding() {
				continue
			}
			p.Binding = t.binding()
			if err := settings.Save(c.policyDir(), key, googlePolicy(t, p)); err != nil {
				return err
			}
		}
	}
	return nil
}

func googleTarget(service string, e settings.Entry) target {
	return target{ID: e.ID + "." + service, Name: e.Name, Service: service, Token: e.Token, Entry: e, URL: map[string]string{"gmail": mailBase, "drive": driveBase, "meet": meetBase, "contacts": peopleBase, "docs": docsBase, "sheets": sheetsBase, "slides": slidesBase, "tasks": tasksBase, "calendar": calendarBase}[service]}
}
