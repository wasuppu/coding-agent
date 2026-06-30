package llm

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
)

type GeminiDirectClient struct {
	cfg Config
}

func NewGeminiDirectClient(cfg Config) *GeminiDirectClient {
	return &GeminiDirectClient{cfg: cfg}
}

func (c *GeminiDirectClient) CreateMessage(req Request) (Response, error) {
	body := geminiRequest(req)
	var out geminiResponse
	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + "/v1beta/models/" + req.Model + ":generateContent?key=" + url.QueryEscape(c.cfg.APIKey)
	err := doJSON(context.Background(), c.cfg.HTTPClient, "POST", endpoint, nil, body, &out)
	if err != nil {
		return Response{}, err
	}
	return geminiParseResponse(out), nil
}

func geminiRequest(req Request) map[string]any {
	body := map[string]any{
		"systemInstruction": geminiSystem(req.System),
		"contents":          geminiContents(req.Messages),
		"tools":             []map[string]any{{"functionDeclarations": geminiTools(req.Tools)}},
	}
	if req.MaxTokens > 0 {
		body["generationConfig"] = map[string]any{"maxOutputTokens": req.MaxTokens}
	}
	return body
}

func geminiParseResponse(out geminiResponse) Response {
	resp := Response{Raw: out, StopReason: "end_turn"}
	if len(out.Candidates) == 0 {
		return resp
	}
	for _, part := range out.Candidates[0].Content.Parts {
		if part.Text != "" {
			resp.Content = append(resp.Content, Text(part.Text))
		}
		if part.FunctionCall != nil {
			input := map[string]any{}
			data, _ := json.Marshal(part.FunctionCall.Args)
			_ = json.Unmarshal(data, &input)
			id := part.FunctionCall.Name
			if part.FunctionCall.ID != "" {
				id = part.FunctionCall.ID
			}
			resp.Content = append(resp.Content, ToolUse(id, part.FunctionCall.Name, input))
			resp.StopReason = "tool_use"
		}
	}
	return resp
}

func geminiSystem(system string) map[string]any {
	if system == "" {
		return nil
	}
	return map[string]any{
		"parts": []map[string]any{{"text": system}},
	}
}

func geminiContents(messages []Message) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		role := "user"
		if message.Role == "assistant" {
			role = "model"
		}
		out = append(out, map[string]any{
			"role":  role,
			"parts": geminiParts(message),
		})
	}
	return out
}

func geminiParts(message Message) []map[string]any {
	switch content := message.Content.(type) {
	case string:
		return []map[string]any{{"text": content}}
	case []ContentBlock:
		parts := make([]map[string]any, 0, len(content))
		for _, block := range content {
			switch block.Type {
			case "text":
				parts = append(parts, map[string]any{"text": block.Text})
			case "tool_result":
				parts = append(parts, map[string]any{
					"functionResponse": map[string]any{
						"name": block.ToolUseID,
						"response": map[string]any{
							"content": block.Content,
						},
					},
				})
			}
		}
		return parts
	default:
		return nil
	}
}

func geminiTools(tools []Tool) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		out = append(out, map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  tool.InputSchema,
		})
	}
	return out
}

type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text         string `json:"text"`
				FunctionCall *struct {
					ID   string `json:"id"`
					Name string `json:"name"`
					Args any    `json:"args"`
				} `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
}
