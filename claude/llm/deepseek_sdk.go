package llm

import (
	"context"

	openai "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

type DeepSeekSDKClient struct {
	cfg    Config
	client openai.Client
}

func NewDeepSeekSDKClient(cfg Config) *DeepSeekSDKClient {
	options := deepSeekOptions(cfg)
	return &DeepSeekSDKClient{
		cfg:    cfg,
		client: openai.NewClient(options...),
	}
}

func (c *DeepSeekSDKClient) CreateMessage(req Request) (Response, error) {
	body := deepSeekRequest(req)
	var out deepSeekChatCompletionResponse
	err := c.client.Post(context.Background(), "/chat/completions", body, &out)
	if err != nil {
		return Response{}, err
	}
	return deepSeekResponse(out), nil
}

func deepSeekOptions(cfg Config) []option.RequestOption {
	options := []option.RequestOption{}
	if cfg.APIKey != "" {
		options = append(options, option.WithAPIKey(cfg.APIKey))
	}
	if cfg.BaseURL != "" {
		options = append(options, option.WithBaseURL(cfg.BaseURL))
	}
	if cfg.HTTPClient != nil {
		options = append(options, option.WithHTTPClient(cfg.HTTPClient))
	}
	return options
}
