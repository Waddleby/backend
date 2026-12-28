package browser

import (
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

// Every name resolves as listed, and every allowed connection reaches one server.
func testProxy(t *testing.T, names map[string][]string, target string) *http.Client {
	t.Helper()
	p := NewProxy([]netip.Prefix{netip.MustParsePrefix("93.184.216.0/24")})
	p.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if a, err := netip.ParseAddr(host); err == nil {
			return []netip.Addr{a}, nil
		}
		var out []netip.Addr
		for _, v := range names[host] {
			out = append(out, netip.MustParseAddr(v))
		}
		return out, nil
	}
	p.connect = func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", target)
	}
	server := httptest.NewServer(p.Handler())
	t.Cleanup(server.Close)
	address, _ := url.Parse(server.URL)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(address)}}
}

func TestProxyReachesOnlyThePublicWeb(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "page") }))
	defer site.Close()
	client := testProxy(t, map[string][]string{
		"public.example": {"8.8.8.8"}, "mapped.example": {"::ffff:8.8.8.8"},
		"router.example": {"192.168.1.1"}, "mixed.example": {"8.8.8.8", "10.0.0.5"}, "orbstack.example": {"0.250.250.254"},
		"metadata.example": {"169.254.169.254"}, "six.example": {"2606:4700::1111"}, "own.example": {"93.184.216.34"}, "none.example": nil,
	}, site.Listener.Addr().String())
	for link, want := range map[string]int{
		"http://public.example/": 200, "http://mapped.example/": 200, "http://public.example:8080/": 403,
		"http://router.example/": 403, "http://mixed.example/": 403, "http://orbstack.example/": 403, "http://metadata.example/": 403,
		"http://six.example/": 403, "http://own.example/": 403, "http://none.example/": 403, "http://127.0.0.1/": 403, "http://[::1]/": 403, "http://localhost/": 403,
	} {
		res, err := client.Get(link)
		if err != nil {
			t.Fatal(link, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s returned %d, want %d", link, res.StatusCode, want)
		}
	}
	// HTTPS goes through a tunnel. The proxy must refuse before it opens one.
	if _, err := client.Get("https://router.example/"); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Error("tunnel to a private address:", err)
	}
}

func TestProxyTunnel(t *testing.T) {
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "secure") }))
	defer site.Close()
	client := testProxy(t, map[string][]string{"example.com": {"8.8.8.8"}}, site.Listener.Addr().String())
	client.Transport.(*http.Transport).TLSClientConfig = site.Client().Transport.(*http.Transport).TLSClientConfig
	res, err := client.Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if data, _ := io.ReadAll(res.Body); string(data) != "secure" {
		t.Fatalf("%q", data)
	}
}

func TestReservedNetworksMatchTheChart(t *testing.T) {
	data, err := os.ReadFile("../deploy/helm/waddleby/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	var chart []string
	_, list, _ := strings.Cut(string(data), `define "wb.reserved" -}}`)
	for line := range strings.Lines(list) {
		cidr, ok := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if strings.TrimSpace(line) != "" && !ok || strings.Contains(line, "{{") {
			break
		}
		if ok {
			chart = append(chart, cidr)
		}
	}
	var ours []string
	for _, n := range reserved {
		ours = append(ours, n.String())
	}
	if !slices.Equal(chart, ours) {
		t.Fatalf("chart %v\nproxy %v", chart, ours)
	}
}

type fakeChrome struct {
	address string
	done    chan struct{}
	stopped *atomic.Int32
}

func (f fakeChrome) Address() string       { return f.address }
func (f fakeChrome) Done() <-chan struct{} { return f.done }
func (f fakeChrome) Stop()                 { f.stopped.Add(1) }

func TestRelayNeedsTheToken(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		kind, data, err := c.Read(r.Context())
		if err == nil {
			_ = c.Write(r.Context(), kind, data)
		}
		_, _, _ = c.Read(r.Context())
	}))
	defer echo.Close()
	var starts int
	var stops atomic.Int32
	relay := &Relay{Token: strings.Repeat("k", 64), Idle: time.Hour, Start: func(context.Context) (Running, error) {
		starts++
		return fakeChrome{"ws" + strings.TrimPrefix(echo.URL, "http"), make(chan struct{}), &stops}, nil
	}}
	server := httptest.NewServer(relay.Handler())
	defer server.Close()
	dial := func(header http.Header) (*websocket.Conn, error) {
		c, res, err := websocket.Dial(t.Context(), server.URL, &websocket.DialOptions{HTTPHeader: header})
		if err != nil && res != nil && res.StatusCode != http.StatusUnauthorized {
			t.Error("unexpected status", res.StatusCode)
		}
		return c, err
	}
	good := "Bearer " + relay.Token
	for _, h := range []http.Header{{}, {"Authorization": {"Bearer wrong"}}, {"Authorization": {relay.Token}}, {"Authorization": {good}, "Origin": {server.URL}}} {
		if _, err := dial(h); err == nil || starts != 0 {
			t.Fatal("accepted", h)
		}
	}
	c, err := dial(http.Header{"Authorization": {good}})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Write(t.Context(), websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := c.Read(t.Context()); err != nil || string(data) != "hello" {
		t.Fatal(string(data), err)
	}
	_ = c.CloseNow()
	relay.Close()
	if starts != 1 || stops.Load() != 1 {
		t.Fatal(starts, stops.Load())
	}
}

func TestRelayStopsAnIdleChrome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var starts int
		var stops atomic.Int32
		relay := &Relay{Idle: time.Minute, Start: func(context.Context) (Running, error) {
			starts++
			return fakeChrome{"", make(chan struct{}), &stops}, nil
		}}
		use := func() {
			if _, err := relay.acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		use()
		use()
		relay.release()
		time.Sleep(2 * time.Minute)
		if stops.Load() != 0 {
			t.Fatal("stopped while in use")
		}
		relay.release()
		time.Sleep(30 * time.Second)
		use() // Coming back in time keeps it.
		time.Sleep(2 * time.Minute)
		if starts != 1 || stops.Load() != 0 {
			t.Fatal(starts, stops.Load())
		}
		relay.release()
		time.Sleep(2 * time.Minute)
		if stops.Load() != 1 {
			t.Fatal("still running")
		}
		use()
		if starts != 2 {
			t.Fatal("not started again")
		}
	})
}

// Kubernetes ignores the conditions in Docker's format, so none may remain.
func TestSeccompProfile(t *testing.T) {
	data, err := os.ReadFile("../deploy/browser/seccomp.json")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`"(includes|excludes|archMap)"`).Match(data) {
		t.Fatal("conditional rules")
	}
	var profile struct {
		Default string `json:"defaultAction"`
		Rules   []struct {
			Names  []string `json:"names"`
			Action string   `json:"action"`
			Args   []any    `json:"args"`
		} `json:"syscalls"`
	}
	if err := json.Unmarshal(data, &profile); err != nil {
		t.Fatal(err)
	}
	if profile.Default != "SCMP_ACT_ERRNO" {
		t.Fatal(profile.Default)
	}
	for _, r := range profile.Rules {
		for _, name := range r.Names {
			switch name {
			case "mount", "umount2", "setns", "pivot_root", "bpf", "perf_event_open", "ptrace_attach", "init_module", "kexec_load", "reboot", "clone3":
				if r.Action == "SCMP_ACT_ALLOW" {
					t.Error("allows", name)
				}
			case "clone", "unshare":
				if len(r.Args) == 0 {
					t.Error("allows every namespace with", name)
				}
			}
		}
	}
}
