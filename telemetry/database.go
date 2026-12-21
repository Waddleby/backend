package telemetry

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// PoolStats is one consistent sample from the service's connection pool.
type PoolStats interface {
	AcquiredConns() int32
	IdleConns() int32
	TotalConns() int32
	MaxConns() int32
	AcquireCount() int64
	EmptyAcquireCount() int64
	CanceledAcquireCount() int64
	EmptyAcquireWaitTime() time.Duration
}

type poolCollector struct {
	sample                                              func() PoolStats
	connections, acquisitions, waits, canceled, waiting *prometheus.Desc
}

func (m *Metrics) Database(sample func() PoolStats) {
	m.registry.MustRegister(poolCollector{
		sample:       sample,
		connections:  prometheus.NewDesc("waddleby_db_connections", "PostgreSQL pool connections and capacity.", []string{"state"}, nil),
		acquisitions: prometheus.NewDesc("waddleby_db_acquires_total", "Successful PostgreSQL acquisitions.", nil, nil),
		waits:        prometheus.NewDesc("waddleby_db_waits_total", "Acquisitions that waited for availability.", nil, nil),
		canceled:     prometheus.NewDesc("waddleby_db_canceled_acquires_total", "Canceled acquisitions.", nil, nil),
		waiting:      prometheus.NewDesc("waddleby_db_wait_seconds_total", "Time waiting for pool availability.", nil, nil),
	})
}
func (p poolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- p.connections
	ch <- p.acquisitions
	ch <- p.waits
	ch <- p.canceled
	ch <- p.waiting
}
func (p poolCollector) Collect(ch chan<- prometheus.Metric) {
	s := p.sample()
	ch <- prometheus.MustNewConstMetric(p.connections, prometheus.GaugeValue, float64(s.AcquiredConns()), "acquired")
	ch <- prometheus.MustNewConstMetric(p.connections, prometheus.GaugeValue, float64(s.IdleConns()), "idle")
	ch <- prometheus.MustNewConstMetric(p.connections, prometheus.GaugeValue, float64(s.TotalConns()), "total")
	ch <- prometheus.MustNewConstMetric(p.connections, prometheus.GaugeValue, float64(s.MaxConns()), "max")
	ch <- prometheus.MustNewConstMetric(p.acquisitions, prometheus.CounterValue, float64(s.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(p.waits, prometheus.CounterValue, float64(s.EmptyAcquireCount()))
	ch <- prometheus.MustNewConstMetric(p.canceled, prometheus.CounterValue, float64(s.CanceledAcquireCount()))
	ch <- prometheus.MustNewConstMetric(p.waiting, prometheus.CounterValue, s.EmptyAcquireWaitTime().Seconds())
}
