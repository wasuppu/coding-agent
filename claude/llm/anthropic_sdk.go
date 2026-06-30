package llm

import (
	"context"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type AnthropicSDKClient struct {
	cfg    Config
	client anthropic.Client
}

func NewAnthropicSDKClient(cfg Config) *AnthropicSDKClient {
	options := anthropicOptions(cfg)
	return &AnthropicSDKClient{
		cfg:    cfg,
		client: anthropic.NewClient(options...),
	}
}

func (c *AnthropicSDKClient) CreateMessage(req Request) (Response, error) {
	body := anthropicRequest(req)
	var out anthropicMessageResponse
	err := c.client.Post(context.Background(), "/v1/messages", body, &out)
	if err != nil {
		return Response{}, err
	}
	return anthropicParseResponse(out)
}

func anthropicOptions(cfg Config) []option.RequestOption {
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
