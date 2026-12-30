package browser

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// Chrome's control connection has no password, and whoever reaches it owns
// every login in the profile. Chrome therefore listens on loopback, and this
// relay is the only way in.
type Relay struct {
	Token string
	// Idle is how long Chrome keeps running without a connection.
	Idle  time.Duration
	Start func(context.Context) (Running, error)
	// Ready says why Chrome could never start here. Once it could, nobody asks again.
	Ready func(context.Context) error

	mu    sync.Mutex
	run   Running
	users int
	sleep *time.Timer
}

// Running is one Chrome process.
type Running interface {
	// Address is the WebSocket of the whole browser.
	Address() string
	Done() <-chan struct{}
	Stop()
}

const messageLimit = 64 << 20

func (l *Relay) Handler() http.Handler {
	mux := http.NewServeMux()
	var ready atomic.Bool
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			if err := l.Ready(r.Context()); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			ready.Store(true)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /{$}", l.connect)
	return mux
}

func (l *Relay) acquire(ctx context.Context) (Running, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sleep != nil {
		l.sleep.Stop()
		l.sleep = nil
	}
	if l.run != nil {
		select {
		case <-l.run.Done():
			l.run = nil
		default:
		}
	}
	if l.run == nil {
		run, err := l.Start(ctx)
		if err != nil {
			return nil, err
		}
		l.run = run
	}
	l.users++
	return l.run, nil
}

func (l *Relay) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.users--; l.users > 0 || l.run == nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(l.Idle, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.sleep != timer || l.users > 0 || l.run == nil {
			return
		}
		slog.Info("chrome stopped, nobody uses it")
		l.run.Stop()
		l.run = nil
	})
	l.sleep = timer
}

// Close stops Chrome, so it can finish writing the profile.
func (l *Relay) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.run != nil {
		l.run.Stop()
		l.run = nil
	}
}

func (l *Relay) connect(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// A web page always sends an origin. Only the browser service does not.
	if !ok || l.Token == "" || r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(key), []byte(l.Token)) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	run, err := l.acquire(r.Context())
	if err != nil {
		slog.Error("chrome did not start", "reason", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer l.release()
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	up, _, err := websocket.Dial(ctx, run.Address(), nil)
	if err != nil {
		http.Error(w, "Chrome did not answer.", http.StatusBadGateway)
		return
	}
	defer func() { _ = up.CloseNow() }()
	down, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = down.CloseNow() }()
	Pipe(ctx, down, up, messageLimit, messageLimit)
}

// Pipe copies messages in both directions until either side ends.
func Pipe(ctx context.Context, a, b *websocket.Conn, fromA, fromB int64) {
	a.SetReadLimit(fromA)
	b.SetReadLimit(fromB)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var both sync.WaitGroup
	move := func(to, from *websocket.Conn) {
		defer cancel()
		for {
			kind, data, err := from.Read(ctx)
			if err != nil {
				return
			}
			write, stop := context.WithTimeout(ctx, 20*time.Second)
			err = to.Write(write, kind, data)
			stop()
			if err != nil {
				return
			}
		}
	}
	both.Go(func() { move(a, b) })
	both.Go(func() { move(b, a) })
	both.Wait()
}

// Chrome starts the browser with its screen in this container.
type Chrome struct {
	Path, Profile, Proxy string
}

const (
	display     = ":9"
	controlPort = "9222"
)

func (c Chrome) arguments() []string {
	return []string{
		// A random port, chosen with 0, makes Chrome tell every page that it is automated.
		"--user-data-dir=" + c.Profile, "--remote-debugging-port=" + controlPort,
		"--no-first-run", "--no-default-browser-check", "--password-store=basic", "--disable-breakpad",
		// Chrome sends loopback past a proxy unless told otherwise. A page could
		// then reach the control port. Names are resolved by the proxy alone.
		"--proxy-server=" + c.Proxy, "--proxy-bypass-list=<-loopback>",
		// Windows overlap on the virtual screen. The covered ones keep working.
		"--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding", "--disable-features=CalculateNativeWinOcclusion,WebUIOmniboxPopup,WebUIOmniboxAimPopup,WebUIReloadButton",
		// Many sites sign out with a session cookie, which Chrome only keeps this way.
		"--restore-last-session", "--hide-crash-restore-bubble", "--window-position=0,0",
		// Draw WebGL without a graphics card, because many sites expect it. Drawing
		// every page this way would keep a processor busy.
		"--use-gl=angle", "--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--disable-gpu-compositing",
		"about:blank",
	}
}

type process struct {
	address string
	chrome  *exec.Cmd
	screen  *exec.Cmd
	done    chan struct{}
}

func (p *process) Address() string       { return p.address }
func (p *process) Done() <-chan struct{} { return p.done }

func (p *process) Stop() {
	// Chrome writes cookies while it shuts down.
	_ = p.chrome.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(15 * time.Second):
		_ = p.chrome.Process.Kill()
		<-p.done
	}
}

// ErrSandbox explains the most likely setup mistake. The browser never falls
// back to running without its sandbox.
var ErrSandbox = errors.New("Chrome could not start its sandbox. The container needs the seccomp profile from deploy/browser/seccomp.json, and this host has to allow user namespaces. On Ubuntu it also needs an AppArmor profile, which Docker and containerd normally give it. See “Chrome’s sandbox” in deploy/browser.md")

