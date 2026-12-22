package gateway

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func TestContactPermissionsAndLinks(t *testing.T) {
	c, mux := testServer(t)
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	e := settings.Entry{ID: "google_aaaaaaaaaaaaaaaa", Name: "Book", GrantID: "first", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/contacts.readonly"]}`}
	save := func(key string, v settings.Entry) {
		t.Helper()
		if err := settings.Save(c.accountDir(key), "config", settings.File{Entries: []settings.Entry{v}}); err != nil {
			t.Fatal(err)
		}
	}
	save("contacts", e)
	gmail := settings.Entry{ID: "google_bbbbbbbbbbbbbbbb", Name: "Mail", GrantID: "second", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/gmail.readonly"]}`}
	save("gmail", gmail)
	c.oauth.items = map[string]*oauth2.Token{e.ID: {AccessToken: "fixture", RefreshToken: "offline"}}
	scopes := productScopes("contacts", settings.Entry{OtherContacts: true, Directory: true})
	if !slices.Equal(scopes, []string{scopePrefix + "contacts.readonly", scopePrefix + "contacts.other.readonly", scopePrefix + "directory.readonly"}) || len(productScopes("contacts", e)) != 1 {
		t.Fatal("unexpected contact scopes")
	}
	calls := 0
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "people.googleapis.com" || r.URL.Path != "/v1/people:searchContacts" || r.Method != "GET" || r.URL.Query().Get("readMask") != "names,emailAddresses,organizations" || (r.URL.Query().Get("query") == "") != (calls%2 == 1) {
			t.Fatal("wrong contact search")
		}
		out := `{"results":[{"person":{"resourceName":"people/c123","names":[{"displayName":"Robin Example"}],"emailAddresses":[{"value":"robin@example.org"}],"biographies":[{"value":"hidden"}]}}]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(out)), Header: http.Header{}}, nil
	})
	book := e.ID + ".contacts"
	account := gmail.ID + ".gmail"
	request := func(v peopleEdit, status int) map[string]any {
		t.Helper()
		v.Book = book
		body, _ := encode(v)
		r := httptest.NewRequest("POST", "https://example.org/v1/settings/people", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if status != 401 {
			r.Header.Set("Authorization", "Bearer fixture-session")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "hidden") || strings.Contains(w.Body.String(), "offline") {
			t.Fatalf("wrong response %d expected %d", w.Code, status)
		}
		var state map[string]any
		if status == 200 && json.Unmarshal(w.Body.Bytes(), &state) != nil {
			t.Fatal("invalid response")
		}
		return state
	}
	scope := turn.Scope{Topic: "example"}
	for _, tool := range []string{"search_directory", "search_other_contacts"} {
		if _, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: book, Tool: tool, Arguments: `{"query":"Rob"}`}); err == nil {
			t.Fatal("optional access")
		}
	}
	request(peopleEdit{Action: "search", Query: "Rob"}, 401)
	if calls != 0 {
		t.Fatal("unauthorized contact read")
	}
	state := request(peopleEdit{Action: "search", Query: "Rob"}, 200)
	if calls != 2 || len(state["contacts"].([]any)) != 1 {
		t.Fatal("warmup or projected result missing")
	}
	dst, policy, err := c.lookup(account)
	if err != nil {
		t.Fatal(err)
	}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: "search_threads"}
	const mail = `{"threads":[{"from":"Robin <ROBIN@example.org>","subject":"other@example.org"}]}`
	if c.recognize(scope, dst, policy, q, mail) != mail {
		t.Fatal("automatic merge")
	}
	edit := peopleEdit{Action: "link", Rev: state["rev"].(string), Account: account, Contact: "c123", Key: "robin@example.org"}
	request(edit, 204)
	request(edit, 409)
	if !strings.Contains(c.recognize(scope, dst, policy, q, mail), "Robin Example") {
		t.Fatal("missing hint")
	}
	if c.recognize(turn.Scope{Scheduled: true, Topic: "main"}, dst, policy, q, mail) != mail {
		t.Fatal("scheduled scope expanded")
	}
	untrusted := `{"threads":[{"from":"Robin <other@example.org>","subject":"robin@example.org"}]}`
	if c.recognize(scope, dst, policy, q, untrusted) != untrusted {
		t.Fatal("matched by name or subject")
	}
	stale := dst
	stale.Entry.GrantID = "replacement"
	if c.recognize(scope, stale, policy, q, mail) != mail {
		t.Fatal("grant changed")
	}
	result, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: book, Tool: "search_contacts", Arguments: `{"query":"Rob"}`})
	if err != nil || !strings.Contains(result, "recognizedPeople") || !strings.Contains(result, account) {
		t.Fatal("missing reverse recognition", err)
	}
	state = request(peopleEdit{Action: "list"}, 200)
	id := state["links"].([]any)[0].(map[string]any)["id"].(string)
	request(peopleEdit{Action: "remove", Rev: state["rev"].(string), ID: id}, 204)
	if c.recognize(scope, dst, policy, q, mail) != mail {
		t.Fatal("unlink failed")
	}
}

func TestStructuredIdentifiersOnly(t *testing.T) {
	for _, v := range [][4]string{
		{"calendar", "get_event", `{"attendees":[{"email":"A@example.org"}],"description":"b@example.org"}`, "a@example.org"},
		{"slack", "slack_read_channel", `{"messages":[{"user_id":"U123","text":"U456"}]}`, "U123"},
		{"github", "issue_read", `{"user":{"login":"Robin"},"body":"@not-them"}`, "robin"},
		{"linear", "ListIssues", `{"issues":[{"id":"i-1","assignee":{"id":"a-1"},"description":"b-2"}]}`, "a-1"},
		{"linear", "RetrieveEntities", `{"entities":[{"entityName":"User","id":"a-1"},{"entityName":"Issue","id":"i-1","title":"b-2"}]}`, "a-1"},
	} {
		if got := readIdentities(v[0], v[1], v[2]); !slices.Equal(got, []string{v[3]}) {
			t.Fatalf("%s: %v", v[0], got)
		}
	}
}

func TestOptionalPeopleCollections(t *testing.T) {
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	warm := 0
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		out := ""
		switch r.URL.Path {
		case "/v1/people:searchDirectoryPeople":
			if len(r.URL.Query()["sources"]) != 2 {
				t.Fatal("missing directory source")
			}
			out = `{"people":[{"resourceName":"people/d7","names":[{"displayName":"Directory person"}]}]}`
		case "/v1/otherContacts:search":
			if r.URL.Query().Get("query") == "" {
				warm++
			}
			if strings.Contains(r.URL.Query().Get("readMask"), "organizations") {
				t.Fatal("invalid other contact mask")
			}
			out = `{"results":[{"person":{"resourceName":"otherContacts/o1","names":[{"displayName":"Other person"}]}}]}`
		case "/v1/people/c1":
			out = `{"resourceName":"people/c1","names":[{"displayName":"Saved person"}],"phoneNumbers":[{"value":"not for the model"}]}`
		default:
			t.Fatal("unexpected operation")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(out))}, nil
	})
	g := googleReader{token: "test", current: func() bool { return true }}
	for name, expected := range map[string]string{"get_contact": "Saved person", "search_directory": "Directory person", "search_other_contacts": "Other person"} {
		args := `{"query":"person"}`
		if name == "get_contact" {
			args = `{"contactId":"c1"}`
		}
		out, err := g.google(t.Context(), "contacts", name, args, "")
		if err != nil || !strings.Contains(out, expected) || strings.Contains(out, "not for the model") || strings.Contains(out, "resourceName") || strings.Contains(out, "contactId") != (name == "get_contact") {
			t.Fatal(name, err, out)
		}
	}
	if warm != 1 {
		t.Fatal("other contacts warmup missing")
	}
}

func TestContactsConsentForm(t *testing.T) {
	c, mux := testServer(t)
	var err error
	c.Google, err = googleClient("client", "secret", "https://console.example"+callbackPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	if !settings.Definition("contacts").Valid() {
		t.Fatal("bad Contacts form")
	}
	for _, extra := range []bool{false, true} {
		res := send(t, mux, "fixture-session", &change{Service: "contacts", Entry: settings.Values{"name": "Work", "otherContacts": extra, "directory": extra}}, 200)
		var link struct {
			URL string `json:"url"`
		}
		if err := json.UnmarshalRead(res.Body, &link); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(link.URL)
		if err != nil {
			t.Fatal(err)
		}
		wanted := productScopes("contacts", settings.Entry{OtherContacts: extra, Directory: extra})
		if !slices.Equal(strings.Fields(u.Query().Get("scope")), wanted) {
			t.Fatal("unexpected OAuth grant")
		}
	}
}
