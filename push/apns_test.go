package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAPNs(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New("test-team", "test-id", "test.bundle", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})), true)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Method != "POST" || r.Header.Get("apns-topic") != "test.bundle" || r.Header.Get("apns-collapse-id") != "request" || r.Header.Get("apns-push-type") != "alert" {
			t.Error("bad APNs envelope")
		}
		jwt := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "bearer "), ".")
		if len(jwt) != 3 {
			t.Error("missing JWT")
			return
		}
		sig, err := base64.RawURLEncoding.DecodeString(jwt[2])
		digest := sha256.Sum256([]byte(jwt[0] + "." + jwt[1]))
		if err != nil || len(sig) != 64 || !ecdsa.Verify(&k.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("invalid signature")
		}
		data, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/3/device/review" {
			if !strings.Contains(string(data), `"promptId":"request"`) || !strings.Contains(string(data), `"topicId":"topic"`) || strings.Contains(string(data), "arguments") || r.Header.Get("apns-expiration") == "0" {
				t.Error("bad review envelope")
			}
			return
		}
		if r.URL.Path == "/3/device/message" {
			if !strings.Contains(string(data), `"messageId":"request"`) || !strings.Contains(string(data), `"topicId":"topic"`) {
				t.Error("incorrect routing")
			}
			// An urgent alert waits for a phone that is offline for a moment.
			urgent := strings.Contains(string(data), "Urgent update")
			if kept := r.Header.Get("apns-expiration") != "0"; kept != urgent || strings.Contains(string(data), `"interruption-level":"time-sensitive"`) != urgent || urgent && !strings.Contains(string(data), `"sound"`) {
				t.Error("urgency on the wire", string(data), r.Header)
			}
			return
		}
		if !strings.Contains(string(data), `"messageId":"request"`) || !strings.Contains(string(data), `"chatId":"chat"`) {
			t.Error("unexpected alert")
		}
		switch r.URL.Path {
		case "/3/device/valid":
			w.WriteHeader(200)
		case "/3/device/revoked":
			w.WriteHeader(410)
		case "/3/device/unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/3/device/busy":
			w.WriteHeader(429)
		default:
			w.WriteHeader(400)
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	c.http = server.Client()
	c.endpoint = server.URL
	if got := c.Send(t.Context(), Alert{PromptID: "request", Kind: "tool", Token: "review", ChatID: "chat", TopicID: "topic", Expires: time.Now().Add(time.Minute)}); got != Sent {
		t.Fatal("missing tool alert")
	}
	for _, kind := range []string{"brief", "meeting", "evening", "question", "update", "research", "reminder", "urgent", "code"} {
		if got := c.Send(t.Context(), Alert{Kind: kind, Token: "message", MessageID: "request", ChatID: "chat", TopicID: "topic"}); got != Sent {
			t.Errorf("%s delivery failed: %v", kind, got)
		}
	}
	for token, want := range map[string]Outcome{"valid": Sent, "revoked": Unregistered, "busy": Retry, "unavailable": Retry, "invalid": Rejected} {
		if got := c.Send(t.Context(), Alert{Kind: "update", Token: token, MessageID: "request", ChatID: "chat", TopicID: "topic"}); got != want {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}