// Sandboxed tries what Chrome's sandbox needs, so a host that blocks it is noticed
// before somebody opens the browser. Only a clear refusal counts.
func Sandboxed(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "unshare", "--user", "--map-root-user", "true").CombinedOutput()
	if _, refused := errors.AsType[*exec.ExitError](err); refused && ctx.Err() == nil {
		return fmt.Errorf("%w (%s)", ErrSandbox, strings.TrimSpace(string(out)))
	}
	return nil
}

var fileLock = syscall.FcntlFlock

// The storage of another machine, as NFS, SMB, FUSE, Ceph and 9P. Two nodes don't
// always see each other's locks there.
var remote = []uint32{0x6969, 0xff534d42, 0xfe534d42, 0x65735546, 0xc36400, 0x01021997}

// inUse reports whether a running browser has this profile, also one in another
// container. Chrome locks its databases while it runs, and the kernel ends such a
// lock with the process. SingletonLock can't say it. It stays after a stop.
func (c Chrome) inUse() (bool, error) {
	for _, at := range []string{"*", "*/*"} {
		files, _ := filepath.Glob(filepath.Join(c.Profile, "Default", at, "LOCK"))
		for _, name := range files {
			f, err := os.Open(name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return false, err
			}
			lock := syscall.Flock_t{Type: syscall.F_WRLCK}
			err = fileLock(f.Fd(), syscall.F_GETLK, &lock)
			_ = f.Close()
			if err != nil || lock.Type != syscall.F_UNLCK {
				return err == nil, err
			}
		}
	}
	var storage syscall.Statfs_t
	if err := syscall.Statfs(c.Profile, &storage); err == nil && slices.Contains(remote, uint32(storage.Type)) {
		return false, errors.New("this storage can't say who else uses it")
	}
	return false, nil
}

// alone waits for the browser of another container, which an update can leave
// running with the same profile. It stops a minute after its last connection.
// Two browsers must never write to one profile.
func (c Chrome) alone(ctx context.Context, most time.Duration) error {
	for end := time.Now().Add(most); ; {
		used, err := c.inUse()
		if err != nil {
			// Without a lock file nobody else was here. With one, a browser that
			// still ran has stopped by the end.
			host, _ := os.Hostname()
			owner, gone := os.Readlink(filepath.Join(c.Profile, "SingletonLock"))
			used = gone == nil && !strings.HasPrefix(owner, host+"-") && time.Now().Before(end)
		}
		if !used {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("another browser still uses this profile. Stop its container, for Compose with --remove-orphans")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (c Chrome) unlock() {
	for _, name := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		_ = os.Remove(filepath.Join(c.Profile, name))
	}
}

func (c Chrome) Start(ctx context.Context) (Running, error) {
	if err := c.alone(ctx, 80*time.Second); err != nil {
		return nil, err
	}
	// Left behind by a browser that is gone.
	c.unlock()
	screen := exec.Command("Xvfb", display, "-screen", "0", "2560x1600x24", "-nolisten", "tcp", "-noreset")
	if err := screen.Start(); err != nil {
		return nil, err
	}
	p := &process{chrome: exec.Command(c.Path, c.arguments()...), screen: screen, done: make(chan struct{})}
	p.chrome.Env = append(os.Environ(), "DISPLAY="+display)
	output, err := p.chrome.StderrPipe()
	if err == nil {
		err = p.waitForScreen(ctx)
	}
	if err == nil {
		err = p.chrome.Start()
	}
	if err != nil {
		_ = screen.Process.Kill()
		_ = screen.Wait()
		return nil, err
	}
	var sandbox bool
	go func() {
		defer close(p.done)
		lines := bufio.NewScanner(output)
		for lines.Scan() {
			// Pages can write here too. Look for the one message and keep none.
			sandbox = sandbox || strings.Contains(lines.Text(), "No usable sandbox") || strings.Contains(lines.Text(), "Failed to move to new namespace")
		}
		_ = p.chrome.Wait()
		// Chrome leaves them behind, and some storage has nothing better to go by.
		c.unlock()
		_ = screen.Process.Kill()
		_ = screen.Wait()
	}()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	limit := time.After(30 * time.Second)
	for {
		select {
		case <-p.done:
			if sandbox {
				return nil, ErrSandbox
			}
			return nil, errors.New("Chrome stopped while starting")
		case <-ctx.Done():
			p.Stop()
			return nil, ctx.Err()
		case <-limit:
			p.Stop()
			return nil, errors.New("Chrome took too long to start")
		case <-tick.C:
			if p.address = controlAddress(ctx); p.address != "" {
				return p, nil
			}
		}
	}
}

// controlAddress is empty until Chrome accepts connections.
func controlAddress(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+controlPort+"/json/version", nil)
	if err != nil {
		return ""
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = res.Body.Close() }()
	var about struct {
		Address string `json:"webSocketDebuggerUrl"`
	}
	if json.UnmarshalRead(res.Body, &about) != nil {
		return ""
	}
	return about.Address
}

func (p *process) waitForScreen(ctx context.Context) error {
	for range 100 {
		if _, err := os.Stat("/tmp/.X11-unix/X" + display[1:]); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return errors.New("the virtual screen did not start")
}
