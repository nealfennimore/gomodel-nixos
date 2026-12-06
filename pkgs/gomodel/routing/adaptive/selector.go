// Package adaptive is a health-aware route selector for GoModel virtual
// models with strategy "adaptive": power-of-two choices over weights built
// from peak-EWMA latency, cooldowns, price, and prompt-cache warmth.
package adaptive

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/enterpilot/gomodel/ext"
)

// Name is the selector name.
const Name = "adaptive-routing"

const (
	// ewmaDecay is the time constant of the latency estimate.
	ewmaDecay = 10 * time.Second
	// failureLimit is the run of 5xx or network failures that starts a
	// cooldown.
	failureLimit = 3
	// defaultLatency is the estimate for a target without samples while no
	// other target has one either.
	defaultLatency = time.Second
)

// target is the state the selector keeps for one provider model.
type target struct {
	ewma       float64 // seconds; zero until the first sample
	lastSample time.Time
	inflight   int
	// cooldownUntil is when the current cooldown ends; level counts
	// consecutive cooldown triggers for the doubling.
	cooldownUntil time.Time
	level         int
	failures      int
}

func (t *target) cooling(now time.Time) bool {
	return now.Before(t.cooldownUntil)
}

type warmEntry struct {
	target  string
	expires time.Time
}

// Selector implements ext.RouteSelector.
type Selector struct {
	cfg     Config
	metrics *Metrics
	now     func() time.Time
	rand    func() float64

	mu        sync.Mutex
	targets   map[string]*target
	warm      map[string]warmEntry
	lastSweep time.Time
	// sources keeps the last selection of each virtual model, for the
	// admin view. There is one entry per adaptive virtual model.
	sources map[string]*sourceState
}

// sourceState is the last selection for one virtual model.
type sourceState struct {
	candidates []ext.RouteCandidate
	choice     string
	reason     string
	at         time.Time
}

var _ ext.RouteSelector = (*Selector)(nil)

// New returns a selector for cfg. metrics may be nil in tests.
func New(cfg Config, metrics *Metrics) *Selector {
	return &Selector{
		cfg:     cfg,
		metrics: metrics,
		now:     time.Now,
		rand:    rand.Float64,
		targets: map[string]*target{},
		warm:    map[string]warmEntry{},
		sources: map[string]*sourceState{},
	}
}

