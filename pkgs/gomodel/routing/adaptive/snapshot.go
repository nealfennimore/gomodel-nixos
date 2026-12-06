package adaptive

import (
	"math"
	"sort"
	"time"

	"github.com/enterpilot/gomodel/ext"
)

// remember records the candidates of a selection request. The caller holds
// s.mu. It keeps a copy, because core may reuse the slice.
func (s *Selector) remember(req ext.RouteRequest, now time.Time) {
	if req.Source == "" {
		return
	}
	st := s.sources[req.Source]
	if st == nil {
		st = &sourceState{}
		s.sources[req.Source] = st
	}
	st.candidates = append(st.candidates[:0], req.Candidates...)
	st.at = now
}

// TargetSnapshot is the state of one target of a virtual model.
type TargetSnapshot struct {
	Target string `json:"target"`
	// Weight is the share of selection weight the target has now, from 0
	// to 1, without session warmth. A cooling target has 0.
	Weight                   float64 `json:"weight"`
	LatencyMS                float64 `json:"latency_ms"`
	InFlight                 int     `json:"inflight"`
	Cooling                  bool    `json:"cooling"`
	CooldownRemainingSeconds float64 `json:"cooldown_remaining_seconds"`
	Failures                 int     `json:"failures"`
}

// SourceSnapshot is the state of one adaptive virtual model.
type SourceSnapshot struct {
	Name           string           `json:"name"`
	LastSelected   string           `json:"last_selected"`
	LastReason     string           `json:"last_reason"`
	LastSelectedAt time.Time        `json:"last_selected_at"`
	Targets        []TargetSnapshot `json:"targets"`
}

// Snapshot returns the state of every virtual model that the selector saw,
// sorted by name.
func (s *Selector) Snapshot() []SourceSnapshot {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]SourceSnapshot, 0, len(s.sources))
	for name, st := range s.sources {
		snap := SourceSnapshot{
			Name:           name,
			LastSelected:   st.choice,
			LastReason:     st.reason,
			LastSelectedAt: st.at.UTC(),
			Targets:        make([]TargetSnapshot, 0, len(st.candidates)),
		}
		available := make([]ext.RouteCandidate, 0, len(st.candidates))
		for _, c := range st.candidates {
			if !s.state(c.Qualified).cooling(now) {
				available = append(available, c)
			}
		}
		share := map[string]float64{}
		if len(available) > 0 {
			weights := s.weights(available, "", now)
			total := 0.0
			for _, w := range weights {
				total += w
			}
			for i, c := range available {
				if total > 0 {
					share[c.Qualified] = weights[i] / total
				}
			}
		}
		fallback := s.meanLatency(st.candidates)
		for _, c := range st.candidates {
			t := s.state(c.Qualified)
			ts := TargetSnapshot{
				Target:    c.Qualified,
				Weight:    round(share[c.Qualified], 4),
				LatencyMS: round(s.latency(c.Qualified, fallback)*1000, 1),
				InFlight:  t.inflight,
				Cooling:   t.cooling(now),
				Failures:  t.failures,
			}
			if ts.Cooling {
				ts.CooldownRemainingSeconds = round(t.cooldownUntil.Sub(now).Seconds(), 1)
			}
			snap.Targets = append(snap.Targets, ts)
		}
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func round(x float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(x*p) / p
}
