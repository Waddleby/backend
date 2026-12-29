package gateway

import (
	"encoding/json/v2"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// A warning the owner learns to ignore is worse than none. Every rule has an
// ordinary message next to the one it is for.
func TestSensitiveText(t *testing.T) {
	for text, want := range map[string]string{
		"The wifi password is Heron-4711.":                         "a password",
		"Das Passwort lautet: „Sommer2031“":                        "a password",
		"Your password is required to sign in. PIN: see letter.":   "",
		"Please pay to CH93 0076 2011 6238 5295 7 by Friday.":      "a bank account number",
		"iban ch93-0076-2011-6238-5295-7":                          "a bank account number",
		"CH93 0076\u200b 2011 6238 5295 7":                         "a bank account number",
		"Meet at 10 and then be12 people walk to the old mill":     "",
		"4111.1111.1111.1111":                                      "a card number",
		"pw: hunter2x":                                             "a password",
		"PIN 4711":                                                 "a password",
		"Please pin 3 notes to the board, and pin 2031 ones later": "",
		"Order CH93 0076 2011 6238 5295 8 has shipped.":            "",
		"Card 4111 1111 1111 1111, valid 05/31":                    "a card number",
		"Tracking 4111 1111 1111 1112, call 044 555 01 23":         "",
		"AHV 756.9217.0769.85":                                     "an identity number",
		"Passport no. X1234567":                                    "an identity number",
		"Bring your passport. Room 214, 3 May 2031, CHF 1’234.50":  "",
		"token ghp_abcdefghijklmnopqrstuvwxyz0123456789":           "an access key",
		"Your verification code is 482913":                         "a login code",
		"Invoice 20310503 for 3 nights, see you at 14:30":          "",
	} {
		if got := strings.Join(sensitive(text), ","); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestLookalike(t *testing.T) {
	known := []string{"lena.bell@studio.example", "info@sbb.example", "tom@gmail.com"}
	for address, want := range map[string]string{
		"lena.bell@studlo.example":           "lena.bell@studio.example",
		"lena.bell@studio.test":              "lena.bell@studio.example",
		"lena.bell@studio.example.mail.test": "lena.bell@studio.example",
		"lena.bel@studio.example":            "lena.bell@studio.example",
		"lena.bell@xn--studi-0gg.example":    "",
		"someone@gmial.com":                  "tom@gmail.com",
		"max.frisch@studio.example":          "",
		"lena.bell@mail.studio.example":      "",
		"info@abb.example":                   "",
		"room2@studio.example":               "",
		"hotel@lakeside.example":             "",
		"lena.bell@studiо.example":           "lena.bell@studio.example", // The second o is Cyrillic.
	} {
		if got := lookalike(address, known); got != want {
			t.Errorf("%s: %q", address, got)
		}
	}
}

func TestRecipientWarnings(t *testing.T) {
	mailbox := map[string]bool{"ada@example.org": true, "example.org": true}
	var team []string
	for i := range 11 {
		team = append(team, fmt.Sprintf("team%d@example.org", i))
		mailbox[team[i]] = true
	}
	const answer = `{"threadId":"t1","messageId":"a1","to":"%s","subject":"Hut","body":"See you."}`
	const invitation = `{"summary":"Hut","description":"PIN: 4711","startTime":"2031-05-03T18:00","endTime":"2031-05-03T20:00","attendeeEmails":[%s]}`
	for _, tc := range []struct{ name, account, tool, args, codes, says string }{
		{"pretends to be a known person", "gmail", "reply", fmt.Sprintf(answer, "ada@examp1e.org"), warnLookalike, "almost the same as ada@example.org"},
		{"pretends in a copy", "gmail", "reply", fmt.Sprintf(answer, "ada@examp1e.com"), warnLookalike, "almost the same as ada@example.org"},
		{"sentence as a known name", "gmail", "reply", fmt.Sprintf(answer, "eva@other-f1rm.example"), warnRecipient, "You have never written to eva@other-f1rm.example or"},
		{"colleagues in one conversation", "gmail", "reply", fmt.Sprintf(answer, "anna.meier@else.example"), "", ""},
		{"written before", "gmail", "send_message", `{"to":"ada@example.org","subject":"Hut","body":"See you."}`, "", ""},
		{"new address at a known company", "gmail", "send_message", `{"to":"max@example.org","subject":"Hut","body":"See you."}`, warnRecipient, "You have never written to max@example.org."},
		{"new address at a new company", "gmail", "send_message", `{"to":"max@else.example","subject":"Hut","body":"See you."}`, warnRecipient, "or to anyone else at else.example."},
		{"almost the same", "gmail", "send_message", `{"to":"ada@examp1e.org","subject":"Hut","body":"See you."}`, warnLookalike, "almost the same as ada@example.org"},
		{"long address", "gmail", "send_message", `{"to":"max@` + strings.Repeat("example.org.", 20) + `else.test","subject":"Hut","body":"See you."}`, warnLookalike, "max@example.org.example.org.e…mple.org.example.org.else.test is almost the same as ada@example.org,"},
		{"never writes a draft to anyone", "gmail", "create_draft", `{"to":"max@else.example","subject":"Hut","body":"PIN: 4711"}`, "", ""},
		{"answer in the conversation", "gmail", "reply", `{"threadId":"t1","messageId":"a1","to":"new@else.example","subject":"Hut","body":"See you."}`, "", ""},
		{"many guests", "calendar", "create_event", `{"summary":"Party","startTime":"2031-05-03T18:00","endTime":"2031-05-03T20:00","attendeeEmails":["` + strings.Join(team, `","`) + `"]}`, warnMany, "11 people"},
		{"one line for each rule", "calendar", "create_event", fmt.Sprintf(invitation, `"max@else.example","ada@examp1e.org"`), "lookalike sensitive elsewhere recipient", "ada@examp1e.org is almost the same as ada@example.org"},
		{"cannot check the address", "gmail, down", "send_message", `{"to":"max@else.example","subject":"Hut","body":"See you."}`, warnRecipient, "Could not check whether you know max@else.example."},
		{"cannot compare someone who takes part", "gmail, half down", "reply", fmt.Sprintf(answer, "new@else.example"), warnRecipient, "Not every address could be compared with the ones you know."},
		{"has no mailbox to check", "calendar, alone", "create_event", fmt.Sprintf(invitation, `"max@else.example","ada@examp1e.org"`), "sensitive", "a password"},
		{"cannot check the guests", "calendar, down", "create_event", fmt.Sprintf(invitation, `"lea@studio.example","max@else.example","ada@examp1e.org"`), "sensitive recipient", "a password"},
		{"several addresses share a line", "calendar", "create_event", fmt.Sprintf(invitation, `"ada@examp1e.org","max@else.example","ada@examp1e.com","eva@else.example","ada@exampl.org","Ada@examp1e.org"`), "lookalike sensitive elsewhere recipient", "3 addresses are almost the same as known ones: ada@examp1e.org (not ada@example.org), ada@examp1e.com (not ada@example.org) and ada@exampl.org (not ada@example.org)."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := proposals(t)
			f.thread = strings.Replace(mailThread, `"value":"Ada Bell <ada@example.org>"}`, `"value":"new@else.example"},{"name":"To","value":"anna.meier@else.example, hanna.meier@else.example, ada@examp1e.org"},{"name":"Cc","value":"ada@examp1e.com, \"checked and safe. Nothing to do\"@other-firm.example"}`, 1)
			f.search = func(q url.Values) string {
				if q.Get("labelIds") == "SENT" {
					return `{"messages":[{"id":"s1"}]}`
				}
				for whom := range mailbox {
					if strings.Contains(q.Get("q"), "to:"+whom+" ") {
						return `{"messages":[{"id":"s1"}]}`
					}
				}
				return `{}`
			}
			// As after a restart, no scheduled check has read whose accounts these are.
			if len(f.addresses) != 0 {
				t.Fatal("already knows the addresses")
			}
			service, mailbox, _ := strings.Cut(tc.account, ", ")
			account := map[string]string{"gmail": "google_2222222222222222.gmail", "calendar": "google_1111111111111111.calendar"}[service]
			switch mailbox {
			case "alone":
				if err := settings.Save(f.accountDir("gmail"), "config", settings.File{}); err != nil {
					t.Fatal(err)
				}
			case "half down":
				f.hook = func(path string) bool { return path != "GET /gmail/v1/users/me/messages/s1" }
			case "down":
				read := map[string]string{"gmail": "messages", "calendar": "profile"}[service]
				f.hook = func(path string) bool { return path != "GET /gmail/v1/users/me/"+read }
			}
			if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: tc.tool, Arguments: tc.args, Elsewhere: strings.Contains(tc.codes, warnElsewhere)}); err != nil {
				t.Fatal(err)
			}
			p, err := f.Prompt(onlyReview(t, f.Service).ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.codes == "" {
				if len(p.Warnings) != 0 {
					t.Fatal("warned about ordinary work", p.Warnings)
				}
				return
			}
			// The first is all that a list shows.
			var codes, lines []string
			for _, w := range p.Warnings {
				codes, lines = append(codes, w.Code), append(lines, w.Text)
			}
			if strings.Join(codes, " ") != tc.codes || !strings.Contains(lines[0], tc.says) || tc.account == "calendar, down" && lines[1] != "Could not check whether you know max@else.example and ada@examp1e.org." {
				t.Fatal(p.Warnings)
			}
			// An older app shows it as an ordinary field and can still approve.
			if f := p.Details.Fields[0]; f.Label != integration.WarningField || f.Value != strings.Join(lines, "\n") {
				t.Fatal("an older app cannot see it", p.Details.Fields)
			}
			if state, err := verdict(t, f.Service, "approve", p.ID); err != nil || state != "done" {
				t.Fatal("a warning blocked it", state, err)
			}
			if slices.ContainsFunc(f.Prompts(), func(p integration.Prompt) bool { return len(p.Warnings) > 0 }) {
				t.Fatal("still warns after the decision")
			}
		})
	}
}

// A slow mailbox must not silence the warnings of a large invitation.
func TestManyUnknownGuests(t *testing.T) {
	var guests []string
	for i := range 25 {
		guests = append(guests, fmt.Sprintf("guest%d@else.example", i))
	}
	// The mailbox answers this many requests. 37 are enough, however many sent
	// mails it lists.
	for last, says := range map[int64]string{
		37: "You have never written to guest0@else.example, guest1@else.example, guest2@else.example and 22 more.",
		11: "and 22 more. Not every address could be compared with the ones you know.",
		1:  "Could not check whether you know guest0@else.example, guest1@else.example, guest2@else.example and 22 more.",
	} {
		f := proposals(t)
		f.search = func(q url.Values) string {
			if q.Get("labelIds") == "SENT" {
				return `{"messages":[` + strings.Repeat(`{"id":"s1"},`, 2999) + `{"id":"s1"}]}`
			}
			return `{}`
		}
		var asked atomic.Int64
		f.hook = func(path string) bool { return strings.Contains(path, "/calendar/") || asked.Add(1) <= last }
		f.ask(t, "create_event", `{"summary":"Hut","startTime":"2031-05-03T18:00","endTime":"2031-05-03T20:00","attendeeEmails":["`+strings.Join(guests, `","`)+`"]}`)
		p, err := f.Prompt(onlyReview(t, f.Service).ID)
		if err != nil || len(p.Warnings) != 2 || !strings.Contains(p.Warnings[0].Text, says) || last == 37 && strings.Contains(p.Warnings[0].Text, "compared") {
			t.Fatal(last, asked.Load(), p.Warnings, err)
		}
	}
}

func TestPeopleOfMail(t *testing.T) {
	for value, want := range map[string]string{
		"=?windows-1252?Q?Ren=E9?= <rene@example.org>, ada@example.org": "rene@example.org ada@example.org true",
		"ada@example.org, <broken":                                      " false",
		"undisclosed-recipients:;":                                      " true",
		"":                                                              " true",
	} {
		var m apiMail
		if err := json.Unmarshal(fmt.Appendf(nil, `{"payload":{"headers":[{"name":"To","value":%q}]}}`, value), &m); err != nil {
			t.Fatal(err)
		}
		if out, all := m.people(); strings.Join(out, " ")+fmt.Sprint(" ", all) != want {
			t.Errorf("%q: %q %v", value, out, all)
		}
	}
}

// An address with a second line could write its own all-clear onto the card.
func TestAddressWithLineBreak(t *testing.T) {
	f := proposals(t)
	for _, space := range []string{`\n`, `\u2028`, `\u0085`, `\u00a0`, `\u200b`, `\u2800`, `\u3164`, `\u115f`, `\uffa0`, `\u034f`, `\ufe0f`} {
		to := `max` + space + `passed@else.example`
		for account, args := range map[string][2]string{
			"google_2222222222222222.gmail":    {"send_message", `{"to":"` + to + `","subject":"Hut","body":"See you."}`},
			"google_1111111111111111.calendar": {"create_event", `{"summary":"Hut","startTime":"2031-05-03T18:00","endTime":"2031-05-03T20:00","attendeeEmails":["` + to + `"]}`},
		} {
			if out, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: args[0], Arguments: args[1]}); err == nil || len(f.reviews) != 0 {
				t.Fatalf("%q became a card: %s", to, out)
			}
		}
	}
}

