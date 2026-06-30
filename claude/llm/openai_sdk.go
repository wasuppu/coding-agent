package llm

import (
	"context"

	openai "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

type OpenAISDKClient struct {
	cfg    Config
	client openai.Client
}

func NewOpenAISDKClient(cfg Config) *OpenAISDKClient {
	options := openAIOptions(cfg)
	return &OpenAISDKClient{
		cfg:    cfg,
		client: openai.NewClient(options...),
	}
}

func (c *OpenAISDKClient) CreateMessage(req Request) (Response, error) {
	body := openAIRequest(req)
	var out openAIResponse
	err := c.client.Post(context.Background(), "/responses", body, &out)
	if err != nil {
		return Response{}, err
	}
	return openAIParseResponse(out), nil
}

func openAIOptions(cfg Config) []option.RequestOption {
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
