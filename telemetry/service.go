// Package telemetry records bounded service signals. It owns no account data
// or credentials and never issues a database query or RPC while scraping.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

type serviceMetrics struct {
	events     *prometheus.CounterVec
	latency    *prometheus.HistogramVec
	clock      *prometheus.HistogramVec
	running    *prometheus.GaugeVec
	slots      *prometheus.GaugeVec
	tokens     *prometheus.CounterVec
	retries    prometheus.Counter
	firstEvent prometheus.Histogram
	blocked    *prometheus.GaugeVec
	waiting    prometheus.Gauge
	steps      *prometheus.HistogramVec
	connected  *prometheus.CounterVec
}

func (m *Metrics) registerService(role string) {
	m.events = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "waddleby_operations_total", Help: "Completed operations by fixed stage and outcome."}, []string{"operation", "outcome"})
	m.latency = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "waddleby_operation_duration_seconds", Help: "Wall time by service operation.", Buckets: []float64{.001, .005, .025, .1, .25, .5, 1, 2.5, 5, 10, 20, 45, 90, 120, 130}}, []string{"operation"})
	m.clock = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "waddleby_sync_clock_duration_seconds", Help: "Sync clock query and lock lifetime by writer.", Buckets: []float64{.0001, .0005, .001, .005, .025, .1, .25, .5, 1, 2.5, 5, 10, 30}}, []string{"phase", "writer"})
	m.running = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "waddleby_operations_in_flight", Help: "Service operations executing now."}, []string{"operation"})
	m.slots = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "waddleby_slots", Help: "Configured or reserved inference slots by lane."}, []string{"lane"})
	m.registry.MustRegister(m.events, m.latency, m.clock, m.running, m.slots, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), collectors.NewBuildInfoCollector())
	// rate() needs a zero sample before an infrequent first failure.
	if role == "worker" {
		for _, op := range []string{"claim", "turn", "settlement", "event", "poll", "poll_cycle", "screen", "triage_rpc", "nats", "recovery", "recovery_lookup", "result_lookup", "reminder", "preferences", "area", "snooze", "connections", "collection", "uploads", "commitments", "monitors", "planning", "prices", "documents", "reviews", "preparation", "morning", "schedule", "evening", "expiry", "outage"} {
			m.events.WithLabelValues(op, "error")
			m.events.WithLabelValues(op, "timeout")
		}
		for _, op := range []string{"settlement", "event"} {
			m.events.WithLabelValues(op, "failed")
		}
		m.events.WithLabelValues("settlement", "commit_failed")
		m.events.WithLabelValues("answer", "rejected")
		m.events.WithLabelValues("answer", "discarded")
		m.events.WithLabelValues("event", "abandoned")
		m.blocked = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "waddleby_model_unavailable", Help: "One while background work waits because the model provider gives no answer."}, []string{"problem"})
		m.waiting = prometheus.NewGauge(prometheus.GaugeOpts{Name: "waddleby_updates_waiting", Help: "Updates kept until the model provider answers again."})
		m.registry.MustRegister(m.blocked, m.waiting)
		m.Waiting("", 0)
	}
	if role == "agent" {
		m.tokens = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "waddleby_model_tokens_total", Help: "Reported provider tokens by role. Cached tokens are part of input. First tokens belong to the first request of a turn and are part of the others."}, []string{"kind", "role"})
		m.retries = prometheus.NewCounter(prometheus.CounterOpts{Name: "waddleby_model_retries_total", Help: "Reported provider retries."})
		m.firstEvent = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "waddleby_model_first_event_seconds", Help: "Time to first model event when available.", Buckets: []float64{.1, .25, .5, 1, 2.5, 5, 10, 20, 45, 90, 120}})
		m.steps = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "waddleby_model_steps", Help: "Model requests of one completed turn. Waited turns answer a person.", Buckets: []float64{1, 2, 3, 4, 5, 6, 8, 10, 14}}, []string{"waited"})
		m.connected = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "waddleby_connected_tools_total", Help: "Calls of connected tools in turns with likely tools. Found is offered, recent or searched."}, []string{"service", "found"})
		m.registry.MustRegister(m.tokens, m.retries, m.firstEvent, m.steps, m.connected)
	}
}

