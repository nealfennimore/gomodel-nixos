package smartroute

import (
	"encoding/json"
	"strings"
)

// request is the part of a raw inference body that scoring reads. It covers
// OpenAI chat completions, OpenAI Responses, and Anthropic Messages bodies.
type request struct {
	Model string
	// Messages counts conversation turns, system prompt excluded.
	Messages int
	// LatestUser is the text of the last user turn.
	LatestUser string
	// ContextChars counts the text characters of the whole conversation,
	// system prompt and instructions included.
	ContextChars int
	Tools        int
	Structured   bool
	Attachments  int
	// Reasoning is the explicit reasoning request, or "" when none.
	Reasoning string
}

// parseRequest decodes the fields that scoring needs. Unknown shapes are
// ignored rather than rejected: the gateway validates the body later.
func parseRequest(body []byte) (request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return request{}, err
	}
	var req request
	_ = json.Unmarshal(raw["model"], &req.Model)

	var tools []json.RawMessage
	_ = json.Unmarshal(raw["tools"], &tools)
	req.Tools = len(tools)

	req.Structured = structuredOutput(raw)
	req.Reasoning = explicitReasoning(raw)

	// System prompt (Anthropic) and instructions (Responses).
	req.ContextChars += len(contentText(raw["system"]))
	req.ContextChars += len(contentText(raw["instructions"]))

	var turns []json.RawMessage
	if err := json.Unmarshal(raw["messages"], &turns); err == nil {
		req.addTurns(turns)
	}
	if input, ok := raw["input"]; ok {
		var text string
		if json.Unmarshal(input, &text) == nil {
			req.Messages++
			req.LatestUser = text
			req.ContextChars += len(text)
		} else if json.Unmarshal(input, &turns) == nil {
			req.addTurns(turns)
		}
	}
	return req, nil
}

type turn struct {
	Role    string          `json:"role"`
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
	Output  json.RawMessage `json:"output"`
}

func (r *request) addTurns(raws []json.RawMessage) {
	for _, raw := range raws {
		var t turn
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		text := contentText(t.Content) + contentText(t.Output)
		r.ContextChars += len(text)
		r.Attachments += countAttachments(t.Content)
		if t.Role == "system" || t.Role == "developer" {
			continue
		}
		r.Messages++
		if t.Role == "user" && (t.Type == "" || t.Type == "message") {
			r.LatestUser = text
		}
	}
}

// contentText returns the text of a content value: a string, or an array of
// parts with "text" fields (OpenAI, Anthropic, and Responses part shapes),
// including the text of nested tool results.
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, part := range parts {
		if b.Len() > 0 && part.Text != "" {
			b.WriteByte('\n')
		}
		b.WriteString(part.Text)
		b.WriteString(contentText(part.Content))
	}
	return b.String()
}

// attachmentPartTypes are content part types that carry an image, a file, or
// audio in the three dialects.
var attachmentPartTypes = map[string]bool{
	"image_url":   true,
	"input_image": true,
	"image":       true,
	"file":        true,
	"input_file":  true,
	"document":    true,
	"input_audio": true,
}

func countAttachments(raw json.RawMessage) int {
	var parts []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return 0
	}
	n := 0
	for _, part := range parts {
		if attachmentPartTypes[part.Type] {
			n++
		}
	}
	return n
}

// structuredOutput reports a JSON response format: chat response_format,
// Responses text.format, or Anthropic output_format / output_config.format.
func structuredOutput(raw map[string]json.RawMessage) bool {
	isStructured := func(format json.RawMessage) bool {
		var f struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(format, &f) != nil {
			return false
		}
		return f.Type == "json_schema" || f.Type == "json_object"
	}
	if isStructured(raw["response_format"]) || isStructured(raw["output_format"]) {
		return true
	}
	var nested struct {
		Format json.RawMessage `json:"format"`
	}
	for _, key := range []string{"text", "output_config"} {
		if json.Unmarshal(raw[key], &nested) == nil && isStructured(nested.Format) {
			return true
		}
	}
	return false
}

// strongEfforts are reasoning effort values that count as an explicit
// request for reasoning.
var strongEfforts = map[string]bool{"medium": true, "high": true, "xhigh": true, "max": true}

// explicitReasoning returns a short label when the body asks for reasoning:
// chat reasoning_effort, Responses reasoning.effort, Anthropic output_config
// effort at medium or higher, or an enabled Anthropic thinking block.
func explicitReasoning(raw map[string]json.RawMessage) string {
	var effort string
	if json.Unmarshal(raw["reasoning_effort"], &effort) == nil && strongEfforts[strings.ToLower(effort)] {
		return "reasoning_effort=" + strings.ToLower(effort)
	}
	var nested struct {
		Effort string `json:"effort"`
	}
	for _, key := range []string{"reasoning", "output_config"} {
		nested.Effort = ""
		if json.Unmarshal(raw[key], &nested) == nil && strongEfforts[strings.ToLower(nested.Effort)] {
			return key + ".effort=" + strings.ToLower(nested.Effort)
		}
	}
	var thinking struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw["thinking"], &thinking) == nil && thinking.Type != "" && thinking.Type != "disabled" {
		return "thinking=" + thinking.Type
	}
	return ""
}
