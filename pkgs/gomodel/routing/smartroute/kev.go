package smartroute

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/enterpilot/gomodel/pluginapi"
)

// Kev input limits: the latest user message is cut to keep the decision call
// small and fast.
const maxKevMessageChars = 4000

const kevQuestion = "Does this request need a strong, expensive model (the hard tier) " +
	"rather than a fast, cheap model (the easy tier)? Answer yes for multi-step reasoning, " +
	"debugging, writing or reviewing code, careful analysis, long or structured output, " +
	"and agentic work with tools. Answer no for greetings, small talk, short factual " +
	"questions, and simple rewrites or translations."

// errKevUnavailable is returned before the gateway installs the inference
// handle, and when no Kev model is configured.
var errKevUnavailable = errors.New("kev unavailable")

// kevInput describes the request to Kev: the deterministic signals, then the
// latest user message.
func kevInput(req request, score Score, threshold int) []pluginapi.Message {
	var b strings.Builder
	fmt.Fprintf(&b, "Deterministic routing score: %d (hard tier at %d or more).\n", score.Points, threshold)
	if len(score.Reasons) > 0 {
		fmt.Fprintf(&b, "Signals: %s.\n", strings.Join(score.Reasons, ", "))
	}
	fmt.Fprintf(&b, "Conversation: %d messages, %d characters, %d tools, %d attachments.\n",
		req.Messages, req.ContextChars, req.Tools, req.Attachments)
	latest := req.LatestUser
	if len(latest) > maxKevMessageChars {
		latest = strings.ToValidUTF8(latest[:maxKevMessageChars], "") + "\n[truncated]"
	}
	b.WriteString("\nLatest user message:\n")
	b.WriteString(latest)
	return []pluginapi.Message{pluginapi.TextMessage(pluginapi.RoleUser, b.String())}
}

// askKev asks the decision model whether the request needs the hard tier and
// returns the probability of yes.
func askKev(ctx context.Context, decisions pluginapi.Decisions, model string, input []pluginapi.Message) (float64, error) {
	result, err := decisions.Decide(ctx, pluginapi.DecisionRequest{
		Model: model,
		Input: input,
		Questions: []pluginapi.Question{{
			Type:         pluginapi.QuestionPredicate,
			Name:         "hard_tier",
			Instructions: kevQuestion,
		}},
	})
	if err != nil {
		return 0, err
	}
	if result == nil || len(result.Answers) == 0 {
		return 0, errKevRefused
	}
	answer := result.Answers[0]
	if answer.Refused() {
		return 0, errKevRefused
	}
	if answer.Type != string(pluginapi.QuestionPredicate) {
		return 0, fmt.Errorf("kev answered a %q question, not a predicate", answer.Type)
	}
	if !(answer.Probability >= 0 && answer.Probability <= 1) {
		return 0, fmt.Errorf("kev probability %v is outside 0 to 1", answer.Probability)
	}
	return answer.Probability, nil
}

var errKevRefused = errors.New("kev gave no answer")

// kevErrorReason maps a Kev error to a metric label.
func kevErrorReason(err error) string {
	switch {
	case errors.Is(err, errKevUnavailable):
		return "unavailable"
	case errors.Is(err, errKevRefused):
		return "refusal"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "error"
}