func Reason(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, turn.ErrOverloaded):
		return "overloaded"
	case errors.Is(err, turn.ErrBusy):
		return "busy"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "error"
	}
}

// Keep the vocabulary closed even when a method or status came over the wire.
func stage(key string) string {
	switch key {
	case "result_lookup", "http_chat", "http_auth", "http_files", "http_socket", "http_voice", "http_settings", "http_hooks", "http_other", "http_ready",
		"socket", "socket_read", "socket_send", "socket_work", "socket_memory", "socket_file", "socket_invalid",
		"clock_wait", "clock_hold", "chat_send", "claim", "turn", "interactive", "background", "incident", "settlement", "recovery", "recovery_lookup", "push",
		"reminder", "preferences", "area", "snooze", "connections", "collection", "uploads", "commitments", "monitors", "planning", "prices", "documents", "reviews", "preparation", "morning", "schedule", "evening", "expiry", "outage", "answer", "agent", "admission", "publish", "plan", "triage", "screen", "triage_rpc", "poll", "poll_cycle", "webhook", "slack", "discord", "meet", "event", "nats":
		return key
	default:
		return "other"
	}
}
func status(key string) string {
	switch key {
	case "ok", "local", "checking", "budget", "error", "canceled", "timeout", "busy", "invalid", "unavailable", "failed", "rejected", "retry", "unregistered", "duplicate", "new", "fallback", "accepted", "stale", "abandoned", "no_responder", "deferred", "rate", "recovered", "commit_failed", "superseded", "discarded", "overloaded", "rate_limit", "closed", "processed", "policy", "denied", "sign_in", "disabled", "2xx", "3xx", "4xx", "5xx":
		return key
	default:
		return "other"
	}
}

// AddFailures counts jobs retired together by a committed lease sweep.
func (m *Metrics) AddFailures(op string, n int) {
	if m != nil && n > 0 {
		m.events.WithLabelValues(stage(op), "failed").Add(float64(n))
	}
}

func (m *Metrics) Count(op, result string) {
	if m != nil {
		m.events.WithLabelValues(stage(op), status(result)).Inc()
	}
}

// Refused reports finished model output that a check turned down. The part is
// "answer" if nothing was left, or the one field that was left out.
func (m *Metrics) Refused(part string) {
	outcome := "discarded"
	switch part {
	case "answer":
		outcome = "rejected"
	case "starter", "suggestion", "draft":
	default:
		part = "other"
	}
	m.Count("answer", outcome)
	if m != nil {
		m.warning("service", "answer", part)
	}
}

type Span struct {
	m      *Metrics
	op     string
	start  time.Time
	writer string
}

func (m *Metrics) Begin(op string) Span {
	if m == nil {
		return Span{}
	}
	op = stage(op)
	m.running.WithLabelValues(op).Inc()
	return Span{m: m, op: op, start: time.Now()}
}

// BeginClock preserves the aggregate operation series. Bound the additional
// dimension here so command IDs and other request data cannot become labels.
func (m *Metrics) BeginClock(phase, writer string) Span {
	span := m.Begin(phase)
	switch writer {
	case "send", "attachment", "work", "exchange", "background", "worker_report", "dispatch", "memory_review", "memory", "push", "recall", "recovery", "requeue", "claim", "finish":
		span.writer = writer
	default:
		span.writer = "other"
	}
	return span
}

func (s Span) End(result string) {
	if s.m == nil {
		return
	}
	s.m.running.WithLabelValues(s.op).Dec()
	elapsed := time.Since(s.start).Seconds()
	s.m.latency.WithLabelValues(s.op).Observe(elapsed)
	if s.writer != "" {
		s.m.clock.WithLabelValues(s.op, s.writer).Observe(elapsed)
	}
	s.m.events.WithLabelValues(s.op, status(result)).Inc()
}

