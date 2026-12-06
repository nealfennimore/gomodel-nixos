package smartroute

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/enterpilot/gomodel/ext"
	"github.com/enterpilot/gomodel/pluginapi"
)

// fakeKev answers decisions with a fixed probability or error and records
// the models asked.
type fakeKev struct {
	mu          sync.Mutex
	probability float64
	err         error
	refuse      bool
	answerType  string
	delay       time.Duration
	models      []string
	inputs      []string
}

func (f *fakeKev) Complete(context.Context, pluginapi.InferenceRequest) (*pluginapi.Completion, error) {
	return nil, errors.New("not used")
}

func (f *fakeKev) DecisionModel(string) bool { return true }

func (f *fakeKev) Decide(ctx context.Context, req pluginapi.DecisionRequest) (*pluginapi.DecisionResult, error) {
	f.mu.Lock()
	f.models = append(f.models, req.Model)
	f.inputs = append(f.inputs, req.Input[0].Text())
	f.mu.Unlock()
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.refuse {
		return &pluginapi.DecisionResult{Answers: []pluginapi.Answer{{Type: pluginapi.AnswerRefusal}}}, nil
	}
	answerType := f.answerType
	if answerType == "" {
		answerType = string(pluginapi.QuestionPredicate)
	}
	return &pluginapi.DecisionResult{Answers: []pluginapi.Answer{{
		Name: "hard_tier", Type: answerType, Probability: f.probability,
	}}}, nil
}

func (f *fakeKev) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.models)
}

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.Routes = map[string]Route{"smart": {Easy: "cheap/model", Hard: "strong-pool"}}
	return cfg
}

func newTestRouter(t *testing.T, cfg Config, kev *fakeKev) (*Router, *Metrics) {
	t.Helper()
	var router *Router
	metrics := NewMetrics(prometheus.NewRegistry(), func() float64 { return router.PinCount() })
	router = New(cfg, metrics, nil)
	if kev != nil {
		router.SetInference(kev)
	}
	return router, metrics
}

func chatBody(model, content string, extra map[string]any) []byte {
	body := map[string]any{
		"model":    model,
		"messages": []map[string]any{{"role": "user", "content": content}},
	}
	for k, v := range extra {
		body[k] = v
	}
	out, _ := json.Marshal(body)
	return out
}

func rewrite(t *testing.T, r *Router, body []byte, session string, headers map[string]string) *ext.Result {
	t.Helper()
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	res, err := r.Rewrite(context.Background(), ext.Input{
		Endpoint: ext.EndpointChatCompletions, Body: body, Header: h, SessionID: session,
	})
	require.NoError(t, err)
	return res
}

func modelOf(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		Model string `json:"model"`
	}
	require.NoError(t, json.Unmarshal(body, &v))
	return v.Model
}

func TestRewriteKevDecides(t *testing.T) {
	kev := &fakeKev{probability: 0.9}
	r, metrics := newTestRouter(t, testConfig(), kev)

	res := rewrite(t, r, chatBody("smart", "Hello", nil), "", nil)
	require.NotNil(t, res)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	assert.Equal(t, "hard", res.ResponseHeader.Get(HeaderOutTier))
	assert.Equal(t, "strong-pool", res.ResponseHeader.Get(HeaderOutTarget))
	assert.Equal(t, "0", res.ResponseHeader.Get(HeaderOutScore))
	detail := res.Detail.(Detail)
	assert.Equal(t, SourceKev, detail.Source)
	require.NotNil(t, detail.Kev)
	require.NotNil(t, detail.Kev.Probability)
	assert.InDelta(t, 0.9, *detail.Kev.Probability, 1e-9)
	assert.Equal(t, []string{DefaultKevModel}, kev.models)
	assert.Contains(t, kev.inputs[0], "Latest user message:\nHello")

	kev.probability = 0.1
	res = rewrite(t, r, chatBody("smart", "Hello", nil), "", nil)
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.Requests.WithLabelValues("smart", "easy", SourceKev)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.Requests.WithLabelValues("smart", "hard", SourceKev)), 0)
}

