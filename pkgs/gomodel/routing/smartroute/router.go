package smartroute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/enterpilot/gomodel/ext"
)

// Request and response headers from the public documentation.
const (
	HeaderSmartRouting = "X-GoModel-Smart-Routing"
	HeaderTier         = "X-GoModel-Tier"
	HeaderOutTier      = "X-GoModel-Pro-Tier"
	HeaderOutTarget    = "X-GoModel-Pro-Tier-Target"
	HeaderOutScore     = "X-GoModel-Pro-Tier-Score"
)

// Decision sources, as recorded in metrics and the request log.
const (
	SourceKev       = "kev"
	SourceScore     = "score"
	SourceReasoning = "reasoning"
	SourcePin       = "pin"
	SourceHeader    = "header"
)

// Name is the rewriter name. Core scopes the rewriter's Kev calls to the
// user path "<request path>/extensions/smart-routing".
const Name = "smart-routing"

// Router is the smart tier routing rewriter.
type Router struct {
	cfg     Config
	pins    *pins
	metrics *Metrics
	logger  *slog.Logger
	now     func() time.Time

	// enabled and kevEnabled are the run-time switches; they start from
	// the configuration.
	enabled    atomic.Bool
	kevEnabled atomic.Bool

	inference atomic.Pointer[inferenceHandle]
}

type inferenceHandle struct{ ext.Inference }

var (
	_ ext.RequestRewriter = (*Router)(nil)
	_ ext.InferenceAware  = (*Router)(nil)
)

// New returns a router for cfg. metrics may be nil in tests.
func New(cfg Config, metrics *Metrics, logger *slog.Logger) *Router {
	if logger == nil {
		logger = slog.Default()
	}
	r := &Router{cfg: cfg, pins: newPins(cfg.SessionTTL), metrics: metrics, logger: logger, now: time.Now}
	r.enabled.Store(cfg.Enabled)
	r.kevEnabled.Store(cfg.KevEnabled && cfg.KevModel != "")
	return r
}

// SetEnabled turns smart tier routing on or off at run time.
func (r *Router) SetEnabled(on bool) { r.enabled.Store(on) }

// Enabled reports the run-time smart routing switch.
func (r *Router) Enabled() bool { return r.enabled.Load() }

// SetKevEnabled turns the Kev call on or off at run time. Without a Kev
// model it stays off.
func (r *Router) SetKevEnabled(on bool) { r.kevEnabled.Store(on && r.cfg.KevModel != "") }

// KevEnabled reports the run-time Kev switch.
func (r *Router) KevEnabled() bool { return r.kevEnabled.Load() }

// Config returns the configuration the router started with. The switches
// are read with Enabled and KevEnabled.
func (r *Router) Config() Config { return r.cfg }

// PinCount reports the stored session pins, for the pins gauge.
func (r *Router) PinCount() float64 { return float64(r.pins.size()) }

// Name implements ext.RequestRewriter.
func (r *Router) Name() string { return Name }

// SetInference implements ext.InferenceAware. Core calls it for each
// configuration generation, so the handle is swapped atomically.
func (r *Router) SetInference(inference ext.Inference) {
	if inference == nil {
		r.inference.Store(nil)
		return
	}
	r.inference.Store(&inferenceHandle{inference})
}

// Detail is the verdict recorded in the request log's revision detail.
type Detail struct {
	Route     string   `json:"route"`
	Tier      Tier     `json:"tier"`
	Target    string   `json:"target"`
	Source    string   `json:"source"`
	Score     int      `json:"score"`
	Threshold int      `json:"threshold"`
	Reasons   []string `json:"reasons,omitempty"`
	// Reasoning is the explicit reasoning request that forced the hard tier.
	Reasoning string `json:"reasoning,omitempty"`
	// Kev is set when Kev was asked.
	Kev *KevDetail `json:"kev,omitempty"`
	// Fallback is true when Kev was asked and failed, so the score decided.
	Fallback bool `json:"fallback,omitempty"`
	// Pin is the session pin after this request; empty without a session.
	Pin       Tier `json:"pin,omitempty"`
	Escalated bool `json:"escalated,omitempty"`
}

// KevDetail records one Kev call.
type KevDetail struct {
	Model       string   `json:"model"`
	Probability *float64 `json:"probability,omitempty"`
	Threshold   float64  `json:"threshold"`
	LatencyMS   int64    `json:"latency_ms"`
	Error       string   `json:"error,omitempty"`
}

