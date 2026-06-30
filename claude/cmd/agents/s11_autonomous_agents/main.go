package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"claude/llm"

	"github.com/joho/godotenv"
)

var (
	model        string
	system       string
	teamDir      string
	inboxDir     string
	tasksDir     string
	bus          *MessageBus
	team         *TeammateManager
	shutdownReqs = NewRequestTracker()
	planReqs     = NewRequestTracker()
	tools        = []llm.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "read_file",
			Description: "Read file contents.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string"},
					"limit": map[string]any{"type": "integer"},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "write_file",
			Description: "Write content to file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
		},
		{
			Name:        "edit_file",
			Description: "Replace exact text in file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string"},
					"old_text": map[string]any{"type": "string"},
					"new_text": map[string]any{"type": "string"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
		},
		{
			Name:        "spawn_teammate",
			Description: "Spawn an autonomous teammate.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":   map[string]any{"type": "string"},
					"role":   map[string]any{"type": "string"},
					"prompt": map[string]any{"type": "string"},
				},
				"required": []string{"name", "role", "prompt"},
			},
		},
		{
			Name:        "list_teammates",
			Description: "List all teammates.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "send_message",
			Description: "Send a message to a teammate.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to":       map[string]any{"type": "string"},
					"content":  map[string]any{"type": "string"},
					"msg_type": map[string]any{"type": "string", "enum": validMessageTypesList()},
				},
				"required": []string{"to", "content"},
			},
		},
		{
			Name:        "read_inbox",
			Description: "Read and drain the lead's inbox.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "broadcast",
			Description: "Send a message to all teammates.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "shutdown_request",
			Description: "Request a teammate to shut down.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"teammate": map[string]any{"type": "string"},
				},
				"required": []string{"teammate"},
			},
		},
		{
			Name:        "shutdown_response",
			Description: "Check shutdown request status.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_id": map[string]any{"type": "string"},
				},
				"required": []string{"request_id"},
			},
		},
		{
			Name:        "plan_approval",
			Description: "Approve or reject a teammate's plan.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_id": map[string]any{"type": "string"},
					"approve":    map[string]any{"type": "boolean"},
					"feedback":   map[string]any{"type": "string"},
				},
				"required": []string{"request_id", "approve"},
			},
		},
		{
			Name:        "idle",
			Description: "Enter idle state (for lead -- rarely used).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "claim_task",
			Description: "Claim a task from the board by ID.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer"},
				},
				"required": []string{"task_id"},
			},
		},
	}
)

func main() {
	_ = godotenv.Load()

	model = os.Getenv("MODEL_ID")
	teamDir = filepath.Join(workdir(), ".team")
	inboxDir = filepath.Join(teamDir, "inbox")
	tasksDir = filepath.Join(workdir(), ".tasks")
	bus = NewMessageBus(inboxDir)
	team = NewTeammateManager(teamDir, bus)
	system = fmt.Sprintf("You are a team lead at %s. Teammates are autonomous -- they find work themselves.", workdir())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms11 >> \033[0m")
		if !scanner.Scan() {
			break
		}
		query := strings.TrimSpace(scanner.Text())
		if query == "" || strings.EqualFold(query, "q") || strings.EqualFold(query, "exit") {
			break
		}
		if query == "/team" {
			fmt.Println(team.ListAll())
			continue
		}
		if query == "/inbox" {
			fmt.Println(bus.ReadInboxJSON("lead"))
			continue
		}
		if query == "/tasks" {
			fmt.Println(renderTaskBoard())
			continue
		}
		history = append(history, llm.UserText(query))
		if err := agentLoop(client, &history); err != nil {
			fmt.Fprintln(os.Stderr, err)
			fmt.Println()
			continue
		}
		if len(history) > 0 && history[len(history)-1].Role == "assistant" {
			for _, block := range history[len(history)-1].ContentBlocks() {
				if block.Type == "text" && block.Text != "" {
					fmt.Println(block.Text)
				}
			}
		}
		fmt.Println()
	}
}

func agentLoop(client llm.Client, messages *[]llm.Message) error {
	for {
		inbox := bus.ReadInbox("lead")
		if len(inbox) > 0 {
			*messages = append(*messages, llm.UserText("<inbox>"+mustJSON(inbox)+"</inbox>"))
		}

		response, err := client.CreateMessage(llm.Request{
			Model:     model,
			System:    system,
			Messages:  *messages,
			Tools:     tools,
			MaxTokens: 8000,
		})
		if err != nil {
			return err
		}
		*messages = append(*messages, llm.AssistantBlocks(response.Content))
		if response.StopReason != "tool_use" {
			return nil
		}

		results := make([]llm.ContentBlock, 0)
		for _, block := range response.Content {
			if block.Type != "tool_use" {
				continue
			}
			output := runLeadTool(block.Name, block.Input)
			fmt.Printf("> %s:\n", block.Name)
			fmt.Println(truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
		}
		*messages = append(*messages, llm.UserBlocks(results))
	}
}

func renderTaskBoard() string {
	_ = os.MkdirAll(tasksDir, 0o755)
	files, err := filepath.Glob(filepath.Join(tasksDir, "task_*.json"))
	if err != nil || len(files) == 0 {
		return "No tasks."
	}
	lines := make([]string, 0, len(files))
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		task := map[string]any{}
		if err := json.Unmarshal(data, &task); err != nil {
			continue
		}
		marker := "[?]"
		switch asString(task["status"]) {
		case "pending":
			marker = "[ ]"
		case "in_progress":
			marker = "[>]"
		case "completed":
			marker = "[x]"
		}
		owner := ""
		if value := asString(task["owner"]); value != "" {
			owner = " @" + value
		}
		lines = append(lines, fmt.Sprintf("  %s #%d: %s%s", marker, asInt(task["id"]), asString(task["subject"]), owner))
	}
	if len(lines) == 0 {
		return "No tasks."
	}
	return strings.Join(lines, "\n")
}