func TestRewriteFallsBackToScore(t *testing.T) {
	tests := []struct {
		name   string
		kev    *fakeKev
		reason string
	}{
		{"error", &fakeKev{err: errors.New("boom")}, "error"},
		{"refusal", &fakeKev{refuse: true}, "refusal"},
		{"timeout", &fakeKev{delay: time.Second}, "timeout"},
		{"unavailable", nil, "unavailable"},
		// A non-predicate answer has a zero Probability; it must not pick easy.
		{"choice answer", &fakeKev{answerType: "choice"}, "error"},
		{"probability out of range", &fakeKev{probability: 1.5}, "error"},
		{"NaN probability", &fakeKev{probability: math.NaN()}, "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.KevTimeout = 20 * time.Millisecond
			r, metrics := newTestRouter(t, cfg, tt.kev)

			res := rewrite(t, r, chatBody("smart", "Find the root cause of this", nil), "", nil)
			assert.Equal(t, "strong-pool", modelOf(t, res.Body))
			detail := res.Detail.(Detail)
			assert.Equal(t, SourceScore, detail.Source)
			assert.True(t, detail.Fallback)
			assert.Equal(t, tt.reason, detail.Kev.Error)
			assert.GreaterOrEqual(t, detail.Score, 4)

			res = rewrite(t, r, chatBody("smart", "Hello", nil), "", nil)
			assert.Equal(t, "cheap/model", modelOf(t, res.Body))
			assert.InDelta(t, 2, testutil.ToFloat64(metrics.KevErrors.WithLabelValues(tt.reason)), 0)
		})
	}
}

func TestRewriteWithoutKevModelUsesScore(t *testing.T) {
	cfg := testConfig()
	cfg.KevModel = ""
	kev := &fakeKev{probability: 1}
	r, _ := newTestRouter(t, cfg, kev)
	res := rewrite(t, r, chatBody("smart", "Hello", nil), "", nil)
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))
	detail := res.Detail.(Detail)
	assert.Nil(t, detail.Kev)
	assert.False(t, detail.Fallback)
	assert.Equal(t, 0, kev.calls())
}

func TestRewriteExplicitReasoningSkipsKev(t *testing.T) {
	tests := []struct {
		name  string
		extra map[string]any
	}{
		{"chat effort", map[string]any{"reasoning_effort": "medium"}},
		{"responses effort", map[string]any{"reasoning": map[string]any{"effort": "high"}}},
		{"anthropic thinking", map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 2048}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kev := &fakeKev{probability: 0}
			r, _ := newTestRouter(t, testConfig(), kev)
			res := rewrite(t, r, chatBody("smart", "Hello", tt.extra), "", nil)
			assert.Equal(t, "strong-pool", modelOf(t, res.Body))
			assert.Equal(t, SourceReasoning, res.Detail.(Detail).Source)
			assert.Equal(t, 0, kev.calls())
		})
	}

	kev := &fakeKev{probability: 0}
	r, _ := newTestRouter(t, testConfig(), kev)
	for _, extra := range []map[string]any{
		{"reasoning_effort": "low"},
		{"thinking": map[string]any{"type": "disabled"}},
	} {
		res := rewrite(t, r, chatBody("smart", "Hello", extra), "", nil)
		assert.Equal(t, "cheap/model", modelOf(t, res.Body), extra)
	}
}

func TestRewriteHeaders(t *testing.T) {
	kev := &fakeKev{probability: 0.9}
	r, metrics := newTestRouter(t, testConfig(), kev)

	res := rewrite(t, r, chatBody("smart", "Hello", nil), "s1", map[string]string{HeaderSmartRouting: "off"})
	assert.Nil(t, res)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.Bypasses.WithLabelValues("smart")), 0)

	res = rewrite(t, r, chatBody("smart", "Hello", nil), "s1", map[string]string{HeaderTier: "easy"})
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))
	assert.Equal(t, SourceHeader, res.Detail.(Detail).Source)
	assert.Equal(t, 0, kev.calls())
	assert.Zero(t, r.PinCount(), "a forced tier must not create a pin")

	res = rewrite(t, r, chatBody("smart", "Hello", nil), "s1", map[string]string{HeaderTier: "HARD"})
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
}

