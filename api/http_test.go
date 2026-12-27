package api

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"waddleby.local/waddleby/chat"
)

const commandID = "977cb32f-27fb-46e4-be3a-8f54d028ed92"

func TestCurrentContractRequired(t *testing.T) {
	token := strings.Repeat("a", 64)
	handler := New(&chat.Store{}).Handler(token)
	for _, headers := range [][]string{nil, {"retired"}, {"v1", "retired"}} {
		for _, path := range []string{"/v1/chat", "/v1/chat/socket"} {
			req := httptest.NewRequest("GET", path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			for _, value := range headers {
				req.Header.Add("X-Waddleby-Contract", value)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != 412 || !strings.Contains(rec.Body.String(), "contract_mismatch") {
				t.Fatalf("missing contract check for %s", path)
			}
		}
	}
}

func TestInvalidRequestsNeverReachStore(t *testing.T) {
	token := strings.Repeat("b", 64)
	handler := New(&chat.Store{}).Handler(token)
	for _, test := range []struct {
		method, path, body string
		auth               bool
		status             int
	}{
		{"GET", "/v1/chat", "", false, 401},
		{"GET", "/v1/chat/events", "", false, 401},
		{"GET", "/v1/chat/socket", "", false, 401},
		{"GET", "/v1/chat/socket?token=bad", "", true, 400},
		{"GET", "/v1/chat/events", "", true, 404},
		{"POST", "/v1/chat", "", false, 401},
		{"POST", "/v1/chat/memory", "", false, 401},
		{"POST", "/v1/chat/memory", "{}", true, 422},
		{"GET", "/v1/chat/memory", "", true, 405},
		{"POST", "/v1/chat", `{"commandId":"` + commandID + `","body":"  "}`, true, 422},
		{"POST", "/v1/chat", `{"commandId":"` + commandID + `","body":"a","body":"b"}`, true, 422},
		{"POST", "/v1/chat", `{"commandId":"` + commandID + `","body":"a","audio":"abc"}`, true, 422},
		{"POST", "/v1/chat", `{"commandId":"` + commandID + `","body":"a","transcriptState":"partial"}`, true, 422},
		{"POST", "/v1/chat", `{"commandId":"` + commandID + `","body":"` + strings.Repeat("ä", 8193) + `"}`, true, 422},
		{"POST", "/v1/chat", strings.Repeat("z", 130<<10), true, 413},
		{"GET", "/v1/chat?after=1&before=4", "", true, 400},
		{"GET", "/v1/chat?limit=101", "", true, 400},
		{"GET", "/v1/chat/documents/" + commandID + "?rev=0", "", true, 400},
		{"GET", "/v1/chat/documents/" + commandID + "?rev=1&rev=2", "", true, 400},
		{"GET", "/v1/chat/documents/" + commandID + "?rev=1&id=" + commandID, "", true, 400},
		{"GET", "/v1/chat/trace/" + commandID + "?extra=1", "", true, 400},
		{"GET", "/v1/chat/prompts/invalid", "", true, 400},
		{"GET", "/v1/chat?after=-1", "", true, 400},
		{"GET", "/v1/chat?after=2&after=3", "", true, 400},
		{"DELETE", "/v1/chat", "", true, 405},
		{"POST", "/v1/chat/side/" + commandID, "{}", false, 401},
		{"POST", "/v1/chat/prompts", `{"commandId":"` + commandID + `","decisions":[{"id":"` + commandID + `","action":"approve"}]}`, false, 401},
		{"POST", "/v1/chat/prompts", "{}", true, 422},
		{"POST", "/v1/chat/prompts", `{"commandId":"` + commandID + `","decisions":[{"id":"` + commandID + `","action":"approve","arguments":"{}"}]}`, true, 422},
		{"GET", "/v1/chat/prompts", "", true, 405},
		{"POST", "/v1/chat/side/" + commandID, "{}", true, 422},
		{"POST", "/v1/chat/side/panel", `{"id":"` + commandID + `","body":"a"}`, true, 422},
		{"POST", "/v1/chat/side/" + commandID + "/keep", "{}", true, 422},
		{"DELETE", "/v1/chat/side/panel", "", true, 422},
	} {
		r := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		r.Header.Set("Content-Type", "application/json")
		if test.auth {
			r.Header.Set("X-Waddleby-Contract", "v1")
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != test.status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: got %d want %d", test.method, test.path, rec.Code, test.status)
		}
	}
}

func TestBrokenRequestBody(t *testing.T) {
	req := httptest.NewRequest("POST", "/", iotest.ErrReader(io.ErrUnexpectedEOF))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if _, ok := readBody(w, req, "bad"); ok || w.Code != 400 {
		t.Fatalf("broken request returned %d", w.Code)
	}
}

// A phone that was removed a moment ago can still have an approval open.
func TestRevokedDeviceCannotDecide(t *testing.T) {
	gone := make(chan struct{})
	close(gone)
	srv := New(nil)
	srv.Device = func(string) <-chan struct{} { return gone }
	const id = "11111111-1111-4111-8111-111111111111"
	r := httptest.NewRequest("POST", "/v1/chat/prompts", strings.NewReader(`{"commandId":"`+id+`","decisions":[{"id":"`+id+`","action":"approve"}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Waddleby-Contract", "v1")
	r.Header.Set("Authorization", "Bearer device")
	rec := httptest.NewRecorder()
	srv.Handler(strings.Repeat("a", 64)).ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatal(rec.Code)
	}
}
