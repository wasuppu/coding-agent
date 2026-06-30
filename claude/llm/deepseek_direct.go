package llm

import (
	"context"
	"encoding/json"
	"strings"
)

type DeepSeekDirectClient struct {
	cfg Config
}

func NewDeepSeekDirectClient(cfg Config) *DeepSeekDirectClient {
	return &DeepSeekDirectClient{cfg: cfg}
}

func (c *DeepSeekDirectClient) CreateMessage(req Request) (Response, error) {
	body := deepSeekRequest(req)
	headers := deepSeekHeaders(c.cfg)
	var out deepSeekChatCompletionResponse
	err := doJSON(context.Background(), c.cfg.HTTPClient, "POST", strings.TrimRight(c.cfg.BaseURL, "/")+"/chat/completions", headers, body, &out)
	if err != nil {
		return Response{}, err
	}
	return deepSeekResponse(out), nil
}

func deepSeekRequest(req Request) map[string]any {
	body := map[string]any{
		"model":    req.Model,
		"messages": deepSeekMessages(req),
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		body["tools"] = deepSeekTools(req.Tools)
	}
	return body
}

func deepSeekHeaders(cfg Config) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + cfg.APIKey,
	}
}

func deepSeekResponse(out deepSeekChatCompletionResponse) Response {
	resp := Response{Raw: out, StopReason: "end_turn"}
	if len(out.Choices) == 0 {
		return resp
	}
	message := out.Choices[0].Message
	if message.Content != "" {
		resp.Content = append(resp.Content, Text(message.Content))
	}
	for _, call := range message.ToolCalls {
		input := map[string]any{}
		if call.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(call.Function.Arguments), &input)
		}
		resp.Content = append(resp.Content, ToolUse(call.ID, call.Function.Name, input))
	}
	if out.Choices[0].FinishReason == "tool_calls" {
		resp.StopReason = "tool_use"
	}
	return resp
}

func deepSeekTools(tools []Tool) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        tool.Name,
				"description": tool.Description,
				"parameters":  tool.InputSchema,
			},
		})
	}
	return out
}

func deepSeekMessages(req Request) []map[string]any {
	items := make([]map[string]any, 0, len(req.Messages)+1)
	if req.System != "" {
		items = append(items, map[string]any{
			"role":    "system",
			"content": req.System,
		})
	}
	for _, message := range req.Messages {
		items = append(items, deepSeekMessage(message)...)
	}
	return items
}

func deepSeekMessage(message Message) []map[string]any {
	switch content := message.Content.(type) {
	case string:
		return []map[string]any{{
			"role":    message.Role,
			"content": content,
		}}
	case []ContentBlock:
		switch message.Role {
		case "assistant":
			text := ""
			toolCalls := make([]map[string]any, 0)
			for _, block := range content {
				switch block.Type {
				case "text":
					text += block.Text
				case "tool_use":
					arguments, _ := json.Marshal(block.Input)
					toolCalls = append(toolCalls, map[string]any{
						"id":   block.ID,
						"type": "function",
						"function": map[string]any{
							"name":      block.Name,
							"arguments": string(arguments),
						},
					})
				}
			}
			item := map[string]any{"role": "assistant"}
			if text != "" {
				item["content"] = text
			} else {
				item["content"] = ""
			}
			if len(toolCalls) > 0 {
				item["tool_calls"] = toolCalls
			}
			return []map[string]any{item}
		case "user":
			out := make([]map[string]any, 0)
			for _, block := range content {
				switch block.Type {
				case "text":
					out = append(out, map[string]any{
						"role":    "user",
						"content": block.Text,
					})
				case "tool_result":
					out = append(out, map[string]any{
						"role":         "tool",
						"tool_call_id": block.ToolUseID,
						"content":      block.Content,
					})
				}
			}
			return out
		}
	}
	return nil
}

type deepSeekChatCompletionResponse struct {
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
}