func TestSessionPinIsEscalationOnly(t *testing.T) {
	kev := &fakeKev{probability: 0.1}
	r, metrics := newTestRouter(t, testConfig(), kev)
	now := time.Unix(1_700_000_000, 0)
	r.now = func() time.Time { return now }

	res := rewrite(t, r, chatBody("smart", "Hello", nil), "s1", nil)
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))
	assert.Equal(t, TierEasy, res.Detail.(Detail).Pin)

	// Kev escalates the pin to hard.
	kev.probability = 0.9
	res = rewrite(t, r, chatBody("smart", "Now the hard part", nil), "s1", nil)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	assert.True(t, res.Detail.(Detail).Escalated)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.Escalations.WithLabelValues("smart")), 0)

	// A forced easy tier on a hard pin does not change the pin.
	res = rewrite(t, r, chatBody("smart", "Hello", nil), "s1", map[string]string{HeaderTier: "easy"})
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))

	// Kev says easy, but the hard pin holds, and Kev is not asked.
	kev.probability = 0.1
	calls := kev.calls()
	res = rewrite(t, r, chatBody("smart", "Thanks!", nil), "s1", nil)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	assert.Equal(t, SourcePin, res.Detail.(Detail).Source)
	assert.Equal(t, calls, kev.calls())

	// Another session and another alias are independent.
	res = rewrite(t, r, chatBody("smart", "Thanks!", nil), "s2", nil)
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))

	// The pin slides: 20 minutes of quiet twice keeps it, 31 minutes ends it.
	now = now.Add(20 * time.Minute)
	res = rewrite(t, r, chatBody("smart", "Thanks!", nil), "s1", nil)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	now = now.Add(20 * time.Minute)
	res = rewrite(t, r, chatBody("smart", "Thanks!", nil), "s1", nil)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	now = now.Add(31 * time.Minute)
	res = rewrite(t, r, chatBody("smart", "Thanks!", nil), "s1", nil)
	assert.Equal(t, "cheap/model", modelOf(t, res.Body))
}

func TestReasoningEscalatesThePin(t *testing.T) {
	kev := &fakeKev{probability: 0.1}
	r, _ := newTestRouter(t, testConfig(), kev)
	rewrite(t, r, chatBody("smart", "Hello", nil), "s1", nil)
	res := rewrite(t, r, chatBody("smart", "Hello", map[string]any{"reasoning_effort": "high"}), "s1", nil)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	res = rewrite(t, r, chatBody("smart", "Thanks", nil), "s1", nil)
	assert.Equal(t, "strong-pool", modelOf(t, res.Body))
	assert.Equal(t, SourcePin, res.Detail.(Detail).Source)
}

func TestRewriteIgnoresOtherModelsAndBadBodies(t *testing.T) {
	kev := &fakeKev{probability: 0.9}
	r, _ := newTestRouter(t, testConfig(), kev)
	assert.Nil(t, rewrite(t, r, chatBody("gpt-4o", "Hello", nil), "", nil))
	assert.Nil(t, rewrite(t, r, []byte("not json"), "", nil))
	assert.Nil(t, rewrite(t, r, []byte(`{"messages":[]}`), "", nil))
	assert.Equal(t, 0, kev.calls())

	cfg := testConfig()
	cfg.Enabled = false
	disabled, _ := newTestRouter(t, cfg, kev)
	assert.Nil(t, rewrite(t, disabled, chatBody("smart", "Hello", nil), "", nil))
}

func TestReplaceModelKeepsOtherBytes(t *testing.T) {
	body := []byte(`{ "messages" : [{"role":"user","content":"model"}], "model" :  "smart" , "temperature": 0.10, "x":{"model":"inner"}}`)
	out, err := replaceModel(body, "openai/gpt-\"5\"")
	require.NoError(t, err)
	assert.Equal(t, `{ "messages" : [{"role":"user","content":"model"}], "model" :  "openai/gpt-\"5\"" , "temperature": 0.10, "x":{"model":"inner"}}`, string(out))

	out, err = replaceModel([]byte(`{"model":"a","model":"b"}`), "c")
	require.NoError(t, err)
	assert.Equal(t, `{"model":"a","model":"c"}`, string(out))

	_, err = replaceModel([]byte(`{"messages":[]}`), "c")
	require.Error(t, err)
	_, err = replaceModel([]byte(`[1]`), "c")
	require.Error(t, err)
}

