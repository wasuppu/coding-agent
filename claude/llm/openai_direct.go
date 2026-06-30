package llm

import (
	"context"
	"encoding/json"
	"strings"
)

type OpenAIDirectClient struct {
	cfg Config
}

func NewOpenAIDirectClient(cfg Config) *OpenAIDirectClient {
	return &OpenAIDirectClient{cfg: cfg}
}

func (c *OpenAIDirectClient) CreateMessage(req Request) (Response, error) {
	body := openAIRequest(req)
	headers := openAIHeaders(c.cfg)
	var out openAIResponse
	err := doJSON(context.Background(), c.cfg.HTTPClient, "POST", strings.TrimRight(c.cfg.BaseURL, "/")+"/responses", headers, body, &out)
	if err != nil {
		return Response{}, err
	}
	return openAIParseResponse(out), nil
}

func openAIRequest(req Request) map[string]any {
	body := map[string]any{
		"model":             req.Model,
		"input":             openAIInput(req),
		"tools":             openAITools(req.Tools),
		"max_output_tokens": req.MaxTokens,
	}
	if req.System != "" {
		body["instructions"] = req.System
	}
	return body
}

func openAIHeaders(cfg Config) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + cfg.APIKey,
	}
}

func openAIParseResponse(out openAIResponse) Response {
	resp := Response{Raw: out, StopReason: "end_turn"}
	for _, item := range out.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" || part.Type == "text" {
					resp.Content = append(resp.Content, Text(part.Text))
				}
			}
		case "function_call":
			input := map[string]any{}
			if item.Arguments != "" {
				_ = json.Unmarshal([]byte(item.Arguments), &input)
			}
			id := item.CallID
			if id == "" {
				id = item.ID
			}
			resp.Content = append(resp.Content, ToolUse(id, item.Name, input))
			resp.StopReason = "tool_use"
		}
	}
	return resp
}

func openAITools(tools []Tool) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		out = append(out, map[string]any{
			"type":        "function",
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  tool.InputSchema,
		})
	}
	return out
}

func openAIInput(req Request) []map[string]any {
	items := make([]map[string]any, 0, len(req.Messages)+1)
	if req.System != "" {
		items = append(items, map[string]any{
			"role": "system",
			"content": []map[string]any{{
				"type": "input_text",
				"text": req.System,
			}},
		})
	}
	for _, message := range req.Messages {
		items = append(items, openAIMessage(message))
	}
	return items
}

func openAIMessage(message Message) map[string]any {
	switch content := message.Content.(type) {
	case string:
		return map[string]any{
			"role": message.Role,
			"content": []map[string]any{{
				"type": "input_text",
				"text": content,
			}},
		}
	case []ContentBlock:
		parts := make([]map[string]any, 0, len(content))
		for _, block := range content {
			switch block.Type {
			case "text":
				parts = append(parts, map[string]any{
					"type": "input_text",
					"text": block.Text,
				})
			case "tool_result":
				parts = append(parts, map[string]any{
					"type":    "function_call_output",
					"call_id": block.ToolUseID,
					"output":  block.Content,
				})
			}
		}
		return map[string]any{
			"role":    message.Role,
			"content": parts,
		}
	default:
		return map[string]any{"role": message.Role, "content": []map[string]any{}}
	}
}

type openAIResponse struct {
	Output []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
}
