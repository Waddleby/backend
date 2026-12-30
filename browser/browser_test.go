package browser

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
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

// Two browsers must never write to one profile.
func TestProfileInUse(t *testing.T) {
	c := Chrome{Profile: t.TempDir()}
	lock := filepath.Join(c.Profile, "SingletonLock")
	wait := func(until time.Duration) time.Duration {
		at := time.Now()
		if err := c.alone(t.Context(), at.Add(until)); err != nil {
			t.Fatal(err)
		}
		return time.Since(at)
	}
	host, _ := os.Hostname()
	for _, owner := range []string{"", host + "-7"} {
		if owner != "" {
			if err := os.Symlink(owner, lock); err != nil {
				t.Fatal(err)
			}
		}
		if took := wait(time.Minute); took > 5*time.Second {
			t.Fatal("waited for nobody", owner, took)
		}
	}
	if err := errors.Join(os.Remove(lock), os.Symlink("another-7", lock)); err != nil {
		t.Fatal(err)
	}
	if took := wait(time.Second); took < time.Second {
		t.Fatal("did not wait for the browser of another container", took)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if c.alone(ctx, time.Now().Add(time.Minute)) == nil {
		t.Fatal("kept waiting after nobody wanted it anymore")
	}
	time.AfterFunc(700*time.Millisecond, func() { _ = os.Remove(lock) })
	if took := wait(time.Minute); took > 10*time.Second {
		t.Fatal("did not notice that the other one stopped", took)
	}
}
