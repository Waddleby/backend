package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"waddleby.local/waddleby/connector"
)

func TestEditors(t *testing.T) {
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	var writes int
	stale := false
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer example" {
			t.Fatal("lost account")
		}
		data := `{"replies":[]}`
		if r.Method == "GET" {
			switch r.URL.Host {
			case "sheets.googleapis.com":
				data = `{"values":[[12,"new"]]}`
				if stale {
					data = `{"values":[[13,"new"]]}`
				}
			case "docs.googleapis.com":
				data = `{"title":"Report","revisionId":"v1","body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"Sample"}}]}}]}}`
			case "slides.googleapis.com":
				data = `{"title":"Report","revisionId":"v1","slides":[{"pageElements":[{"shape":{"text":{"textElements":[{"textRun":{"content":"Sample"}}]}}}]}]}`
			default:
				t.Fatal("unknown endpoint")
			}
		} else {
			writes++
			body, _ := io.ReadAll(r.Body)
			switch r.URL.Host {
			case "docs.googleapis.com", "slides.googleapis.com":
				if !strings.Contains(string(body), `"requiredRevisionId":"v1"`) {
					t.Fatal("unguarded update")
				}
			case "sheets.googleapis.com":
				if r.URL.Query().Get("valueInputOption") != "RAW" || !strings.Contains(string(body), "confirmed") {
					t.Fatal("wrong update")
				}
			default:
				t.Fatal("unrecognized host")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	g := googleReader{token: "example", current: func() bool { return true }}
	run := func(service, name, args string) string {
		t.Helper()
		result, e := g.google(context.Background(), service, name, args, "UTC")
		if e != nil {
			t.Fatal(name, e)
		}
		return result
	}
	for _, pair := range [][2]string{{"docs", "read_document"}, {"slides", "read_presentation"}} {
		if !strings.Contains(run(pair[0], pair[1], `{"fileId":"file"}`), "Sample") {
			t.Fatal("missing text")
		}
	}
	run("docs", "replace_document_text", `{"fileId":"doc","revision":"v1","before":"Sample","after":"Review"}`)
	run("slides", "append_slides", `{"fileId":"deck","revision":"v1","outline":"Title\nNotes\n\nNext"}`)
	args := `{"fileId":"book","range":"Budget!B2:C2","before":"[[12,\"new\"]]","after":"[[14,\"confirmed\"]]"}`
	run("sheets", "update_range", args)
	stale = true
	if _, err := g.google(t.Context(), "sheets", "update_range", args, "UTC"); err != errEventChanged || writes != 3 {
		t.Fatal("stale update", err)
	}
	for _, raw := range []string{strings.Replace(args, "confirmed", "=1+2", 1), strings.Replace(args, "C2", "C3", 1), strings.Replace(args, "B2", "../", 1)} {
		if _, err := parseGoogle("sheets", "update_range", raw); err == nil {
			t.Fatal("accepted unsafe grid")
		}
	}
	var card connector.ApprovalCard
	editorApproval("update_range", false, &card, connector.ApprovalFields{"range": "Budget!B2:C2", "before": "[[12,13]]", "after": "[[14,16]]"})
	if len(card.Fields) != 3 || card.Fields[1].Label != "B2" || card.Fields[2].Value != "13 → 16" {
		t.Fatal(card)
	}
}
