package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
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
	blocked := errors.New("blocked")
	relay := &Relay{Token: strings.Repeat("k", 64), Idle: time.Hour, Ready: func(context.Context) error { return blocked }, Start: func(context.Context) (Running, error) {
		starts++
		return fakeChrome{"ws" + strings.TrimPrefix(echo.URL, "http"), make(chan struct{}), &stops}, nil
	}}
	server := httptest.NewServer(relay.Handler())
	defer server.Close()
	for _, want := range []int{http.StatusServiceUnavailable, http.StatusNoContent, http.StatusNoContent} {
		res, err := http.Get(server.URL + "/healthz")
		if err != nil || res.Body.Close() != nil || res.StatusCode != want {
			t.Fatal("health", res, err)
		}
		// Somebody fixed the host. Afterwards nobody asks again.
		if blocked != nil {
			blocked = nil
		} else {
			blocked = errors.New("asked again")
		}
	}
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

// Two browsers must never write to one profile, and nobody waits for one that is gone.
func TestProfileInUse(t *testing.T) {
	if name := os.Getenv("HOLD_LOCK"); name != "" {
		// The browser of another container. A process doesn't see its own locks.
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err == nil {
			err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK})
		}
		fmt.Println("locked", err)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	c := Chrome{Profile: t.TempDir()}
	lock := filepath.Join(c.Profile, "Default", "Local Storage", "leveldb", "LOCK")
	if err := errors.Join(os.MkdirAll(filepath.Dir(lock), 0o700), os.WriteFile(lock, nil, 0o600), os.Symlink("gone-7", filepath.Join(c.Profile, "SingletonLock"))); err != nil {
		t.Fatal(err)
	}
	if used, err := c.inUse(); used || err != nil {
		t.Fatal("waits for a browser that is gone")
	}
	other := exec.Command(os.Args[0], "-test.run=^TestProfileInUse$")
	other.Env = append(os.Environ(), "HOLD_LOCK="+lock)
	in, err := other.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := other.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 12)
	if _, err := io.ReadFull(out, line); err != nil || string(line) != "locked <nil>" {
		t.Fatal(string(line), err)
	}
	if err := c.alone(t.Context(), 0); err == nil {
		t.Fatal("started a second browser")
	}
	time.AfterFunc(200*time.Millisecond, func() { _ = in.Close() })
	if err := c.alone(t.Context(), time.Minute); err != nil {
		t.Fatal("did not notice that the other one stopped", err)
	}
	_ = other.Wait()
	// Storage without such locks. Then the lock file counts, but not forever.
	defer func() { fileLock = syscall.FcntlFlock }()
	fileLock = func(uintptr, int, *syscall.Flock_t) error { return syscall.ENOLCK }
	at := time.Now()
	if err := c.alone(t.Context(), 600*time.Millisecond); err != nil || time.Since(at) < 500*time.Millisecond {
		t.Fatal("storage without locks", err, time.Since(at))
	}
}
