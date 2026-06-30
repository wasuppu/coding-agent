package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"claude/llm"

	"github.com/joho/godotenv"
)

var (
	model    string
	system   string
	repoRoot string
	tasks    *TaskManager
	events   *EventBus
	trees    *WorktreeManager
	tools    = []llm.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command in the current workspace (blocking).",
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
			Name:        "task_create",
			Description: "Create a new task on the shared task board.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"subject":     map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
				},
				"required": []string{"subject"},
			},
		},
		{
			Name:        "task_list",
			Description: "List all tasks with status, owner, and worktree binding.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "task_get",
			Description: "Get task details by ID.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer"},
				},
				"required": []string{"task_id"},
			},
		},
		{
			Name:        "task_update",
			Description: "Update task status or owner.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer"},
					"status": map[string]any{
						"type": "string",
						"enum": []string{"pending", "in_progress", "completed"},
					},
					"owner": map[string]any{"type": "string"},
				},
				"required": []string{"task_id"},
			},
		},
		{
			Name:        "task_bind_worktree",
			Description: "Bind a task to a worktree name.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":  map[string]any{"type": "integer"},
					"worktree": map[string]any{"type": "string"},
					"owner":    map[string]any{"type": "string"},
				},
				"required": []string{"task_id", "worktree"},
			},
		},
		{
			Name:        "worktree_create",
			Description: "Create a git worktree and optionally bind it to a task.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":     map[string]any{"type": "string"},
					"task_id":  map[string]any{"type": "integer"},
					"base_ref": map[string]any{"type": "string"},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "worktree_list",
			Description: "List worktrees tracked in .worktrees/index.json.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "worktree_status",
			Description: "Show git status for one worktree.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "worktree_run",
			Description: "Run a shell command in a named worktree directory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":    map[string]any{"type": "string"},
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"name", "command"},
			},
		},
		{
			Name:        "worktree_remove",
			Description: "Remove a worktree and optionally mark its bound task completed.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":          map[string]any{"type": "string"},
					"force":         map[string]any{"type": "boolean"},
					"complete_task": map[string]any{"type": "boolean"},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "worktree_keep",
			Description: "Mark a worktree as kept in lifecycle state without removing it.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "worktree_events",
			Description: "List recent worktree/task lifecycle events from .worktrees/events.jsonl.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer"},
				},
			},
		},
	}
)

func main() {
	_ = godotenv.Load()

	model = os.Getenv("MODEL_ID")
	repoRoot = detectRepoRoot(workdir())
	tasks = NewTaskManager(repoRoot + "/.tasks")
	events = NewEventBus(repoRoot + "/.worktrees/events.jsonl")
	trees = NewWorktreeManager(repoRoot, tasks, events)
	system = fmt.Sprintf("You are a coding agent at %s. Use task + worktree tools for multi-task work. For parallel or risky changes: create tasks, allocate worktree lanes, run commands in those lanes, then choose keep/remove for closeout. Use worktree_events when you need lifecycle visibility.", workdir())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms12 >> \033[0m")
		if !scanner.Scan() {
			break
		}
		query := strings.TrimSpace(scanner.Text())
		if query == "" || strings.EqualFold(query, "q") || strings.EqualFold(query, "exit") {
			break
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
			output := runTool(block.Name, block.Input)
			fmt.Printf("> %s:\n", block.Name)
			fmt.Println(truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
		}
		*messages = append(*messages, llm.UserBlocks(results))
	}
}
