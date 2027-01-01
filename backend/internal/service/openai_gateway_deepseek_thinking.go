package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	deepSeekThinkingKey = "deepseek_split_thinking"
	thinkingOpen        = "<thinking>"
	thinkingClose       = "</thinking>"
	maxThinkingText     = 32 << 10
	maxThinkingWire     = 256 << 10
	maxThinkingLines    = 2048
	maxThinkingWait     = 5 * time.Second
)

// Recompute for each upstream attempt, including failover to another account.
func configureDeepSeekThinking(c *gin.Context, account *Account, model string, body []byte) {
	model = model[strings.LastIndexByte(model, '/')+1:]
	enabled := account != nil && account.Type == AccountTypeAPIKey && (account.IsOpenAI() || account.IsDeepseek()) &&
		account.getExtraBool(deepSeekThinkingKey) && isDeepSeekModel(model) && isPlainThinkingRequest(body)
	c.Set(deepSeekThinkingKey, enabled)
}

func deepSeekThinkingEnabled(c *gin.Context, account *Account) bool {
	// Some shared Chat writers also serve other platforms after a failover.
	return account != nil && (account.IsOpenAI() || account.IsDeepseek()) &&
		account.getExtraBool(deepSeekThinkingKey) && c.GetBool(deepSeekThinkingKey)
}

func isPlainThinkingRequest(body []byte) bool {
	// The user may be asking for a literal example, including JSON-escaped tags.
	if bytes.Contains(body, []byte(thinkingOpen)) || bytes.Contains(body, []byte(thinkingClose)) ||
		bytes.Contains(body, []byte(`\u003cthinking`)) || bytes.Contains(body, []byte(`\u003c/thinking`)) ||
		bytes.Contains(body, []byte(`\u003Cthinking`)) || bytes.Contains(body, []byte(`\u003C/thinking`)) {
		return false
	}
	req := gjson.ParseBytes(body)
	if !req.IsObject() || req.Get("n").Int() > 1 || req.Get("logprobs").Bool() {
		return false
	}
	for _, key := range []string{"tools", "functions", "tool_choice", "function_call", "output_config.format"} {
		if hasThinkingConflict(req.Get(key)) {
			return false
		}
	}
	for _, key := range []string{"response_format", "text.format"} {
		if format := req.Get(key); format.Type != gjson.Null && format.Get("type").String() != "text" {
			return false
		}
	}
	return true
}

func hasThinkingConflict(value gjson.Result) bool {
	return value.Type != gjson.Null && value.String() != "" && (!value.IsArray() || value.Get("#").Int() > 0)
}

// Check the wire fields before decoding into a narrower protocol struct.
func plainThinkingContent(payload, container string) (string, bool) {
	if !gjson.Valid(payload) {
		return "", false
	}
	root := gjson.Parse(payload)
	choices := root.Get("choices")
	if root.Get("error").Type != gjson.Null || choices.Get("#").Int() != 1 {
		return "", false
	}
	choice := choices.Get("0")
	finish := choice.Get("finish_reason").String()
	if choice.Get("index").Int() != 0 || (finish != "" && finish != "stop") || hasThinkingConflict(choice.Get("logprobs")) {
		return "", false
	}
	msg := choice.Get(container)
	if !msg.IsObject() || (msg.Get("role").Exists() && msg.Get("role").String() != "assistant") {
		return "", false
	}
	for _, key := range []string{"reasoning_content", "reasoning", "reasoning_details", "thinking", "refusal", "tool_calls", "function_call", "annotations", "audio"} {
		if hasThinkingConflict(msg.Get(key)) {
			return "", false
		}
	}
	value := msg.Get("content")
	return value.String(), value.Type == gjson.String || (value.Type == gjson.Null && finish == "")
}

// A closing tag alone is insufficient. Keep the original text unless a real
// answer follows it, so a literal tag-only example never becomes a blank reply.
func splitThinkingText(text string) (reasoning, answer string, ok bool) {
	text = strings.TrimLeft(text, " \t\r\n")
	inner, opened := strings.CutPrefix(text, thinkingOpen)
	reasoning, answer, closed := strings.Cut(inner, thinkingClose)
	if !opened || !closed || strings.TrimSpace(reasoning) == "" || strings.TrimSpace(answer) == "" ||
		strings.Contains(inner, thinkingOpen) || strings.Contains(answer, thinkingClose) {
		return "", "", false
	}
	return reasoning, answer, true
}

func splitConvertedDeepSeekThinking(response *apicompat.ChatCompletionsResponse) {
	if len(response.Choices) != 1 || response.Choices[0].FinishReason != "stop" {
		return
	}
	msg := &response.Choices[0].Message
	if msg.ReasoningContent != "" || msg.Reasoning != "" || len(msg.ReasoningDetails) > 0 ||
		msg.Refusal != "" || len(msg.ToolCalls) > 0 || msg.FunctionCall != nil || len(msg.Annotations) > 0 {
		return
	}
	var text string
	if json.Unmarshal(msg.Content, &text) != nil {
		return
	}
	if reasoning, answer, ok := splitThinkingText(text); ok {
		msg.ReasoningContent = reasoning
		msg.Content, _ = json.Marshal(answer)
	}
}

