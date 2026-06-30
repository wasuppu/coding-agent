package llm

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

type Provider string

const (
	ProviderAnthropic Provider = "anthropic"
	ProviderDeepSeek  Provider = "deepseek"
	ProviderOpenAI    Provider = "openai"
	ProviderGemini    Provider = "gemini"
)

type Transport string

const (
	TransportDirect Transport = "direct"
	TransportSDK    Transport = "sdk"
)

type Config struct {
	Provider   Provider
	Transport  Transport
	APIKey     string
	BaseURL    string
	Model      string
	APIVersion string
	HTTPClient *http.Client
}

func ConfigFromEnv() Config {
	provider := strings.ToLower(envOr("LLM_PROVIDER", "anthropic"))
	transport := strings.ToLower(envOr("LLM_TRANSPORT", "sdk"))
	cfg := Config{
		Provider:   Provider(provider),
		Transport:  Transport(transport),
		Model:      envOr("MODEL_ID", ""),
		APIVersion: os.Getenv("ANTHROPIC_API_VERSION"),
		HTTPClient: &http.Client{Timeout: 120 * time.Second},
	}
	switch cfg.Provider {
	case ProviderAnthropic:
		cfg.APIKey = firstNonEmpty(os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("ANTHROPIC_AUTH_TOKEN"))
		cfg.BaseURL = envOr("ANTHROPIC_BASE_URL", "https://api.anthropic.com")
		if cfg.APIVersion == "" {
			cfg.APIVersion = "2023-06-01"
		}
	case ProviderOpenAI:
		cfg.APIKey = os.Getenv("OPENAI_API_KEY")
		cfg.BaseURL = envOr("OPENAI_BASE_URL", "https://api.openai.com/v1")
	case ProviderDeepSeek:
		cfg.APIKey = os.Getenv("DEEPSEEK_API_KEY")
		cfg.BaseURL = envOr("DEEPSEEK_BASE_URL", "https://api.deepseek.com/v1")
	case ProviderGemini:
		cfg.APIKey = os.Getenv("GEMINI_API_KEY")
		cfg.BaseURL = envOr("GEMINI_BASE_URL", "https://generativelanguage.googleapis.com")
	}
	return cfg
}

func NewClient(cfg Config) (Client, error) {
	switch cfg.Provider {
	case ProviderAnthropic:
		if cfg.Transport == TransportDirect {
			return NewAnthropicDirectClient(cfg), nil
		}
		return NewAnthropicSDKClient(cfg), nil
	case ProviderOpenAI:
		if cfg.Transport == TransportDirect {
			return NewOpenAIDirectClient(cfg), nil
		}
		return NewOpenAISDKClient(cfg), nil
	case ProviderDeepSeek:
		if cfg.Transport == TransportDirect {
			return NewDeepSeekDirectClient(cfg), nil
		}
		return NewDeepSeekSDKClient(cfg), nil
	case ProviderGemini:
		if cfg.Transport == TransportDirect {
			return NewGeminiDirectClient(cfg), nil
		}
		return NewGeminiSDKClient(cfg), nil
	default:
		return nil, fmt.Errorf("unsupported provider: %s", cfg.Provider)
	}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
