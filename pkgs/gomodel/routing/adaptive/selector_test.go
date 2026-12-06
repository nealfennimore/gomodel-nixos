package adaptive

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/enterpilot/gomodel/ext"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestSelector(t *testing.T, cfg Config) (*Selector, *Metrics, *clock) {
	t.Helper()
	metrics := NewMetrics(prometheus.NewRegistry())
	s := New(cfg, metrics)
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	s.now = c.now
	s.rand = rand.New(rand.NewPCG(1, 2)).Float64
	return s, metrics, c
}

func candidates(names ...string) []ext.RouteCandidate {
	out := make([]ext.RouteCandidate, len(names))
	for i, name := range names {
		out[i] = ext.RouteCandidate{Provider: "p" + name, Model: name, Qualified: "p" + name + "/" + name}
	}
	return out
}

func outcome(c ext.RouteCandidate, status int, d time.Duration) ext.RouteOutcome {
	return ext.RouteOutcome{
		RouteTarget: ext.RouteTarget{Provider: c.Provider, Model: c.Model},
		Source:      "pool",
		StatusCode:  status,
		Duration:    d,
	}
}

func countPicks(s *Selector, req ext.RouteRequest, n int) map[string]int {
	picks := map[string]int{}
	for i := 0; i < n; i++ {
		choice, ok := s.Select(req)
		if ok {
			picks[choice]++
		}
	}
	return picks
}

func TestFasterTargetWins(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Objective = ObjectiveLatency
	s, metrics, _ := newTestSelector(t, cfg)
	cs := candidates("fast", "slow")
	s.OnAttemptEnd(outcome(cs[0], 200, 100*time.Millisecond))
	s.OnAttemptEnd(outcome(cs[1], 200, 2*time.Second))

	picks := countPicks(s, ext.RouteRequest{Source: "pool", Candidates: cs}, 2000)
	assert.Greater(t, picks[cs[0].Qualified], 1900, picks)
	assert.InDelta(t, 0.1, testutil.ToFloat64(metrics.LatencyEstimate.WithLabelValues(cs[0].Qualified)), 1e-9)
}

func TestInflightLoadShiftsTraffic(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Objective = ObjectiveLatency
	s, _, _ := newTestSelector(t, cfg)
	cs := candidates("a", "b")
	s.OnAttemptEnd(outcome(cs[0], 200, 100*time.Millisecond))
	s.OnAttemptEnd(outcome(cs[1], 200, 100*time.Millisecond))
	for i := 0; i < 5; i++ {
		s.OnAttemptStart(ext.RouteTarget{Provider: cs[0].Provider, Model: cs[0].Model})
	}
	// a wins only when it is drawn twice: one time in four.
	picks := countPicks(s, ext.RouteRequest{Source: "pool", Candidates: cs}, 400)
	assert.InDelta(t, 300, picks[cs[1].Qualified], 40, picks)
}

func TestCooldowns(t *testing.T) {
	tests := []struct {
		name     string
		statuses []int
		cooldown time.Duration
	}{
		{"429 starts the base cooldown", []int{429}, 30 * time.Second},
		{"401 cools for the maximum", []int{401}, 5 * time.Minute},
		{"403 cools for the maximum", []int{403}, 5 * time.Minute},
		{"404 cools for the maximum", []int{404}, 5 * time.Minute},
		{"three 5xx in a row", []int{500, 502, 503}, 30 * time.Second},
		{"two 5xx do not", []int{500, 502}, 0},
		{"a success resets the 5xx run", []int{500, 502, 200, 500}, 0},
		{"400 is the client's fault", []int{400, 400, 400, 422}, 0},
		{"a 400 resets the 5xx run", []int{500, 400, 500, 400, 500}, 0},
		{"a later 429 keeps the 401 deadline", []int{401, 429}, 5 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, clk := newTestSelector(t, DefaultConfig())
			cs := candidates("a", "b")
			for _, status := range tt.statuses {
				s.OnAttemptEnd(outcome(cs[0], status, 10*time.Millisecond))
			}
			got := s.targets[cs[0].Qualified].cooldownUntil.Sub(clk.now())
			if tt.cooldown == 0 {
				assert.LessOrEqual(t, got, time.Duration(0))
				return
			}
			assert.Equal(t, tt.cooldown, got)
			picks := countPicks(s, ext.RouteRequest{Source: "pool", Candidates: cs}, 100)
			assert.Equal(t, 100, picks[cs[1].Qualified], "a cooling target is skipped")
		})
	}
}

