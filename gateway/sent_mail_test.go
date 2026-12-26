package gateway

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

func TestRequestIn(t *testing.T) {
	for body, want := range map[string]string{
		"Hi Mara,\n\ncould you send me the kiln quote by Friday?\n\nThanks":                                         "could you send me the kiln quote by Friday?",
		"Hallo Mara\n\nGib mir kurz Bescheid, ob das passt.":                                                        "Gib mir kurz Bescheid",
		"Bonjour, pouvez-vous confirmer la date.":                                                                   "pouvez-vous confirmer",
		"Fammi sapere quando arrivi.":                                                                               "Fammi sapere",
		"Quedo a la espera de tu respuesta.":                                                                        "Quedo a la espera",
		"Thanks, all good. See you on Monday.":                                                                      "",
		"Attached is the plan. Let me know if you have any questions.":                                              "",
		"The invoice is attached. Please let me know if you need anything else.\nBest":                              "",
		"Im Anhang der Plan. Bei Fragen melde dich gerne.":                                                          "",
		"How are you? The parcel arrived, thanks.":                                                                  "",
		"Here is the link: https://example.org/form?id=4":                                                           "",
		"Sounds good!\n\nOn Mon, 21 Dec 2026 at 10:00, Mara <mara@example.org> wrote:\n> Could you send the quote?": "",
		"Passt.\n\nAm 21.12.2026 um 10:00 schrieb Mara:\nKannst du das prüfen?":                                     "",
		"Done.\n-- \nQuestions? Call me.":                                                                           "",
		"":                                                                                                          "",
	} {
		if got := requestIn(body); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%q: got %q", body, got)
		}
	}
	long := requestIn(strings.Repeat("Hintergrund über Öfen. ", 60) + "Kannst du das bestätigen? " + strings.Repeat("Danke. ", 200))
	if !strings.Contains(long, "Kannst du das") || len([]rune(long)) > 480 {
		t.Error("excerpt", long)
	}
	for address, want := range map[string]bool{"mara@example.org": true, "no-reply@example.org": false, "notifications@example.org": false, "nonsense": false} {
		if answersMail(address) != want {
			t.Error(address)
		}
	}
}

// Only requests without an answer leave the gateway, without quoted text.
func TestUnansweredMail(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) string { return fmt.Sprint(now.Add(-d).UnixMilli()) }
	day := 24 * time.Hour
	mail := func(id, labels, to string, age time.Duration) string {
		return fmt.Sprintf(`{"id":%q,"threadId":"t","labelIds":[%s],"internalDate":%q,"payload":{"headers":[{"name":"From","value":"Me <me@example.org>"},{"name":"To","value":%q},{"name":"Subject","value":"Kiln quote"}]}}`, id, labels, at(age), to)
	}
	threads := map[string]string{
		"open":     mail("open1", `"SENT"`, "Mara Keller <mara@example.org>", 5*day),
		"answered": mail("a1", `"SENT"`, "mara@example.org", 5*day) + "," + mail("a2", `"INBOX"`, "me@example.org", 4*day),
		"thanks":   mail("thanks1", `"SENT"`, "mara@example.org", 5*day),
		"robot":    mail("robot1", `"SENT"`, "no-reply@example.org", 5*day),
		"draft":    mail("draft1", `"SENT"`, "Sam <sam@example.org>", 6*day) + "," + mail("draft2", `"DRAFT"`, "sam@example.org", day),
		"crowd":    mail("crowd1", `"SENT"`, "a@example.org, b@example.org, c@example.org, d@example.org", 5*day),
	}
	bodies := map[string]string{"open1": "Could you send the kiln price?\n\nOn Mon, 21 Dec 2026, Mara <mara@example.org> wrote:\n> Private background", "thanks1": "Thanks, that settles it.", "draft1": "Can you check this?"}
	var opened []string
	var mu sync.Mutex // Messages are read in parallel.
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		q, id := r.URL.Query(), path.Base(r.URL.Path)
		body := ""
		switch {
		case r.Method != "GET":
			t.Error("a scan wrote something", r.Method)
		case id == "messages":
			if q.Get("labelIds") != "SENT" {
				t.Error("wrong mailbox", q)
			}
			var rows []string
			for name := range threads {
				rows = append(rows, `{"id":"x`+name+`","threadId":"`+name+`"}`)
			}
			body = `{"messages":[` + strings.Join(rows, ",") + `]}`
		case strings.Contains(r.URL.Path, "/threads/"):
			body = `{"messages":[` + threads[id] + `]}`
		default:
			mu.Lock()
			opened = append(opened, id)
			mu.Unlock()
			body = fmt.Sprintf(`{"id":%q,"labelIds":["SENT"],"payload":{"mimeType":"text/plain","body":{"data":%q}}}`, id, base64.RawURLEncoding.EncodeToString([]byte(bodies[id])))
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	g := googleReader{token: "fixture", current: func() bool { return true }}
	rows, err := g.unanswered(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rows)
	got := map[string]turn.OpenRequest{}
	for _, m := range rows {
		got[m.Thread] = m
	}
	if len(got) != 2 || got["open"].To != "Mara Keller" || got["open"].Subject != "Kiln quote" || got["open"].Message != "open1" || got["draft"].To != "Sam" || got["open"].Words != "Could you send the kiln price?" || strings.Contains(string(raw), "Private background") {
		t.Fatal("wrong selection", string(raw))
	}
	if len(opened) != 3 {
		t.Fatal("read more messages than needed", opened)
	}
}
