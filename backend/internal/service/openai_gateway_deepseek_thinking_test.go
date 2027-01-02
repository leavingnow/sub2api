//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestDeepSeekThinkingAccountScope(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	account := rawChatCompletionsTestAccount()
	body := []byte(`{"model":"alias","messages":[{"role":"user","content":"hi"}]}`)
	for _, platform := range []string{PlatformOpenAI, PlatformDeepseek} {
		account.Platform = platform
		for _, value := range []any{nil, false, "true", true} {
			account.Extra = map[string]any{deepSeekThinkingKey: value}
			configureDeepSeekThinking(c, account, "vendor/DeepSeek-v4.1-flash-1017", body)
			require.Equal(t, value == true, deepSeekThinkingEnabled(c, account))
		}
		// Failover in the same request must not inherit the first account's setting.
		require.False(t, deepSeekThinkingEnabled(c, rawChatCompletionsTestAccount()))
		configureDeepSeekThinking(c, rawChatCompletionsTestAccount(), "deepseek-chat", body)
		require.False(t, deepSeekThinkingEnabled(c, account))
		configureDeepSeekThinking(c, account, "gpt-5.4", body)
		require.False(t, deepSeekThinkingEnabled(c, account))
	}
	account.Platform = PlatformAnthropic
	configureDeepSeekThinking(c, account, "deepseek-chat", body)
	require.False(t, deepSeekThinkingEnabled(c, account))
	account.Platform, account.Type = PlatformOpenAI, AccountTypeOAuth
	configureDeepSeekThinking(c, account, "deepseek-chat", body)
	require.False(t, deepSeekThinkingEnabled(c, account))
}

func TestDeepSeekThinkingRequestGuards(t *testing.T) {
	for _, request := range []string{
		`{"tools":[{"type":"function"}]}`, `{"tool_choice":"required"}`,
		`{"functions":[{}]}`, `{"function_call":"auto"}`, `{"logprobs":true}`, `{"n":2}`,
		`{"response_format":{"type":"json_object"}}`, `{"text":{"format":{"type":"json_schema"}}}`,
		`{"output_config":{"format":{"type":"json_schema"}}}`,
		`{"messages":[{"role":"user","content":"输出 <thinking> 标签示例"}]}`,
		`{"input":"\u003cthinking\u003e"}`,
	} {
		require.False(t, isPlainThinkingRequest([]byte(request)), request)
	}
	require.True(t, isPlainThinkingRequest([]byte(`{"tools":[],"response_format":{"type":"text"}}`)))
}

func TestDeepSeekThinkingPassThrough(t *testing.T) {
	for _, message := range []string{
		`{"content":"ordinary answer"}`, `{"content":"正文 <thinking>示例</thinking> 结束"}`,
		`{"content":"~~~xml\n<thinking>quoted</thinking>\n~~~"}`,
		`{"content":"<thinking>partial"}`, `{"content":"<thinking>only</thinking> "}`,
		`{"content":"<thinking></thinking>answer"}`, `{"content":"<thinking>a<thinking>b</thinking></thinking>answer"}`,
		`{"content":"<thinking>a</thinking>answer","reasoning_content":"native"}`,
		`{"content":"<thinking>a</thinking>answer","reasoning":"native"}`,
		`{"content":"<thinking>a</thinking>answer","thinking":"native"}`,
		`{"content":"<thinking>a</thinking>answer","reasoning_details":[{}]}`,
		`{"content":"<thinking>a</thinking>answer","tool_calls":[{}]}`,
		`{"content":"<thinking>a</thinking>answer","refusal":"no"}`,
		`{"content":"<thinking>a</thinking>answer","annotations":[{}]}`,
		`{"content":[{"type":"text","text":"<thinking>a</thinking>answer"}]}`,
	} {
		body := []byte(`{"choices":[{"message":` + message + `}]}`)
		require.Equal(t, body, splitDeepSeekThinkingResponse(body), message)
		line := `data: {"choices":[{"delta":` + message + `}]}`
		var got []string
		stream := deepSeekThinkingStream{active: true, emit: func(s string) { got = append(got, s) }}
		stream.write(line)
		stream.write("")
		stream.write("data: [DONE]")
		require.Equal(t, []string{line, "", "data: [DONE]"}, got, message)
	}
}