func TestNetworkFailuresCoolDownButCancelsDoNot(t *testing.T) {
	s, metrics, clk := newTestSelector(t, DefaultConfig())
	cs := candidates("a", "b")
	for i := 0; i < 3; i++ {
		o := outcome(cs[0], 0, time.Second)
		o.Err = errors.New("connection refused")
		s.OnAttemptEnd(o)
	}
	assert.True(t, s.targets[cs[0].Qualified].cooling(clk.now()))
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.Cooldowns.WithLabelValues(cs[0].Qualified, "failures")), 0)

	for i := 0; i < 3; i++ {
		o := outcome(cs[1], 0, time.Second)
		o.Err = context.Canceled
		s.OnAttemptEnd(o)
	}
	assert.False(t, s.targets[cs[1].Qualified].cooling(clk.now()))
}

func TestCooldownDoublesUntilSuccess(t *testing.T) {
	s, _, clk := newTestSelector(t, DefaultConfig())
	cs := candidates("a", "b")
	var got []time.Duration
	for i := 0; i < 6; i++ {
		s.OnAttemptEnd(outcome(cs[0], 429, 0))
		got = append(got, s.targets[cs[0].Qualified].cooldownUntil.Sub(clk.now()))
	}
	assert.Equal(t, []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute,
	}, got)

	clk.advance(10 * time.Minute)
	s.OnAttemptEnd(outcome(cs[0], 200, time.Millisecond))
	s.OnAttemptEnd(outcome(cs[0], 429, 0))
	assert.Equal(t, 30*time.Second, s.targets[cs[0].Qualified].cooldownUntil.Sub(clk.now()))
}

func TestSessionPinHeldWhileHealthyAndReleasedOnCooldown(t *testing.T) {
	s, metrics, _ := newTestSelector(t, DefaultConfig())
	cs := candidates("a", "b")
	// b is much faster, but the pin on a holds while a is healthy.
	s.OnAttemptEnd(outcome(cs[0], 200, 2*time.Second))
	s.OnAttemptEnd(outcome(cs[1], 200, 10*time.Millisecond))
	req := ext.RouteRequest{Source: "pool", SessionID: "s1", SessionTarget: cs[0].Qualified, Candidates: cs}
	picks := countPicks(s, req, 50)
	assert.Equal(t, 50, picks[cs[0].Qualified])
	assert.InDelta(t, 50, testutil.ToFloat64(metrics.SessionAffinity.WithLabelValues("honored")), 0)

	s.OnAttemptEnd(outcome(cs[0], 429, 0))
	choice, ok := s.Select(req)
	require.True(t, ok)
	assert.Equal(t, cs[1].Qualified, choice)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.SessionAffinity.WithLabelValues("released")), 0)
}

func TestWarmCacheBoost(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Objective = ObjectiveLatency
	cfg.WarmCacheWeight = 1000
	s, _, clk := newTestSelector(t, cfg)
	cs := candidates("a", "b")
	o := outcome(cs[1], 200, 100*time.Millisecond)
	o.SessionID = "s1"
	s.OnAttemptEnd(o)
	s.OnAttemptEnd(outcome(cs[0], 200, 100*time.Millisecond))

	req := ext.RouteRequest{Source: "pool", SessionID: "s1", Candidates: cs}
	picks := countPicks(s, req, 500)
	assert.Greater(t, picks[cs[1].Qualified], 490, picks)

	// The warmth expires with its lifetime.
	clk.advance(11 * time.Minute)
	picks = countPicks(s, req, 2000)
	assert.Greater(t, picks[cs[0].Qualified], 600, picks)

	// A cooling target loses the boost.
	o.SessionID = "s2"
	s.OnAttemptEnd(o)
	s.OnAttemptEnd(outcome(cs[1], 429, 0))
	picks = countPicks(s, ext.RouteRequest{Source: "pool", SessionID: "s2", Candidates: cs}, 100)
	assert.Equal(t, 100, picks[cs[0].Qualified])
}

