package smartroute

import (
	"fmt"
	"strings"
)

// Score is the deterministic classification of a request.
type Score struct {
	Points  int      `json:"points"`
	Reasons []string `json:"reasons,omitempty"`
}

func (s *Score) add(points int, reason string) {
	s.Points += points
	s.Reasons = append(s.Reasons, fmt.Sprintf("%s(+%d)", reason, points))
}

// effortKeywords ask for careful, multi-step work. They are matched in the
// lower-cased latest user message.
var effortKeywords = []string{
	"think hard", "think harder", "think deeply", "think carefully", "ultrathink",
	"step by step", "step-by-step", "root cause", "deep dive", "in depth", "in-depth",
	"thoroughly", "rigorous", "prove that", "carefully analyze", "carefully analyse",
	"trade-offs", "tradeoffs",
}

// codeMarkers show code or diagnostics in the latest user message.
var codeMarkers = []string{
	"```", "diff --git", "traceback (most recent call last)", "panic:", "goroutine ",
	"exception in thread", "\n\tat ", "segmentation fault", "error[e", "stack trace",
}

// Context-size and depth thresholds from the public scoring table.
const (
	contextSmall   = 2_000
	contextMedium  = 8_000
	contextLarge   = 32_000
	deepThread     = 7
	manyTools      = 5
	attachmentGain = 2
)

// scoreRequest applies the public scoring table to req.
func scoreRequest(req request) Score {
	var s Score
	latest := strings.ToLower(req.LatestUser)
	for _, keyword := range effortKeywords {
		if strings.Contains(latest, keyword) {
			s.add(4, "effort:"+keyword)
			break
		}
	}
	for _, marker := range codeMarkers {
		if strings.Contains(latest, marker) {
			s.add(3, "code")
			break
		}
	}
	if req.Tools > 0 {
		s.add(2, "tools")
		if req.Tools >= manyTools {
			s.add(2, "many_tools")
		}
	}
	if req.Structured {
		s.add(2, "structured_output")
	}
	if req.Attachments > 0 {
		s.add(attachmentGain, "attachments")
	}
	if req.ContextChars >= contextSmall {
		s.add(1, "context_2k")
	}
	if req.ContextChars >= contextMedium {
		s.add(2, "context_8k")
	}
	if req.ContextChars >= contextLarge {
		s.add(3, "context_32k")
	}
	if req.Messages >= deepThread {
		s.add(1, "thread_depth")
	}
	return s
}
