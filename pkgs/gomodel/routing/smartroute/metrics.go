package smartroute

import (
	"github.com/prometheus/client_golang/prometheus"
)

const namespace = "gomodel_pro_smartroute"

// Metrics are the Prometheus collectors of smart tier routing.
type Metrics struct {
	Requests       *prometheus.CounterVec
	Escalations    *prometheus.CounterVec
	Bypasses       *prometheus.CounterVec
	Score          *prometheus.HistogramVec
	KevDuration    prometheus.Histogram
	KevErrors      *prometheus.CounterVec
	KevProbability prometheus.Histogram
	Pins           prometheus.GaugeFunc
}

// NewMetrics creates the collectors and registers them with reg. pinCount
// reports the number of stored session pins.
func NewMetrics(reg prometheus.Registerer, pinCount func() float64) *Metrics {
	m := &Metrics{
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_requests_total",
			Help: "Routed requests by alias, selected tier, and decision source (kev, score, reasoning, pin, header).",
		}, []string{"route", "tier", "source"}),
		Escalations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_escalations_total",
			Help: "Session pins that moved from the easy tier to the hard tier.",
		}, []string{"route"}),
		Bypasses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_bypass_total",
			Help: "Requests to a routed alias that skipped classification with X-GoModel-Smart-Routing: off.",
		}, []string{"route"}),
		Score: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    namespace + "_score",
			Help:    "Deterministic score of routed requests. Use it to tune PRO_SMART_ROUTING_THRESHOLD.",
			Buckets: prometheus.LinearBuckets(0, 1, 16),
		}, []string{"route"}),
		KevDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    namespace + "_kev_duration_seconds",
			Help:    "Duration of Kev decision calls, failed calls included.",
			Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5},
		}),
		KevErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_kev_errors_total",
			Help: "Kev decisions that failed, by reason; the deterministic score decided instead.",
		}, []string{"reason"}),
		KevProbability: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    namespace + "_kev_probability",
			Help:    "Kev probability that a routed request needs the hard tier.",
			Buckets: prometheus.LinearBuckets(0.1, 0.1, 9),
		}),
	}
	m.Pins = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: namespace + "_session_pins",
		Help: "Stored session tier pins, expired ones not yet swept included.",
	}, pinCount)
	if reg != nil {
		reg.MustRegister(m.Requests, m.Escalations, m.Bypasses, m.Score, m.KevDuration, m.KevErrors, m.KevProbability, m.Pins)
	}
	return m
}