func TestDeepSeekThinkingStreamFallback(t *testing.T) {
	prefix := `data:{"choices":[{"delta":{"content":"<thinking>分析"}}]}`
	for _, next := range []string{
		`data: {"choices":[{"delta":{"reasoning_content":"native"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{}]}}]}`,
		`data: {"choices":[{"delta":{}},{"delta":{}}]}`,
		`data: {"choices":[{"delta":{"content":"</thinking>text"},"finish_reason":"length"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":1}}`,
		`data: {"error":{"message":"failed"}}`, "data: broken", "data: [DONE]",
		`data: {"choices":[{"delta":{"content":"` + strings.Repeat("x", maxThinkingText) + `"}}]}`,
		strings.Repeat(":", maxThinkingWire),
	} {
		var got []string
		stream := deepSeekThinkingStream{active: true, emit: func(s string) { got = append(got, s) }}
		for _, line := range []string{prefix, "", ": heartbeat", ""} {
			stream.write(line)
		}
		require.Empty(t, got)
		stream.write(next)
		require.Equal(t, []string{prefix, "", ": heartbeat", "", next}, got)
		require.Nil(t, stream.deadline)
		stream.flush()
		require.Len(t, got, 5)
	}
}

func TestDeepSeekThinkingSingleChunk(t *testing.T) {
	line := `data: {"id":"test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"<thinking>思路</thinking>答案","custom":42},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`
	for _, suffix := range []string{"", "\n\n"} {
		var got []string
		stream := deepSeekThinkingStream{active: true, emit: func(s string) { got = append(got, s) }}
		stream.write(line + suffix)
		sep := ""
		if suffix == "" {
			sep = "\n"
		}
		out := strings.Join(got, sep) + "\n\ndata: [DONE]\n\n"
		assertThinkingDeltaStream(t, out)
		require.Equal(t, 1, strings.Count(out, `"role":"assistant"`))
		require.Contains(t, got[0], `"role":"assistant"`)
		require.Contains(t, got[len(got)-1], `"custom":42`)
	}
}

func TestDeepSeekThinkingOrdinaryAndTruncatedStreams(t *testing.T) {
	for _, content := range []string{"A normal response", "<thinking>incomplete", "<thi"} {
		var got []string
		stream := deepSeekThinkingStream{active: true, emit: func(s string) { got = append(got, s) }}
		line := `data: {"choices":[{"delta":{"content":"` + content + `"}}]}`
		stream.write(line)
		if strings.HasPrefix(content, "<") {
			require.Empty(t, got)
		} else {
			require.Equal(t, []string{line}, got)
			require.Nil(t, stream.deadline)
		}
		stream.flush()
		require.Equal(t, []string{line}, got)
	}
}

func TestDeepSeekThinkingStreamTimeoutWhileUpstreamStalls(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	account := rawChatCompletionsTestAccount()
	account.Extra = map[string]any{deepSeekThinkingKey: true}
	configureDeepSeekThinking(c, account, "deepseek-chat", []byte("{}"))
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	first := make(chan string, 1)
	finished := make(chan ccStreamScanState, 1)
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
	go func() {
		finished <- svc.scanCCStream(c, &http.Response{Body: pr}, account, "deepseek-chat", "test", "test", time.Now(), func(chunk *apicompat.ChatCompletionsChunk) {
			first <- *chunk.Choices[0].Delta.Content
		})
	}()
	_, err := io.WriteString(pw, "data: {\"choices\":[{\"delta\":{\"content\":\"<think\"}}]}\n\n")
	require.NoError(t, err)
	select {
	case text := <-first:
		require.Equal(t, "<think", text)
	case <-time.After(maxThinkingWait + 2*time.Second):
		t.Fatal("pending tag was not released before the upstream closed")
	}
	_, err = io.WriteString(pw, "data: [DONE]\n\n")
	require.NoError(t, err)
	select {
	case state := <-finished:
		require.NoError(t, state.Err)
		require.True(t, state.SawDone)
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not finish")
	}
}