func splitDeepSeekThinkingResponse(body []byte) []byte {
	text, valid := plainThinkingContent(string(body), "message")
	if !valid {
		return body
	}
	reasoning, answer, ok := splitThinkingText(text)
	if !ok {
		return body
	}
	updated, err := sjson.SetBytes(body, "choices.0.message.reasoning_content", reasoning)
	if err == nil {
		updated, err = sjson.SetBytes(updated, "choices.0.message.content", answer)
	}
	if err != nil {
		return body
	}
	return updated
}

// The splitter owns only the tentative prefix. Metadata, comments, empty lines
// and usage must survive a failed match in exactly their original order.
type deepSeekThinkingStream struct {
	active    bool
	emit      func(string)
	pending   []string
	wireBytes int
	text      strings.Builder
	deadline  <-chan time.Time
}

func (s *deepSeekThinkingStream) flush() {
	s.active = false
	s.deadline = nil
	for _, line := range s.pending {
		s.emit(line)
	}
	s.pending = nil
	s.text.Reset()
}

func (s *deepSeekThinkingStream) write(line string) {
	if !s.active {
		s.emit(line)
		return
	}
	if s.wireBytes+len(line) > maxThinkingWire || len(s.pending) >= maxThinkingLines {
		s.flush()
		s.emit(line)
		return
	}
	payload, data := extractOpenAISSEDataLine(line)
	if !data {
		if len(s.pending) == 0 {
			s.emit(line)
			return
		}
		s.pending = append(s.pending, line)
		s.wireBytes += len(line)
		return
	}
	part, valid := plainThinkingContent(payload, "delta")
	if !valid || s.text.Len()+len(part) > maxThinkingText {
		s.flush()
		s.emit(line)
		return
	}
	if len(s.pending) == 0 && part == "" {
		s.emit(line)
		return
	}
	s.pending = append(s.pending, line)
	s.wireBytes += len(line)
	_, _ = s.text.WriteString(part)
	text := strings.TrimLeft(s.text.String(), " \t\r\n")
	if !strings.HasPrefix(text, thinkingOpen) && !strings.HasPrefix(thinkingOpen, text) {
		s.flush()
		return
	}
	if s.deadline == nil {
		s.deadline = time.After(maxThinkingWait)
	}
	if reasoning, answer, matched := splitThinkingText(text); matched {
		if rewritten, ok := s.rewrite(reasoning, answer); ok {
			s.pending = rewritten
		}
		s.flush()
	} else if gjson.Get(payload, "choices.0.finish_reason").String() != "" {
		s.flush()
	}
}

// Stage the whole edit before emitting anything. Use a separate reasoning delta
// even if the upstream put both fields in one chunk: some clients read just one.
func (s *deepSeekThinkingStream) rewrite(reasoning, answer string) ([]string, bool) {
	const contentPath = "choices.0.delta.content"
	var out []string
	for i, line := range s.pending {
		payload, data := extractOpenAISSEDataLine(line)
		if !data || gjson.Get(payload, contentPath).String() == "" {
			out = append(out, line)
			continue
		}
		prefix := line[:len(line)-len(payload)]
		var err error
		switch {
		case len(s.pending) == 1:
			var chunk apicompat.ChatCompletionsChunk
			if json.Unmarshal([]byte(payload), &chunk) != nil || len(chunk.Choices) != 1 {
				return nil, false
			}
			role := chunk.Choices[0].Delta.Role
			if role != "" {
				payload, err = sjson.Delete(payload, "choices.0.delta.role")
				if err != nil {
					return nil, false
				}
			}
			chunk.Choices = []apicompat.ChatChunkChoice{{Delta: apicompat.ChatDelta{Role: role, ReasoningContent: &reasoning}}}
			chunk.Usage = nil
			sse, marshalErr := apicompat.ChatChunkToSSE(chunk)
			if marshalErr != nil {
				return nil, false
			}
			if !strings.HasSuffix(line, "\n\n") {
				out = append(out, strings.TrimSuffix(sse, "\n\n"), "")
			} else {
				out = append(out, sse)
			}
			payload, err = sjson.Set(payload, contentPath, answer)
		case i == len(s.pending)-1:
			payload, err = sjson.Set(payload, contentPath, answer)
		default:
			payload, err = sjson.Delete(payload, contentPath)
			if err == nil && i == 0 {
				payload, err = sjson.Set(payload, "choices.0.delta.reasoning_content", reasoning)
			}
		}
		if err != nil {
			return nil, false
		}
		out = append(out, prefix+payload)
	}
	return out, true
}