// SetObjective changes the objective at run time.
func (s *Selector) SetObjective(o Objective) error {
	if !o.Valid() {
		return fmt.Errorf("unknown objective %q", o)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Objective = o
	return nil
}

// Config returns the current configuration, with the current objective.
func (s *Selector) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Name implements ext.RouteSelector.
func (s *Selector) Name() string { return Name }

func (s *Selector) state(qualified string) *target {
	t, ok := s.targets[qualified]
	if !ok {
		t = &target{}
		s.targets[qualified] = t
	}
	return t
}

func warmKey(source, session string) string {
	return source + "\x00" + session
}

// Select implements ext.RouteSelector.
func (s *Selector) Select(req ext.RouteRequest) (string, bool) {
	if len(req.Candidates) == 0 {
		s.decline("no_candidates")
		return "", false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remember(req, now)

	available := make([]ext.RouteCandidate, 0, len(req.Candidates))
	for _, c := range req.Candidates {
		if !s.state(c.Qualified).cooling(now) {
			available = append(available, c)
		}
	}

	if req.SessionTarget != "" {
		if pinned, ok := s.lookup(req.Candidates, req.SessionTarget); ok {
			if !s.state(pinned.Qualified).cooling(now) {
				s.affinity("honored")
				s.selected(req.Source, pinned.Qualified, "pin")
				return pinned.Qualified, true
			}
			s.affinity("released")
		}
	}

	if len(available) == 0 {
		// Every target is cooling: use the one whose cooldown ends first.
		best := req.Candidates[0]
		for _, c := range req.Candidates[1:] {
			if s.state(c.Qualified).cooldownUntil.Before(s.state(best.Qualified).cooldownUntil) {
				best = c
			}
		}
		s.selected(req.Source, best.Qualified, "all_cooling")
		return best.Qualified, true
	}
	if len(available) == 1 {
		s.selected(req.Source, available[0].Qualified, "single")
		return available[0].Qualified, true
	}

	warm := ""
	if req.SessionID != "" {
		if entry, ok := s.warm[warmKey(req.Source, req.SessionID)]; ok && now.Before(entry.expires) {
			warm = entry.target
		}
	}
	weights := s.weights(available, warm, now)
	choice := s.powerOfTwo(available, weights)
	s.selected(req.Source, choice, "p2c")
	return choice, true
}

func (s *Selector) lookup(candidates []ext.RouteCandidate, qualified string) (ext.RouteCandidate, bool) {
	for _, c := range candidates {
		if c.Qualified == qualified {
			return c, true
		}
	}
	return ext.RouteCandidate{}, false
}

// latency returns the latency estimate of a target in seconds. A target
// without samples gets the mean of the measured candidates, so it is
// neither favored nor starved before its first request.
func (s *Selector) latency(qualified string, fallback float64) float64 {
	if t := s.state(qualified); t.ewma > 0 {
		return t.ewma
	}
	return fallback
}

func (s *Selector) meanLatency(candidates []ext.RouteCandidate) float64 {
	sum, n := 0.0, 0
	for _, c := range candidates {
		if t := s.state(c.Qualified); t.ewma > 0 {
			sum += t.ewma
			n++
		}
	}
	if n == 0 {
		return defaultLatency.Seconds()
	}
	return sum / float64(n)
}

// price returns the per-Mtok price of a candidate, or 0 when unknown.
func price(c ext.RouteCandidate) float64 {
	p := 0.0
	if c.InputPerMtok != nil {
		p += *c.InputPerMtok
	}
	if c.OutputPerMtok != nil {
		p += *c.OutputPerMtok
	}
	return p
}

// weights computes the selection weight of each available candidate.
func (s *Selector) weights(candidates []ext.RouteCandidate, warm string, now time.Time) []float64 {
	fallback := s.meanLatency(candidates)
	minLatency, minPrice := math.Inf(1), math.Inf(1)
	for _, c := range candidates {
		minLatency = math.Min(minLatency, s.latency(c.Qualified, fallback))
		if p := price(c); p > 0 {
			minPrice = math.Min(minPrice, p)
		}
	}

	out := make([]float64, len(candidates))
	heaviest := 0.0
	for i, c := range candidates {
		w := c.Weight
		if w <= 0 {
			w = 1
		}
		latencyFactor := minLatency / s.latency(c.Qualified, fallback)
		costFactor := 1.0
		if p := price(c); p > 0 && !math.IsInf(minPrice, 1) {
			costFactor = minPrice / p
		}
		switch s.cfg.Objective {
		case ObjectiveLatency:
			w *= latencyFactor
		case ObjectiveCost:
			w *= latencyFactor * costFactor * costFactor
		default:
			w *= latencyFactor * costFactor
		}
		// Failures short of a cooldown already shed some traffic.
		w /= float64(1 + s.state(c.Qualified).failures)
		if c.Qualified == warm {
			w *= s.cfg.WarmCacheWeight
		}
		out[i] = w
		heaviest = math.Max(heaviest, w)
	}
	floor := heaviest * s.cfg.MinWeightFraction
	for i := range out {
		out[i] = math.Max(out[i], floor)
	}
	return out
}

// powerOfTwo draws two candidates in proportion to their weights, with
// replacement, and returns the one with the lower load: latency estimate
// times (in-flight requests + 1). Drawing with replacement keeps the weights
// in effect with two candidates: a target drawn twice wins outright.
func (s *Selector) powerOfTwo(candidates []ext.RouteCandidate, weights []float64) string {
	first := s.draw(weights)
	second := s.draw(weights)
	fallback := s.meanLatency(candidates)
	load := func(i int) float64 {
		c := candidates[i]
		return s.latency(c.Qualified, fallback) * float64(s.state(c.Qualified).inflight+1)
	}
	a, b := load(first), load(second)
	switch {
	case a < b:
		return candidates[first].Qualified
	case b < a:
		return candidates[second].Qualified
	case weights[second] > weights[first]:
		return candidates[second].Qualified
	}
	return candidates[first].Qualified
}

// draw picks an index in proportion to weights.
func (s *Selector) draw(weights []float64) int {
	total := 0.0
	for _, w := range weights {
		total += w
	}
	x := s.rand() * total
	for i, w := range weights {
		if x < w {
			return i
		}
		x -= w
	}
	return len(weights) - 1
}

// OnAttemptStart implements ext.RouteSelector.
func (s *Selector) OnAttemptStart(t ext.RouteTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state(t.Qualified()).inflight++
}

// OnAttemptEnd implements ext.RouteSelector.
func (s *Selector) OnAttemptEnd(o ext.RouteOutcome) {
	now := s.now()
	qualified := o.Qualified()
	result := classify(o)

	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.state(qualified)
	if t.inflight > 0 {
		t.inflight--
	}
	switch result {
	case resultSuccess:
		s.sample(t, o.Duration, now)
		t.failures = 0
		t.level = 0
		if o.SessionID != "" && o.Source != "" {
			s.sweepWarm(now)
			s.warm[warmKey(o.Source, o.SessionID)] = warmEntry{target: qualified, expires: now.Add(s.cfg.WarmCacheTTL)}
		}
	case resultRateLimited:
		t.failures = 0
		s.cooldown(t, qualified, "rate_limited", s.backoff(t), now)
	case resultAuth, resultNotFound:
		t.failures = 0
		s.cooldown(t, qualified, string(result), s.cfg.CooldownMax, now)
	case resultClientError:
		// The target answered correctly, so the run of consecutive server or
		// network failures ends here.
		t.failures = 0
	case resultServerError, resultNetwork:
		s.sample(t, o.Duration, now)
		t.failures++
		if t.failures >= failureLimit {
			t.failures = 0
			s.cooldown(t, qualified, "failures", s.backoff(t), now)
		}
	}
	if s.metrics != nil {
		s.metrics.Outcomes.WithLabelValues(qualified, string(result)).Inc()
		if t.ewma > 0 {
			s.metrics.LatencyEstimate.WithLabelValues(qualified).Set(t.ewma)
		}
	}
}

// backoff returns the next doubling cooldown, capped at the maximum.
func (s *Selector) backoff(t *target) time.Duration {
	d := s.cfg.CooldownBase
	for i := 0; i < t.level && d < s.cfg.CooldownMax; i++ {
		d *= 2
	}
	return min(d, s.cfg.CooldownMax)
}

func (s *Selector) cooldown(t *target, qualified, reason string, d time.Duration, now time.Time) {
	// A shorter cooldown never cuts an active longer one short: a 429 that
	// ends after a 401 must keep the 401 deadline.
	if until := now.Add(d); until.After(t.cooldownUntil) {
		t.cooldownUntil = until
	}
	t.level++
	if s.metrics != nil {
		s.metrics.Cooldowns.WithLabelValues(qualified, reason).Inc()
	}
}

// sample feeds a latency sample into the peak-EWMA estimate: a slower sample
// replaces the estimate at once, a faster one is blended in with a weight
// that grows with the time since the last sample.
func (s *Selector) sample(t *target, d time.Duration, now time.Time) {
	if d <= 0 {
		return
	}
	x := d.Seconds()
	if t.ewma == 0 || x > t.ewma {
		t.ewma = x
	} else {
		w := math.Exp(-float64(now.Sub(t.lastSample)) / float64(ewmaDecay))
		t.ewma = t.ewma*w + x*(1-w)
	}
	t.lastSample = now
}

func (s *Selector) sweepWarm(now time.Time) {
	if now.Sub(s.lastSweep) < s.cfg.WarmCacheTTL {
		return
	}
	s.lastSweep = now
	for key, entry := range s.warm {
		if !now.Before(entry.expires) {
			delete(s.warm, key)
		}
	}
}

func (s *Selector) decline(reason string) {
	if s.metrics != nil {
		s.metrics.Declines.WithLabelValues(reason).Inc()
	}
}

func (s *Selector) affinity(outcome string) {
	if s.metrics != nil {
		s.metrics.SessionAffinity.WithLabelValues(outcome).Inc()
	}
}

func (s *Selector) selected(source, qualified, reason string) {
	if st := s.sources[source]; st != nil {
		st.choice, st.reason = qualified, reason
	}
	if s.metrics != nil {
		s.metrics.Selections.WithLabelValues(source, qualified, reason).Inc()
	}
}

type result string

const (
	resultSuccess     result = "success"
	resultRateLimited result = "rate_limited"
	resultAuth        result = "auth"
	resultNotFound    result = "not_found"
	resultServerError result = "server_error"
	resultNetwork     result = "network"
	resultClientError result = "client_error"
	resultCanceled    result = "canceled"
)

// classify maps an upstream outcome to a result.
func classify(o ext.RouteOutcome) result {
	switch code := o.StatusCode; {
	case code == http.StatusTooManyRequests:
		return resultRateLimited
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return resultAuth
	case code == http.StatusNotFound:
		return resultNotFound
	case code >= 500:
		return resultServerError
	case code >= 400:
		return resultClientError
	case o.Err != nil && errors.Is(o.Err, context.Canceled):
		// The client went away; the target did nothing wrong.
		return resultCanceled
	case o.Err != nil:
		return resultNetwork
	}
	return resultSuccess
}