func TestScoreTable(t *testing.T) {
	long := strings.Repeat("a", 2_000)
	tests := []struct {
		name   string
		body   string
		points int
	}{
		{"short chat", `{"model":"m","messages":[{"role":"user","content":"Hello"}]}`, 0},
		{"effort keyword", `{"model":"m","messages":[{"role":"user","content":"Think step by step"}]}`, 4},
		{"short code", "{\"model\":\"m\",\"messages\":[{\"role\":\"user\",\"content\":\"```go\\nx := 1\\n```\"}]}", 3},
		{"code and 2k context", `{"model":"m","messages":[{"role":"user","content":"panic: nil map ` + long + `"}]}`, 4},
		{"tools", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{},{}]}`, 2},
		{"many tools", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{},{},{},{},{}]}`, 4},
		{"structured", `{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_schema"}}`, 2},
		{"image", `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"what is it"},{"type":"image_url","image_url":{"url":"x"}}]}]}`, 2},
		{"deep thread", `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"},{"role":"assistant","content":"d"},{"role":"user","content":"e"},{"role":"assistant","content":"f"},{"role":"user","content":"g"}]}`, 1},
		{"responses string input", `{"model":"m","input":"Find the root cause"}`, 4},
		{"responses items and schema", `{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"hi"},{"type":"input_image","image_url":"x"}]}],"text":{"format":{"type":"json_schema"}}}`, 4},
		{"anthropic system and blocks", `{"model":"m","system":"` + strings.Repeat("s", 8_000) + `","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"document","source":{}}]}]}`, 5},
		{"32k context", `{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("x", 32_000) + `"}]}`, 6},
		{"keyword only in old turn", `{"model":"m","messages":[{"role":"user","content":"think hard"},{"role":"assistant","content":"ok"},{"role":"user","content":"thanks"}]}`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := parseRequest([]byte(tt.body))
			require.NoError(t, err)
			score := scoreRequest(req)
			assert.Equal(t, tt.points, score.Points, score.Reasons)
		})
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		EnvRoutes:       `{"normal":{"easy":"normal-easy","hard":"normal-hard"}}`,
		EnvThreshold:    "5",
		EnvSessionTTL:   "1h",
		EnvKevModel:     "kev/kev-9b",
		EnvKevTimeout:   "500ms",
		EnvKevThreshold: "0.7",
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	require.NoError(t, err)
	assert.True(t, cfg.Enabled)
	assert.Equal(t, map[string]Route{"normal": {Easy: "normal-easy", Hard: "normal-hard"}}, cfg.Routes)
	assert.Equal(t, 5, cfg.Threshold)
	assert.Equal(t, time.Hour, cfg.SessionTTL)
	assert.Equal(t, "kev/kev-9b", cfg.KevModel)
	assert.Equal(t, 500*time.Millisecond, cfg.KevTimeout)
	assert.InDelta(t, 0.7, cfg.KevThreshold, 1e-9)

	cfg, err = ConfigFromEnv(func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	assert.Equal(t, DefaultConfig(), cfg)

	cfg, err = ConfigFromEnv(func(k string) (string, bool) {
		if k == EnvKevModel {
			return "off", true
		}
		return "", false
	})
	require.NoError(t, err)
	assert.Empty(t, cfg.KevModel)

	bad := map[string]string{
		EnvRoutes:     `{"normal":{"easy":""}}`,
		EnvThreshold:  "zero",
		EnvSessionTTL: "-1m",
		EnvEnabled:    "maybe",
	}
	_, err = ConfigFromEnv(func(k string) (string, bool) { v, ok := bad[k]; return v, ok })
	require.Error(t, err)
	for _, key := range []string{EnvRoutes, EnvThreshold, EnvSessionTTL, EnvEnabled} {
		assert.Contains(t, err.Error(), key)
	}
}
