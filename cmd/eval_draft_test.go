package cmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalDraft(t *testing.T) {
	const id = "046467dd-c16a-4c5d-9660-1b8066946222"
	const chatID = "11111111-1111-4111-8111-111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/chat/trace/" + id:
			_, _ = io.WriteString(w, `{"chatId":"`+chatID+`","mode":"live","messages":[],"trace":{"messageId":"`+id+`","topicId":"`+chatID+`","input":"When is the dentist?","output":"On Monday.","attempts":[{"kind":"chat","startedAt":"2030-05-17T10:00:00Z","steps":[]}]}}`)
		case "/v1/chat/sources/" + id:
			_, _ = io.WriteString(w, `{"chatId":"`+chatID+`","mode":"live","messages":[],"evidence":{"messageId":"`+id+`","topicId":"`+chatID+`","items":[{"kind":"conversation","date":"2030-05-02T09:00:00Z","title":"owner","status":"historical","excerpt":"Dentist moved to Tuesday."}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		root := NewRootCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(append([]string{"eval", "draft"}, args...))
		err := root.ExecuteContext(t.Context())
		return out.String(), err
	}
	args := []string{id, "--purpose", "Use the moved date.", "--reply", "On Tuesday.", "--contains", "Tuesday", "--port", address.Port(), "--token-file", token, "--out", filepath.Join(dir, "cases")}
	if out, err := run(args...); err != nil || strings.Contains(out, "would pass") {
		t.Fatal(out, err)
	}
	path := filepath.Join(dir, "cases", "reply-046467dd.json")
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "Dentist moved to Tuesday.") || strings.Contains(string(data), id) || strings.Contains(string(data), "On Monday") {
		t.Fatal(string(data), err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("readable by others", err)
	}
	if _, err := run(args...); err == nil {
		t.Fatal("overwrote an edited case")
	}
	if _, err := run(id, "--update", "text"); err == nil {
		t.Fatal("accepted two sources")
	}
}