func (m *Metrics) Slots(lane string, count int) {
	if m == nil {
		return
	}
	switch lane {
	case "capacity", "reserved", "interactive", "background", "incident":
		m.slots.WithLabelValues(lane).Set(float64(count))
	}
}

// Waiting shows the one current problem, or none.
func (m *Metrics) Waiting(problem string, updates int) {
	if m == nil || m.blocked == nil {
		return
	}
	for _, p := range []turn.Problem{turn.PlanLimit, turn.SignedOut, turn.NoModel, turn.Refused, turn.Outage, turn.RateLimit, turn.NoAgent} {
		value := 0.0
		if string(p) == problem {
			value = 1
		}
		m.blocked.WithLabelValues(string(p)).Set(value)
	}
	m.waiting.Set(float64(updates))
}

func (m *Metrics) Inference(v turn.Metrics) {
	if m == nil || m.tokens == nil {
		return
	}
	role := string(v.Role)
	switch v.Role {
	case turn.Pip, turn.Robin, turn.Wren, turn.Kite, turn.Owl, turn.Lark, turn.Jay:
	default:
		role = "other"
	}
	add := func(kind string, n int64) {
		if n > 0 {
			m.tokens.WithLabelValues(kind, role).Add(float64(n))
		}
	}
	add("total", v.Tokens)
	add("input", v.Input)
	add("output", v.Output)
	if v.Cached <= v.Input {
		add("cached", v.Cached)
	}
	if v.Cache.Cached <= v.Cache.Input && v.Cache.Input <= v.Input {
		add("first_input", v.Cache.Input)
		add("first_cached", v.Cache.Cached)
	}
	if v.ProviderRetries > 0 {
		m.retries.Add(float64(v.ProviderRetries))
	}
	if v.FirstEventMS > 0 {
		m.firstEvent.Observe(float64(v.FirstEventMS) / 1000)
	}
}

// Turn counts the model requests of a completed turn, and how it came to the
// connected tools it called. Only service names become labels.
func (m *Metrics) Turn(r turn.Request, a turn.Answer) {
	if m == nil || m.steps == nil || a.Metrics.ModelRounds == 0 {
		return
	}
	m.steps.WithLabelValues(strconv.FormatBool(r.Waited)).Observe(float64(a.Metrics.ModelRounds))
	if r.Offers == nil {
		return
	}
	for _, step := range a.Steps {
		if step.Name != "call_mcp_tool" {
			continue
		}
		key := turn.ToolKey(step.Input["account"], step.Input["tool"])
		has := func(list []turn.Offer) bool {
			return slices.ContainsFunc(list, func(o turn.Offer) bool { return o.Key() == key })
		}
		found := "searched"
		if has(r.Offers.Core) {
			found = "offered"
		} else if has(r.Offers.Recent) {
			found = "recent"
		}
		m.connected.WithLabelValues(service(agenttools.Service(step.Input["account"])), found).Inc()
	}
}

func (m *Metrics) NATS(connected func() bool, reconnects func() uint64) {
	m.registry.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "waddleby_nats_connected", Help: "One while the service is connected to NATS."}, func() float64 {
			if connected() {
				return 1
			}
			return 0
		}),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "waddleby_nats_reconnects_total", Help: "NATS reconnects since process start."}, func() float64 { return float64(reconnects()) }))
}

// Operational warnings are bounded separately from counters. All callers use
// static messages and pass classified causes rather than driver error strings.
func (m *Metrics) Warn(op string, err error) {
	if !errors.Is(err, context.Canceled) {
		m.Count(op, Reason(err))
	}
	m.LogWarning(op, err)
}

// LogWarning is for operations whose outcome was already counted.
func (m *Metrics) LogWarning(op string, err error) {
	reason := Reason(err)
	if reason == "canceled" {
		return
	}
	op = stage(op)
	if m == nil {
		slog.Warn("operation failed", "operation", op, "reason", reason)
		return
	}
	m.warning("service", op, reason)
}
