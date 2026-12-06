package adaptive

import "github.com/prometheus/client_golang/prometheus"

const namespace = "gomodel_pro_routing"

// Metrics are the Prometheus collectors of the adaptive selector.
type Metrics struct {
	Selections      *prometheus.CounterVec
	Declines        *prometheus.CounterVec
	Outcomes        *prometheus.CounterVec
	Cooldowns       *prometheus.CounterVec
	SessionAffinity *prometheus.CounterVec
	LatencyEstimate *prometheus.GaugeVec
}

// NewMetrics creates the collectors and registers them with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Selections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_selections_total",
			Help: "Targets picked by the adaptive selector, by virtual model, target, and reason (pin, p2c, single, all_cooling).",
		}, []string{"source", "target", "reason"}),
		Declines: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_declines_total",
			Help: "Selections the adaptive selector declined, so core used weighted round robin.",
		}, []string{"reason"}),
		Outcomes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_outcomes_total",
			Help: "Upstream attempts observed per target, by result.",
		}, []string{"target", "result"}),
		Cooldowns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_cooldowns_total",
			Help: "Cooldowns started per target, by trigger (rate_limited, auth, not_found, failures).",
		}, []string{"target", "reason"}),
		SessionAffinity: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: namespace + "_session_affinity_total",
			Help: "Session pins honored, and pins released because their target entered a cooldown.",
		}, []string{"outcome"}),
		LatencyEstimate: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: namespace + "_latency_estimate_seconds",
			Help: "Peak-EWMA latency estimate per target (time to first byte for streams).",
		}, []string{"target"}),
	}
	if reg != nil {
		reg.MustRegister(m.Selections, m.Declines, m.Outcomes, m.Cooldowns, m.SessionAffinity, m.LatencyEstimate)
	}
	return m
}
