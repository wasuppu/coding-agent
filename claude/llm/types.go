package llm

import (
	"encoding/json"
	"fmt"
)

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

type TextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ToolUseBlock struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type ToolResultBlock struct {
	Type      string `json:"type"`
	ToolUseID string `json:"tool_use_id"`
	Content   string `json:"content"`
	IsError   bool   `json:"is_error,omitempty"`
}

type ContentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   string         `json:"content,omitempty"`
	IsError   bool           `json:"is_error,omitempty"`
}

func Text(text string) ContentBlock {
	return ContentBlock{Type: "text", Text: text}
}

func ToolUse(id, name string, input map[string]any) ContentBlock {
	return ContentBlock{
		Type:  "tool_use",
		ID:    id,
		Name:  name,
		Input: input,
	}
}

func ToolResult(toolUseID, content string) ContentBlock {
	return ContentBlock{
		Type:      "tool_result",
		ToolUseID: toolUseID,
		Content:   content,
	}
}

func (b ContentBlock) MarshalJSON() ([]byte, error) {
	switch b.Type {
	case "text":
		return json.Marshal(TextBlock{Type: b.Type, Text: b.Text})
	case "tool_use":
		return json.Marshal(ToolUseBlock{
			Type:  b.Type,
			ID:    b.ID,
			Name:  b.Name,
			Input: b.Input,
		})
	case "tool_result":
		return json.Marshal(ToolResultBlock{
			Type:      b.Type,
			ToolUseID: b.ToolUseID,
			Content:   b.Content,
			IsError:   b.IsError,
		})
	default:
		return nil, fmt.Errorf("unknown content block type: %s", b.Type)
	}
}

type Message struct {
	Role    string         `json:"role"`
	Content any            `json:"content"`
	Name    string         `json:"name,omitempty"`
	Meta    map[string]any `json:"meta,omitempty"`
}

func UserText(text string) Message {
	return Message{Role: "user", Content: text}
}

func UserBlocks(blocks []ContentBlock) Message {
	return Message{Role: "user", Content: blocks}
}

func AssistantBlocks(blocks []ContentBlock) Message {
	return Message{Role: "assistant", Content: blocks}
}

func (m Message) ContentBlocks() []ContentBlock {
	switch v := m.Content.(type) {
	case []ContentBlock:
		return v
	case string:
		return []ContentBlock{{Type: "text", Text: v}}
	default:
		return nil
	}
}

type Request struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []Tool
	MaxTokens int
}

type Response struct {
	Content    []ContentBlock
	StopReason string
	Raw        any
}

type Client interface {
	CreateMessage(req Request) (Response, error)
}
