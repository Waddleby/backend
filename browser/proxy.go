// Package browser holds the two guards around the optional Chrome container.
// The relay decides who may control Chrome, the proxy where Chrome may connect.
package browser

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// Everything that is not public IPv4. The chart's network policies use the same
// list, and a test compares them.
var reserved = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
	"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
)

func prefixes(values ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(values))
	for i, v := range values {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

var errRefused = errors.New("address is not on the public web")

// Proxy forwards web traffic to public addresses only. It never decrypts HTTPS.
type Proxy struct {
	// Blocked adds public addresses that belong to the installation.
	Blocked []netip.Prefix
	resolve func(context.Context, string) ([]netip.Addr, error)
	connect func(context.Context, netip.AddrPort) (net.Conn, error)
}

func NewProxy(blocked []netip.Prefix) *Proxy {
	var dialer net.Dialer
	return &Proxy{
		Blocked: blocked,
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		},
		connect: func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", to.String())
		},
	}
}

func (p *Proxy) public(a netip.Addr) bool {
	inside := func(n netip.Prefix) bool { return n.Contains(a) }
	return a.Is4() && !slices.ContainsFunc(reserved, inside) && !slices.ContainsFunc(p.Blocked, inside)
}

// dial connects to the address it checked, so a name cannot resolve to
// something else in between. One private address refuses the whole name.
func (p *Proxy) dial(ctx context.Context, _, target string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil || port != "80" && port != "443" {
		return nil, errRefused
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	addrs, err := p.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
		if !p.public(addrs[i]) {
			return nil, errRefused
		}
	}
	err = errRefused
	for _, a := range addrs {
		var conn net.Conn
		if conn, err = p.connect(ctx, netip.AddrPortFrom(a, map[string]uint16{"80": 80, "443": 443}[port])); err == nil {
			return conn, nil
		}
	}
	return nil, err
}

func refuse(w http.ResponseWriter, err error) {
	if errors.Is(err, errRefused) {
		slog.Info("browser connection refused")
		http.Error(w, "This address is not on the public web.", http.StatusForbidden)
		return
	}
	http.Error(w, "The site could not be reached.", http.StatusBadGateway)
}

func (p *Proxy) Handler() http.Handler {
	plain := &httputil.ReverseProxy{
		Rewrite:      func(*httputil.ProxyRequest) {},
		Transport:    &http.Transport{DialContext: p.dial, DisableCompression: true, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: time.Minute},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) { refuse(w, err) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodConnect:
			p.tunnel(w, r)
		case r.URL.Scheme == "http" && r.URL.Host != "" && r.URL.User == nil:
			plain.ServeHTTP(w, r)
		default:
			http.Error(w, "Use this address as a proxy.", http.StatusBadRequest)
		}
	})
}

func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	up, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		refuse(w, err)
		return
	}
	defer func() { _ = up.Close() }()
	control := http.NewResponseController(w)
	// A page can keep a connection open for as long as its tab lives.
	_ = control.SetReadDeadline(time.Time{})
	_ = control.SetWriteDeadline(time.Time{})
	down, buffered, err := control.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = down.Close() }()
	if _, err = io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	var both sync.WaitGroup
	both.Go(func() { _, _ = io.Copy(up, buffered); closeWrite(up) })
	both.Go(func() { _, _ = io.Copy(down, up); closeWrite(down) })
	both.Wait()
}

func closeWrite(c net.Conn) {
	if half, ok := c.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = c.Close()
}

// ParseBlocked reads a comma-separated list of extra networks to refuse.
func ParseBlocked(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(list, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		n, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, err
		}
		out = append(out, n.Masked())
	}
	return out, nil
}
