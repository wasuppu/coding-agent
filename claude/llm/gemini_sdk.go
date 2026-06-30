package llm

import (
	"context"
	"encoding/json"

	"google.golang.org/genai"
)

type GeminiSDKClient struct {
	cfg    Config
	client *genai.Client
}

func NewGeminiSDKClient(cfg Config) *GeminiSDKClient {
	client, _ := genai.NewClient(context.Background(), geminiClientConfig(cfg))
	return &GeminiSDKClient{
		cfg:    cfg,
		client: client,
	}
}

func (c *GeminiSDKClient) CreateMessage(req Request) (Response, error) {
	contents := geminiSDKContents(req.Messages)
	config := geminiSDKRequestConfig(req)
	out, err := c.client.Models.GenerateContent(context.Background(), req.Model, contents, config)
	if err != nil {
		return Response{}, err
	}
	return geminiSDKParseResponse(out), nil
}

func geminiClientConfig(cfg Config) *genai.ClientConfig {
	return &genai.ClientConfig{
		APIKey:     cfg.APIKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: cfg.HTTPClient,
	}
}

func geminiSDKContents(messages []Message) []*genai.Content {
	out := make([]*genai.Content, 0, len(messages))
	for _, message := range messages {
		role := "user"
		if message.Role == "assistant" {
			role = "model"
		}
		out = append(out, &genai.Content{
			Role:  role,
			Parts: geminiSDKParts(message),
		})
	}
	return out
}

func geminiSDKRequestConfig(req Request) *genai.GenerateContentConfig {
	config := &genai.GenerateContentConfig{
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{{Text: req.System}},
		},
		Tools: []*genai.Tool{{
			FunctionDeclarations: geminiSDKTools(req.Tools),
		}},
	}
	if req.MaxTokens > 0 {
		config.MaxOutputTokens = int32(req.MaxTokens)
	}
	return config
}

func geminiSDKParseResponse(out *genai.GenerateContentResponse) Response {
	resp := Response{Raw: out, StopReason: "end_turn"}
	if len(out.Candidates) == 0 || out.Candidates[0].Content == nil {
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
			id := part.FunctionCall.ID
			if id == "" {
				id = part.FunctionCall.Name
			}
			resp.Content = append(resp.Content, ToolUse(id, part.FunctionCall.Name, input))
			resp.StopReason = "tool_use"
		}
	}
	return resp
}

func geminiSDKParts(message Message) []*genai.Part {
	switch content := message.Content.(type) {
	case string:
		return []*genai.Part{{Text: content}}
	case []ContentBlock:
		parts := make([]*genai.Part, 0, len(content))
		for _, block := range content {
			switch block.Type {
			case "text":
				parts = append(parts, &genai.Part{Text: block.Text})
			case "tool_result":
				parts = append(parts, &genai.Part{
					FunctionResponse: &genai.FunctionResponse{
						Name:     block.ToolUseID,
						Response: map[string]any{"content": block.Content},
					},
				})
			}
		}
		return parts
	default:
		return nil
	}
}

func geminiSDKTools(tools []Tool) []*genai.FunctionDeclaration {
	out := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, tool := range tools {
		out = append(out, &genai.FunctionDeclaration{
			Name:                 tool.Name,
			Description:          tool.Description,
			ParametersJsonSchema: tool.InputSchema,
		})
	}
	return out
}