// Rewrite implements ext.RequestRewriter. It never fails the request: an
// unparsable body or a Kev failure leaves the decision to the score or the
// body to the gateway's own validation.
func (r *Router) Rewrite(ctx context.Context, in ext.Input) (*ext.Result, error) {
	if !r.enabled.Load() || len(r.cfg.Routes) == 0 {
		return nil, nil
	}
	req, err := parseRequest(in.Body)
	if err != nil {
		return nil, nil
	}
	route, ok := r.cfg.Routes[req.Model]
	if !ok {
		return nil, nil
	}
	alias := req.Model
	if strings.EqualFold(strings.TrimSpace(in.Header.Get(HeaderSmartRouting)), "off") {
		if r.metrics != nil {
			r.metrics.Bypasses.WithLabelValues(alias).Inc()
		}
		return nil, nil
	}

	now := r.now()
	score := scoreRequest(req)
	detail := Detail{
		Route:     alias,
		Score:     score.Points,
		Threshold: r.cfg.Threshold,
		Reasons:   score.Reasons,
	}

	forced, isForced := parseTier(strings.ToLower(strings.TrimSpace(in.Header.Get(HeaderTier))))
	switch {
	case isForced:
		// A forced tier never touches the session pin.
		detail.Tier, detail.Source = forced, SourceHeader
	case req.Reasoning != "":
		detail.Tier, detail.Source, detail.Reasoning = TierHard, SourceReasoning, req.Reasoning
	default:
		if in.SessionID != "" {
			if pinned, ok := r.pins.get(alias, in.SessionID, now); ok && pinned == TierHard {
				detail.Tier, detail.Source = TierHard, SourcePin
				break
			}
		}
		detail.Tier, detail.Source = r.classify(ctx, req, score, &detail)
	}

	if !isForced && in.SessionID != "" {
		detail.Pin, detail.Escalated = r.pins.escalate(alias, in.SessionID, detail.Tier, now)
		if detail.Pin == TierHard && detail.Tier == TierEasy {
			detail.Tier, detail.Source = TierHard, SourcePin
		}
		if detail.Escalated && r.metrics != nil {
			r.metrics.Escalations.WithLabelValues(alias).Inc()
		}
	}

	detail.Target = route.Easy
	if detail.Tier == TierHard {
		detail.Target = route.Hard
	}
	if r.metrics != nil {
		r.metrics.Requests.WithLabelValues(alias, string(detail.Tier), detail.Source).Inc()
		r.metrics.Score.WithLabelValues(alias).Observe(float64(score.Points))
	}

	headers := http.Header{}
	headers.Set(HeaderOutTier, string(detail.Tier))
	headers.Set(HeaderOutTarget, detail.Target)
	headers.Set(HeaderOutScore, strconv.Itoa(score.Points))
	result := &ext.Result{ResponseHeader: headers, Detail: detail}
	if detail.Target != alias {
		body, err := replaceModel(in.Body, detail.Target)
		if err != nil {
			// parseRequest read the same body, so this is not expected. Keep
			// the alias rather than fail the request.
			r.logger.Warn("smart routing could not rewrite the model", "route", alias, "error", err)
			return result, nil
		}
		result.Body = body
	}
	return result, nil
}

// classify asks Kev and falls back to the deterministic score.
func (r *Router) classify(ctx context.Context, req request, score Score, detail *Detail) (Tier, string) {
	byScore := TierEasy
	if score.Points >= r.cfg.Threshold {
		byScore = TierHard
	}
	if r.cfg.KevModel == "" || !r.kevEnabled.Load() {
		return byScore, SourceScore
	}

	kev := &KevDetail{Model: r.cfg.KevModel, Threshold: r.cfg.KevThreshold}
	detail.Kev = kev
	start := time.Now()
	probability, err := r.askKev(ctx, req, score)
	elapsed := time.Since(start)
	kev.LatencyMS = elapsed.Milliseconds()
	if r.metrics != nil {
		r.metrics.KevDuration.Observe(elapsed.Seconds())
	}
	if err != nil {
		reason := kevErrorReason(err)
		kev.Error = reason
		detail.Fallback = true
		if r.metrics != nil {
			r.metrics.KevErrors.WithLabelValues(reason).Inc()
		}
		r.logger.Debug("kev decision failed; the score decides", "reason", reason, "error", err)
		return byScore, SourceScore
	}
	kev.Probability = &probability
	if r.metrics != nil {
		r.metrics.KevProbability.Observe(probability)
	}
	if probability >= r.cfg.KevThreshold {
		return TierHard, SourceKev
	}
	return TierEasy, SourceKev
}

func (r *Router) askKev(ctx context.Context, req request, score Score) (float64, error) {
	handle := r.inference.Load()
	if handle == nil || handle.Inference == nil {
		return 0, errKevUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, r.cfg.KevTimeout)
	defer cancel()
	return askKev(ctx, handle.Inference, r.cfg.KevModel, kevInput(req, score, r.cfg.Threshold))
}

// replaceModel returns body with the value of its top-level "model" field
// replaced by model. Every other byte of the body stays the same, so key
// order, number formatting, and unknown fields survive.
func replaceModel(body []byte, model string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("body is not a JSON object")
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	// The last "model" key wins, as it does for encoding/json and for the
	// gateway's own decoder.
	start, end := -1, -1
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if key, _ := keyTok.(string); key != "model" {
			continue
		}
		end = int(dec.InputOffset())
		start = end - len(value)
		if start < 0 || !bytes.Equal(body[start:end], value) {
			return nil, errors.New("cannot locate the model value")
		}
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if start < 0 {
		return nil, errors.New("body has no model field")
	}
	out := make([]byte, 0, len(body)-(end-start)+len(encoded))
	out = append(out, body[:start]...)
	out = append(out, encoded...)
	out = append(out, body[end:]...)
	return out, nil
}