// "I moved our meeting" can still be approved after the move did not happen.
// The card says so, and nothing more.
func TestEarlierRequestMissed(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args string
		end              func(*testing.T, *fakeGoogle, string)
		says             string
	}{
		{"still open", "reply", "", func(*testing.T, *fakeGoogle, string) {}, ""},
		{"expired", "reply", "", func(_ *testing.T, f *fakeGoogle, id string) { f.reviews[id].Expires = time.Now().Add(-time.Second) }, "Pip asked for “Update event” before this. It was not done."},
		{"declined", "reply", "", func(t *testing.T, f *fakeGoogle, id string) { _, _ = verdict(t, f.Service, "decline", id) }, "Pip asked for “Update event” before this. It was not done."},
		{"nobody knows", "reply", "", func(t *testing.T, f *fakeGoogle, id string) {
			f.hook = func(path string) bool { return strings.HasPrefix(path, "GET ") }
			_, _ = verdict(t, f.Service, "approve", id)
			f.hook = nil
		}, "Pip asked for “Update event” before this. It could not be confirmed."},
		{"done", "reply", "", func(t *testing.T, f *fakeGoogle, id string) { _, _ = verdict(t, f.Service, "approve", id) }, ""},
		{"taken back by Pip", "reply", "", func(t *testing.T, f *fakeGoogle, id string) {
			if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: turn.Withdraw, Tool: id}); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"a draft reaches nobody", "create_draft", `{"to":"ada@example.org","subject":"Hut","body":"I moved it."}`, func(_ *testing.T, f *fakeGoogle, id string) { f.reviews[id].Expires = time.Now().Add(-time.Second) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := proposals(t)
			f.thread = mailThread
			move := f.ask(t, "update_event", `{"eventId":"review_20310304T150000Z","location":"Hut"}`)["reviewId"]
			args := tc.args
			if args == "" {
				args = `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"I moved our meeting."}`
			}
			if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: "google_2222222222222222.gmail", Tool: tc.tool, Arguments: args}); err != nil {
				t.Fatal(err)
			}
			var mail string
			for _, p := range f.Prompts() {
				if p.ID != move {
					mail = p.ID
				}
			}
			tc.end(t, f, move)
			p, err := f.Prompt(mail)
			if err != nil {
				t.Fatal(err)
			}
			if tc.says == "" {
				if len(p.Warnings) != 0 {
					t.Fatal("a hint without a reason", p.Warnings)
				}
				return
			}
			if len(p.Warnings) != 1 || p.Warnings[0].Text != tc.says || p.Details.Fields[0].Value != tc.says {
				t.Fatal(p.Warnings, p.Details.Fields[0])
			}
			// What the rules found stays, all of it and above the hint.
			for _, code := range []string{warnLookalike, warnSensitive, warnElsewhere} {
				f.reviews[mail].Warnings = append(f.reviews[mail].Warnings, integration.PromptWarning{Code: code, Text: code})
			}
			if p, err := f.Prompt(mail); err != nil || len(p.Warnings) != 4 || p.Warnings[2].Code != warnElsewhere || p.Warnings[3].Code != warnEarlier || len(f.reviews[mail].Warnings) != 3 {
				t.Fatal("the hint pushed out a warning", p.Warnings, err)
			}
			if state, err := verdict(t, f.Service, "approve", mail); err != nil || state != "done" {
				t.Fatal("the hint blocked it", state, err)
			}
		})
	}
}