func TestCostObjectiveWeights(t *testing.T) {
	cheap, dear := 1.0, 2.0
	cs := candidates("cheap", "dear")
	cs[0].InputPerMtok, cs[1].InputPerMtok = &cheap, &dear
	cfg := DefaultConfig()
	for objective, want := range map[Objective]float64{
		ObjectiveLatency:  1,
		ObjectiveBalanced: 0.5,
		ObjectiveCost:     0.25,
	} {
		cfg.Objective = objective
		s, _, clk := newTestSelector(t, cfg)
		weights := s.weights(cs, "", clk.now())
		assert.InDelta(t, want, weights[1]/weights[0], 1e-9, objective)
	}
}

func TestWeightFloor(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Objective = ObjectiveLatency
	cfg.MinWeightFraction = 0.2
	s, _, clk := newTestSelector(t, cfg)
	cs := candidates("fast", "slow")
	s.OnAttemptEnd(outcome(cs[0], 200, 10*time.Millisecond))
	s.OnAttemptEnd(outcome(cs[1], 200, 10*time.Second))
	weights := s.weights(cs, "", clk.now())
	assert.InDelta(t, 0.2, weights[1]/weights[0], 1e-9)
}

func TestAllCoolingPicksTheEarliestEnd(t *testing.T) {
	s, _, _ := newTestSelector(t, DefaultConfig())
	cs := candidates("a", "b")
	s.OnAttemptEnd(outcome(cs[0], 401, 0))
	s.OnAttemptEnd(outcome(cs[1], 429, 0))
	choice, ok := s.Select(ext.RouteRequest{Source: "pool", Candidates: cs})
	require.True(t, ok)
	assert.Equal(t, cs[1].Qualified, choice)
}

func TestPeakEWMA(t *testing.T) {
	s, _, clk := newTestSelector(t, DefaultConfig())
	tgt := &target{}
	s.sample(tgt, 100*time.Millisecond, clk.now())
	assert.InDelta(t, 0.1, tgt.ewma, 1e-9)
	s.sample(tgt, time.Second, clk.now())
	assert.InDelta(t, 1.0, tgt.ewma, 1e-9, "a slower sample replaces the estimate")
	clk.advance(10 * time.Second)
	s.sample(tgt, 0, clk.now())
	assert.InDelta(t, 1.0, tgt.ewma, 1e-9, "a zero duration is ignored")
	s.sample(tgt, 100*time.Millisecond, clk.now())
	assert.Greater(t, tgt.ewma, 0.1)
	assert.Less(t, tgt.ewma, 1.0)
}

func TestDeclinesWithoutCandidates(t *testing.T) {
	s, metrics, _ := newTestSelector(t, DefaultConfig())
	_, ok := s.Select(ext.RouteRequest{Source: "pool"})
	assert.False(t, ok)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.Declines.WithLabelValues("no_candidates")), 0)
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		EnvObjective:         "cost",
		EnvMinWeightFraction: "0.1",
		EnvCooldownBase:      "1m",
		EnvCooldownMax:       "10m",
		EnvWarmCacheWeight:   "4",
		EnvWarmCacheTTL:      "5m",
		EnvEnabled:           "false",
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	require.NoError(t, err)
	assert.Equal(t, Config{
		Enabled: false, Objective: ObjectiveCost, MinWeightFraction: 0.1,
		CooldownBase: time.Minute, CooldownMax: 10 * time.Minute,
		WarmCacheWeight: 4, WarmCacheTTL: 5 * time.Minute,
		ObjectiveLocked: true,
	}, cfg)

	cfg, err = ConfigFromEnv(func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	assert.Equal(t, DefaultConfig(), cfg)

	bad := map[string]string{
		EnvObjective:         "fastest",
		EnvMinWeightFraction: "0.9",
		EnvCooldownBase:      "10m",
		EnvCooldownMax:       "1m",
	}
	_, err = ConfigFromEnv(func(k string) (string, bool) { v, ok := bad[k]; return v, ok })
	require.Error(t, err)
	for _, key := range []string{EnvObjective, EnvMinWeightFraction, EnvCooldownMax} {
		assert.Contains(t, err.Error(), key)
	}
}
