package llm

import (
	"context"
	"fmt"
	"strings"
)

type AnthropicDirectClient struct {
	cfg Config
}

func NewAnthropicDirectClient(cfg Config) *AnthropicDirectClient {
	return &AnthropicDirectClient{cfg: cfg}
}

func (c *AnthropicDirectClient) CreateMessage(req Request) (Response, error) {
	body := anthropicRequest(req)
	headers := anthropicHeaders(c.cfg)
	var out anthropicMessageResponse
	err := doJSON(context.Background(), c.cfg.HTTPClient, "POST", strings.TrimRight(c.cfg.BaseURL, "/")+"/v1/messages", headers, body, &out)
	if err != nil {
		return Response{}, err
	}
	return anthropicParseResponse(out)
}

func anthropicRequest(req Request) map[string]any {
	return map[string]any{
		"model":      req.Model,
		"system":     req.System,
		"messages":   anthropicMessages(req.Messages),
		"tools":      req.Tools,
		"max_tokens": req.MaxTokens,
	}
}

func anthropicHeaders(cfg Config) map[string]string {
	return map[string]string{
		"x-api-key":         cfg.APIKey,
		"anthropic-version": cfg.APIVersion,
	}
}

func anthropicParseResponse(out anthropicMessageResponse) (Response, error) {
	resp := Response{StopReason: out.StopReason, Raw: out}
	for _, block := range out.Content {
		switch block.Type {
		case "text":
			resp.Content = append(resp.Content, Text(block.Text))
		case "tool_use":
			resp.Content = append(resp.Content, ToolUse(block.ID, block.Name, block.Input))
		default:
			return Response{}, fmt.Errorf("unsupported anthropic content type: %s", block.Type)
		}
	}
	return resp, nil
}

func anthropicMessages(messages []Message) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		out = append(out, map[string]any{
			"role":    message.Role,
			"content": anthropicContent(message.Content),
		})
	}
	return out
}

func anthropicContent(content any) any {
	switch v := content.(type) {
	case string:
		return v
	case []ContentBlock:
		out := make([]map[string]any, 0, len(v))
		for _, block := range v {
			switch block.Type {
			case "text":
				out = append(out, map[string]any{
					"type": block.Type,
					"text": block.Text,
				})
			case "tool_use":
				out = append(out, map[string]any{
					"type":  block.Type,
					"id":    block.ID,
					"name":  block.Name,
					"input": block.Input,
				})
			case "tool_result":
				item := map[string]any{
					"type":        block.Type,
					"tool_use_id": block.ToolUseID,
					"content":     block.Content,
				}
				if block.IsError {
					item["is_error"] = true
				}
				out = append(out, item)
			}
		}
		return out
	default:
		return content
	}
}

type anthropicMessageResponse struct {
	Content []struct {
		Type  string         `json:"type"`
		Text  string         `json:"text"`
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
}
