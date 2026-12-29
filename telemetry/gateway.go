package telemetry

import (
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"waddleby.local/waddleby/turn"
)

type Metrics struct {
	serviceMetrics
	registry  *prometheus.Registry
	calls     *prometheus.CounterVec
	duration  *prometheus.HistogramVec
	active    *prometheus.GaugeVec
	providers *prometheus.CounterVec
	reviews   *prometheus.CounterVec
	transport *prometheus.CounterVec
	log       *slog.Logger
	mu        sync.Mutex
	next      map[string]time.Time
}

func New(role string, output io.Writer) *Metrics {
	m := &Metrics{registry: prometheus.NewRegistry(), log: Logger(role, output), next: make(map[string]time.Time)}
	m.registerService(role)
	if role != "gateway" && role != "worker" {
		return m
	}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		v := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "waddleby_gateway_" + name + "_total", Help: help}, labels)
		m.registry.MustRegister(v)
		return v
	}
	m.calls = counter("requests", "Gateway requests by operation and final outcome.", "operation", "outcome")
	m.active = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "waddleby_gateway_in_flight", Help: "Gateway operations currently executing."}, []string{"operation"})
	m.duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "waddleby_gateway_duration_seconds", Help: "Elapsed gateway operation time, including failures.", Buckets: []float64{.005, .025, .1, .25, .5, 1, 2.5, 5, 10, 15, 17, 20, 45}}, []string{"operation"})
	m.registry.MustRegister(m.active, m.duration)
	m.transport = counter("transport_errors", "Gateway RPC failures outside tool execution.", "reason")
	if role == "gateway" {
		m.providers = counter("provider_attempts", "Provider operations, including reviewed actions and discovery.", "service", "outcome")
		m.reviews = counter("review_outcomes", "One outcome per settled review or recovered ambiguous action.", "state")
		for _, state := range []string{"denied", "completed", "expired", "changed", "withdrawn", "unconfirmed", "recovered"} {
			m.reviews.WithLabelValues(state)
		}
	}
	// Seed the core series so a scraper can establish a baseline before
	// the first request, even on an idle worker.
	operations := []string{"rpc"}
	if role == "gateway" {
		operations = []string{"list", "offer", "inspect", "call", "result", "poll", "welcome", "other", "provider", "discover"}
	}
	for _, op := range operations {
		m.active.WithLabelValues(op)
		m.duration.WithLabelValues(op)
		if op != "provider" && op != "discover" {
			m.calls.WithLabelValues(op, "ok")
		}
	}
	return m
}

// Scraping only reads numeric collectors. In particular it never looks up
// policies, touches the review journal or takes the gateway lock.
func (m *Metrics) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{MaxRequestsInFlight: 2}))
	return mux
}

func operation(action string) string {
	switch action {
	case "list_mcp_tools":
		return "list"
	case "inspect_mcp_tool":
		return "inspect"
	case turn.OfferTools:
		return "offer"
	case "call_mcp_tool":
		return "call"
	case "mcp_result":
		return "result"
	case turn.GmailPoll, turn.GmailSenderCheck, turn.CalendarPoll:
		return "poll"
	case turn.WelcomeInbox:
		return "welcome"
	default:
		return "other"
	}
}
func outcome(value string) string {
	switch value {
	case "ok", "pending", "policy", "denied", "sign_in", "disabled", "arguments", "rate", "timeout", "canceled", "large", "full", "changed", "order":
		return value
	default:
		return "unavailable"
	}
}
func service(name string) string {
	switch name {
	case "feeds", "sbb", "weather", "maps", "holidays", "gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides", "github", "linear", "notion", "homeassistant", "slack", "discord", "t3code", "host", "mcp":
		return name
	default:
		return "other"
	}
}

type Timer struct {
	m            *Metrics
	op, provider string
	started      time.Time
}

func (m *Metrics) Request(action string) Timer { return m.start(operation(action), "") }
func (m *Metrics) RPC() Timer                  { return m.start("rpc", "") }
func (m *Metrics) Provider(name string, discovery bool) Timer {
	op := "provider"
	if discovery {
		op = "discover"
	}
	return m.start(op, service(name))
}
func (m *Metrics) start(op, name string) Timer {
	if m == nil || m.calls == nil {
		return Timer{}
	}
	m.active.WithLabelValues(op).Inc()
	return Timer{m, op, name, time.Now()}
}
func (t Timer) Finish(result string) {
	if t.m == nil {
		return
	}
	duration := time.Since(t.started).Seconds()
	t.m.active.WithLabelValues(t.op).Dec()
	t.m.duration.WithLabelValues(t.op).Observe(duration)
	result = outcome(result)
	if t.provider != "" && t.m.providers != nil {
		t.m.providers.WithLabelValues(t.provider, result).Inc()
		if result != "ok" && result != "canceled" && result != "policy" {
			t.m.warn(t.provider, result)
		}
		return
	}
	t.m.calls.WithLabelValues(t.op, result).Inc()
	if result == "unavailable" || result == "timeout" || result == "full" || result == "large" {
		t.m.warn(t.op, result)
	}
}
func (m *Metrics) Review(state string) {
	if m == nil || m.reviews == nil {
		return
	}
	switch state {
	case "denied", "completed", "expired", "changed", "withdrawn", "unconfirmed", "recovered":
		m.reviews.WithLabelValues(state).Inc()
		if state == "unconfirmed" || state == "recovered" {
			m.log.Warn("gateway review outcome uncertain", "component", "gateway", "state", state)
		}
	}
}
func (m *Metrics) Transport(reason string) {
	if m == nil || m.transport == nil {
		return
	}
	switch reason {
	case "request_size", "reply_subject", "decode", "response_size", "respond", "subscribe", "publish", "receive", "timeout", "empty", "resume", "journal":
	default:
		reason = "other"
	}
	m.transport.WithLabelValues(reason).Inc()
	m.warn("transport", reason)
}

// Limit repeated diagnostics, never counters. Both keys have finite vocabularies.
func (m *Metrics) warn(source, reason string) { m.warning("gateway", source, reason) }
func (m *Metrics) warning(component, source, reason string) {
	key := component + "/" + source + "/" + reason
	now := time.Now()
	m.mu.Lock()
	if now.Before(m.next[key]) {
		m.mu.Unlock()
		return
	}
	m.next[key] = now.Add(time.Minute)
	m.mu.Unlock()
	m.log.Warn("operation failed", "component", component, "source", source, "reason", reason)
}