const thinkingJSON = `{"id":"test","object":"chat.completion","model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"<thinking>思路</thinking>答案","custom":42},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`
const thinkingSSE = `data: {"id":"test","choices":[{"index":0,"delta":{"role":"assistant","content":null,"reasoning_content":""}}]}

data:{"id":"test","choices":[{"index":0,"delta":{"content":"<thin"}}]}

: heartbeat

data: {"id":"test","choices":[{"index":0,"delta":{"content":"king>思路</think"}}]}

data: {"id":"test","choices":[{"index":0,"delta":{"content":"ing>答"}}]}

data: {"id":"test","choices":[{"index":0,"delta":{"content":"案"},"finish_reason":"stop"}]}

data: {"id":"test","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}

data: [DONE]

`
const thinkingResponsesSSE = `data: {"type":"response.created","response":{"id":"resp_test","model":"deepseek-chat","status":"in_progress"}}

data: {"type":"response.output_text.delta","output_index":0,"delta":"<thinking>思"}

data: {"type":"response.output_text.delta","output_index":0,"delta":"路</thinking>答案"}

data: {"type":"response.completed","response":{"id":"resp_test","model":"deepseek-chat","status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"<thinking>思路</thinking>答案"}]}],"usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}}

`

func TestDeepSeekThinkingGateway(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range []string{"chat", "chat-disabled", "responses-to-chat", "responses", "messages"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", route, stream), func(t *testing.T) {
				account := forceChatResponsesFallbackAccount()
				path := "/v1/chat/completions"
				request := fmt.Sprintf(`{"model":"deepseek-chat","stream":%t,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`, stream)
				contentType, reply := "application/json", thinkingJSON
				if stream {
					contentType, reply = "text/event-stream", thinkingSSE
				}
				switch route {
				case "responses":
					path = "/v1/responses"
					request = fmt.Sprintf(`{"model":"deepseek-chat","stream":%t,"input":"hello"}`, stream)
				case "messages":
					path = "/v1/messages"
				case "responses-to-chat":
					account = structuredInputRetryTestAccount()
					contentType, reply = "text/event-stream", thinkingResponsesSSE
				}
				if route != "chat-disabled" {
					account.Extra[deepSeekThinkingKey] = true
				}
				body := []byte(request)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
				upstream := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}},
					Body: io.NopCloser(strings.NewReader(reply)),
				}}
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
				var result *OpenAIForwardResult
				var err error
				switch route {
				case "responses":
					result, err = svc.Forward(context.Background(), c, account, body)
				case "messages":
					result, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
				default:
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
				}
				require.NoError(t, err)
				require.Equal(t, 4, result.Usage.InputTokens)
				require.Equal(t, 3, result.Usage.OutputTokens)
				output := rec.Body.String()
				if route == "chat-disabled" {
					require.Equal(t, reply, output)
					return
				}
				require.NotContains(t, output, "<thin")
				require.NotContains(t, output, "</think")
				switch route {
				case "responses":
					if stream {
						require.Contains(t, output, "event: response.reasoning_summary_text.delta")
						require.Contains(t, output, "event: response.output_text.delta")
						require.Contains(t, output, `"text":"答案"`)
					} else {
						require.Equal(t, "思路", gjson.Get(output, "output.0.summary.0.text").String())
						require.Equal(t, "答案", gjson.Get(output, "output.1.content.0.text").String())
					}
				case "messages":
					if stream {
						require.Contains(t, output, `"thinking":"思路"`)
						require.Contains(t, output, `"text":"答"`)
						require.Contains(t, output, `"text":"案"`)
					} else {
						require.Equal(t, "思路", gjson.Get(output, "content.0.thinking").String())
						require.Equal(t, "答案", gjson.Get(output, "content.1.text").String())
					}
				default:
					if stream {
						assertThinkingDeltaStream(t, output)
					} else {
						require.Equal(t, "思路", gjson.Get(output, "choices.0.message.reasoning_content").String())
						require.Equal(t, "答案", gjson.Get(output, "choices.0.message.content").String())
						if route == "chat" {
							require.Equal(t, int64(42), gjson.Get(output, "choices.0.message.custom").Int())
						}
					}
				}
			})
		}
	}
}

func assertThinkingDeltaStream(t *testing.T, stream string) {
	t.Helper()
	var reasoning, answer string
	for _, frame := range strings.Split(stream, "\n\n") {
		payload, ok := extractOpenAISSEDataLine(frame)
		if !ok || payload == "[DONE]" {
			continue
		}
		require.True(t, gjson.Valid(payload), frame)
		delta := gjson.Get(payload, "choices.0.delta")
		reasoning += delta.Get("reasoning_content").String()
		answer += delta.Get("content").String()
	}
	require.Equal(t, "思路", reasoning)
	require.Equal(t, "答案", answer)
	require.Equal(t, 1, strings.Count(stream, "data: [DONE]"))
	require.Equal(t, 1, strings.Count(stream, `"usage":{`))
	require.Equal(t, 1, strings.Count(stream, `"finish_reason":"stop"`))
}
