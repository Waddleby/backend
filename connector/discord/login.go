package discord

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// RemoteAuthGateway is Discord's undocumented desktop side of QR sign-in.
// The session it yields is a full personal account token, not an OAuth grant.
const RemoteAuthGateway = "wss://remote-auth-gateway.discord.gg/?v=2"

const (
	qrPrefix          = "https://discord.com/ra/"
	defaultLoginLimit = 2 * time.Minute
	maxLoginLimit     = 10 * time.Minute
)

var (
	ErrLoginCancelled   = errors.New("cancelled Discord sign-in")
	ErrLoginExpired     = errors.New("expired Discord sign-in")
	ErrLoginUnavailable = errors.New("cannot sign in to Discord")
	ErrLoginRejected    = errors.New("sign-in rejected by Discord")
	ErrLoginCaptcha     = errors.New("sign-in requires a Discord CAPTCHA")

	errLoginTimeout     = errors.New("login timeout")
	errLoginHeartbeat   = errors.New("heartbeat not acknowledged")
	errLoginUnavailable = errors.New("login transport unavailable")
)

// LoginStatus is safe to show to the owner. It never includes a token.
type LoginStatus struct {
	URL      string    `json:"url,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	State    string    `json:"state"`
	UserID   string    `json:"userId,omitempty"`
	Username string    `json:"username,omitempty"`
	Expires  time.Time `json:"expires,omitzero"`
}

// Identity is returned only to the trusted host that stores credentials.
type Identity struct {
	UserID   string
	Username string
	Token    string
}

// LoginConfig is optional wiring for tests and synthetic peers. Empty values
// use Discord's public gateway and its one-time ticket exchange.
type LoginConfig struct {
	GatewayURL string
	Exchange   func(ctx context.Context, ticket string) (encryptedToken string, err error)
}

type loginPacket struct {
	Op                   string `json:"op"`
	EncodedPublicKey     string `json:"encoded_public_key"`
	EncryptedNonce       string `json:"encrypted_nonce"`
	Nonce                string `json:"nonce"`
	Fingerprint          string `json:"fingerprint"`
	EncryptedUserPayload string `json:"encrypted_user_payload"`
	Ticket               string `json:"ticket"`
	HeartbeatInterval    int    `json:"heartbeat_interval"`
	TimeoutMS            int    `json:"timeout_ms"`
}

// Login is one short-lived remote-auth session. StartLogin owns the outbound
// WebSocket; callers only observe its status and wait for the identity.
type Login struct {
	cfg    LoginConfig
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	status   LoginStatus
	identity Identity
	err      error
	finished bool
}

// StartLogin starts one QR sign-in attempt. Cancelling ctx or calling Close
// ends the attempt and closes its WebSocket.
func StartLogin(ctx context.Context, cfg LoginConfig) *Login {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.GatewayURL == "" {
		cfg.GatewayURL = RemoteAuthGateway
	}
	if cfg.Exchange == nil {
		cfg.Exchange = exchangeTicket
	}
	parent, cancel := context.WithCancel(ctx)
	l := &Login{cfg: cfg, ctx: parent, cancel: cancel, done: make(chan struct{}), status: LoginStatus{State: "starting"}}
	go l.run()
	return l
}

// Status returns a snapshot without any secret material.
func (l *Login) Status() LoginStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

// Close cancels the attempt. It is safe to call more than once.
func (l *Login) Close() {
	l.cancel()
}

// Wait blocks until the attempt completes, fails, or ctx is cancelled.
func (l *Login) Wait(ctx context.Context) (Identity, error) {
	select {
	case <-l.done:
	case <-ctx.Done():
		l.Close()
		return Identity{}, ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.identity, l.err
}

func (l *Login) update(fn func(*LoginStatus)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.finished {
		fn(&l.status)
	}
}

func (l *Login) finish(identity Identity, err error, state, reason string) {
	l.mu.Lock()
	if !l.finished {
		l.finished = true
		l.identity = identity
		l.err = err
		l.status.State = state
		l.status.Reason = reason
		l.status.URL = ""
		l.status.Expires = time.Time{}
		if identity.UserID != "" {
			l.status.UserID = identity.UserID
		}
		if identity.Username != "" {
			l.status.Username = identity.Username
		}
		close(l.done)
	}
	l.mu.Unlock()
}

func (l *Login) run() {
	ctx, cancel := context.WithCancelCause(l.ctx)
	defer cancel(nil)
	defer l.cancel()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		l.finish(Identity{}, ErrLoginUnavailable, "failed", "unavailable")
		return
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		l.finish(Identity{}, ErrLoginUnavailable, "failed", "unavailable")
		return
	}
	encodedKey := base64.StdEncoding.EncodeToString(spki)
	fingerprint := base64.RawURLEncoding.EncodeToString(func() []byte {
		sum := sha256.Sum256(spki)
		return sum[:]
	}())

	headers := make(http.Header)
	for name, value := range discordgo.DroidWSHeaders {
		if strings.EqualFold(name, "Accept-Encoding") {
			continue
		}
		headers.Set(name, value)
	}
	headers.Set("Origin", "https://discord.com")

	dial, stop := context.WithTimeout(ctx, 20*time.Second)
	conn, _, err := websocket.Dial(dial, l.cfg.GatewayURL, &websocket.DialOptions{HTTPHeader: headers})
	stop()
	if err != nil {
		l.failed(ctx, err)
		return
	}
	defer func() { _ = conn.CloseNow() }()

	var writeMu sync.Mutex
	write := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, done := context.WithTimeout(ctx, 10*time.Second)
		defer done()
		return wsjson.Write(wctx, conn, v)
	}

	var timer *time.Timer
	var deadline time.Time
	heartbeatDone := make(chan struct{})
	close(heartbeatDone)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		cancel(nil)
		<-heartbeatDone
	}()
	var acknowledged atomic.Int32
	var greeted, proved bool
	var userID, username string

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			l.failed(ctx, err)
			return
		}
		if typ != websocket.MessageText {
			l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
			return
		}
		var packet loginPacket
		if json.Unmarshal(data, &packet) != nil {
			l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
			return
		}
		switch packet.Op {
		case "hello":
			if greeted {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			greeted = true
			limit := defaultLoginLimit
			if packet.TimeoutMS > 0 {
				limit = min(time.Duration(packet.TimeoutMS)*time.Millisecond, maxLoginLimit)
			}
			interval := time.Duration(packet.HeartbeatInterval) * time.Millisecond
			if interval <= 0 {
				interval = 30 * time.Second
			}
			deadline = time.Now().Add(limit)
			l.update(func(s *LoginStatus) { s.Expires = deadline })
			timer = time.AfterFunc(limit, func() { cancel(errLoginTimeout) })
			heartbeatDone = make(chan struct{})
			go func() {
				defer close(heartbeatDone)
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						if acknowledged.Load() > 0 {
							cancel(errLoginHeartbeat)
							return
						}
						if err := write(map[string]string{"op": "heartbeat"}); err != nil {
							cancel(errLoginHeartbeat)
							return
						}
						acknowledged.Add(1)
					}
				}
			}()
			if err := write(map[string]string{"op": "init", "encoded_public_key": encodedKey}); err != nil {
				l.failed(ctx, err)
				return
			}
		case "nonce_proof":
			if !greeted || proved || packet.EncryptedNonce == "" {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			nonce, err := decryptLogin(key, packet.EncryptedNonce)
			if err != nil {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			proved = true
			if err := write(map[string]string{"op": "nonce_proof", "nonce": base64.RawURLEncoding.EncodeToString(nonce)}); err != nil {
				l.failed(ctx, err)
				return
			}
		case "pending_remote_init":
			if !proved || packet.Fingerprint != fingerprint {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			l.update(func(s *LoginStatus) {
				s.State = "qr"
				s.URL = qrPrefix + fingerprint
				s.Expires = deadline
			})
		case "pending_ticket":
			if !proved {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			payload, err := decryptLogin(key, packet.EncryptedUserPayload)
			if err != nil {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			parts := strings.SplitN(string(payload), ":", 4)
			if len(parts) != 4 || !ValidSnowflake(parts[0]) || !loginName(parts[3]) {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			userID, username = parts[0], parts[3]
			l.update(func(s *LoginStatus) {
				s.State = "scanned"
				s.UserID = userID
				s.Username = username
			})
		case "pending_login":
			if !proved || userID == "" || packet.Ticket == "" || len(packet.Ticket) > 2048 {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			l.update(func(s *LoginStatus) { s.State = "approving" })
			encrypted, err := l.cfg.Exchange(ctx, packet.Ticket)
			if err != nil {
				if errors.Is(err, ErrLoginCaptcha) {
					l.finish(Identity{}, ErrLoginCaptcha, "failed", "captcha")
					return
				}
				l.failed(ctx, err)
				return
			}
			token, err := decryptLogin(key, encrypted)
			if err != nil || !loginToken(string(token)) {
				l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
				return
			}
			identity := Identity{UserID: userID, Username: username, Token: string(token)}
			l.finish(identity, nil, "completed", "")
			return
		case "cancel":
			l.finish(Identity{}, ErrLoginCancelled, "cancelled", "cancelled")
			return
		case "heartbeat_ack":
			for {
				n := acknowledged.Load()
				if n <= 0 || acknowledged.CompareAndSwap(n, n-1) {
					break
				}
			}
		default:
			l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
			return
		}
	}
}

func (l *Login) failed(ctx context.Context, err error) {
	cause := context.Cause(ctx)
	switch {
	case errors.Is(cause, errLoginTimeout):
		l.finish(Identity{}, ErrLoginExpired, "expired", "timeout")
	case errors.Is(cause, errLoginUnavailable) || errors.Is(cause, errLoginHeartbeat):
		l.finish(Identity{}, ErrLoginUnavailable, "failed", "unavailable")
	case l.ctx.Err() != nil || errors.Is(cause, context.Canceled) && ctx.Err() != nil:
		l.finish(Identity{}, ErrLoginCancelled, "cancelled", "cancelled")
	case ctx.Err() != nil:
		l.finish(Identity{}, ErrLoginCancelled, "cancelled", "cancelled")
	default:
		switch websocket.CloseStatus(err) {
		case 4003:
			l.finish(Identity{}, ErrLoginExpired, "expired", "timeout")
		case websocket.StatusNormalClosure:
			l.finish(Identity{}, ErrLoginCancelled, "cancelled", "cancelled")
		case 4000, 4001, 4002:
			l.finish(Identity{}, ErrLoginRejected, "failed", "rejected")
		default:
			l.finish(Identity{}, ErrLoginUnavailable, "failed", "unavailable")
		}
	}
}

func decryptLogin(key *rsa.PrivateKey, encoded string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	return rsa.DecryptOAEP(sha256.New(), rand.Reader, key, raw, nil)
}

func loginName(name string) bool {
	return name != "" && utf8.ValidString(name) && len(name) <= 128 && strings.TrimSpace(name) != "" && !strings.ContainsFunc(name, unicode.IsControl)
}

func loginToken(token string) bool {
	return token != "" && len(token) <= 4096 && utf8.ValidString(token) && !strings.ContainsAny(token, " \r\n\t")
}

// exchangeTicket asks Discord once for the encrypted session token. It never
// retries: an ambiguous response could have spent the single-use ticket.
func exchangeTicket(ctx context.Context, ticket string) (string, error) {
	s, err := discordgo.New("")
	if err != nil {
		return "", ErrLoginUnavailable
	}
	s.MaxRestRetries = 0
	s.ShouldRetryOnRateLimit = false
	s.Client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: denyRedirect}
	body, err := s.RequestWithBucketID("POST", discordgo.EndpointRemoteAuthLogin, struct {
		Ticket string `json:"ticket"`
	}{ticket}, discordgo.EndpointRemoteAuthLogin, discordgo.WithContext(ctx))
	if err != nil {
		if r, ok := errors.AsType[*discordgo.RESTError](err); ok && r.Response != nil && r.Response.StatusCode == http.StatusBadRequest && bytes.Contains(r.ResponseBody, []byte("captcha")) {
			return "", ErrLoginCaptcha
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if r, ok := errors.AsType[*discordgo.RESTError](err); ok && r.Response != nil && r.Response.StatusCode >= 400 && r.Response.StatusCode < 500 && r.Response.StatusCode != http.StatusTooManyRequests && r.Response.StatusCode != http.StatusRequestTimeout {
			return "", ErrLoginRejected
		}
		return "", ErrLoginUnavailable
	}
	var response struct {
		EncryptedToken string `json:"encrypted_token"`
	}
	if json.Unmarshal(body, &response) != nil || response.EncryptedToken == "" {
		return "", ErrLoginRejected
	}
	return response.EncryptedToken, nil
}
