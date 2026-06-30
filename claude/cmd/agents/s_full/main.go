package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"claude/llm"

	"github.com/joho/godotenv"
)

var (
	model          string
	system         string
	workDir        string
	teamDir        string
	inboxDir       string
	tasksDir       string
	skillsDir      string
	transcriptDir  string
	todo           *TodoManager
	skills         *SkillLoader
	taskMgr        *TaskManager
	bg             *BackgroundManager
	bus            *MessageBus
	team           *TeammateManager
	shutdownReqs   = map[string]map[string]any{}
	planReqs       = map[string]map[string]any{}
	tokenThreshold = 100000
	pollInterval   = 5
	idleTimeout    = 60
	tools          = []llm.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"command": map[string]any{"type": "string"}},
				"required":   []string{"command"},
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
			Name:        "TodoWrite",
			Description: "Update task tracking list.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"items": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"content":    map[string]any{"type": "string"},
								"status":     map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}},
								"activeForm": map[string]any{"type": "string"},
							},
							"required": []string{"content", "status", "activeForm"},
						},
					},
				},
				"required": []string{"items"},
			},
		},
		{
			Name:        "task",
			Description: "Spawn a subagent for isolated exploration or work.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":     map[string]any{"type": "string"},
					"agent_type": map[string]any{"type": "string", "enum": []string{"Explore", "general-purpose"}},
				},
				"required": []string{"prompt"},
			},
		},
		{
			Name:        "load_skill",
			Description: "Load specialized knowledge by name.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"name": map[string]any{"type": "string"}},
				"required":   []string{"name"},
			},
		},
		{
			Name:        "compress",
			Description: "Manually compress conversation context.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "background_run",
			Description: "Run command in background thread.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
					"timeout": map[string]any{"type": "integer"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "check_background",
			Description: "Check background task status.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
			},
		},
		{
			Name:        "task_create",
			Description: "Create a persistent file task.",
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
			Name:        "task_get",
			Description: "Get task details by ID.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "integer"}},
				"required":   []string{"task_id"},
			},
		},
		{
			Name:        "task_update",
			Description: "Update task status or dependencies.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer"},
					"status":  map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed", "deleted"}},
					"add_blocked_by": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "integer"},
					},
					"remove_blocked_by": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "integer"},
					},
				},
				"required": []string{"task_id"},
			},
		},
		{
			Name:        "task_list",
			Description: "List all tasks.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "spawn_teammate",
			Description: "Spawn a persistent autonomous teammate.",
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
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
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
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "broadcast",
			Description: "Send message to all teammates.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"content": map[string]any{"type": "string"}},
				"required":   []string{"content"},
			},
		},
		{
			Name:        "shutdown_request",
			Description: "Request a teammate to shut down.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"teammate": map[string]any{"type": "string"}},
				"required":   []string{"teammate"},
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
			Description: "Enter idle state.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "claim_task",
			Description: "Claim a task from the board.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "integer"}},
				"required":   []string{"task_id"},
			},
		},
	}
)

func main() {
	_ = godotenv.Load()

	workDir = workdir()
	model = os.Getenv("MODEL_ID")
	teamDir = filepath.Join(workDir, ".team")
	inboxDir = filepath.Join(teamDir, "inbox")
	tasksDir = filepath.Join(workDir, ".tasks")
	skillsDir = filepath.Join(workDir, "skills")
	transcriptDir = filepath.Join(workDir, ".transcripts")

	todo = NewTodoManager()
	skills = NewSkillLoader(skillsDir)
	taskMgr = NewTaskManager(tasksDir)
	bg = NewBackgroundManager()
	bus = NewMessageBus(inboxDir)
	team = NewTeammateManager(bus, taskMgr)

	system = fmt.Sprintf("You are a coding agent at %s. Use tools to solve tasks.\nPrefer task_create/task_update/task_list for multi-step work. Use TodoWrite for short checklists.\nUse task for subagent delegation. Use load_skill for specialized knowledge.\nSkills: %s", workDir, skills.Descriptions())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms_full >> \033[0m")
		if !scanner.Scan() {
			break
		}
		query := strings.TrimSpace(scanner.Text())
		if query == "" || strings.EqualFold(query, "q") || strings.EqualFold(query, "exit") {
			break
		}
		if query == "/compact" {
			if len(history) > 0 {
				fmt.Println("[manual compact via /compact]")
				history = autoCompact(client, history)
			}
			continue
		}
		if query == "/tasks" {
			fmt.Println(taskMgr.ListAll())
			continue
		}
		if query == "/team" {
			fmt.Println(team.ListAll())
			continue
		}
		if query == "/inbox" {
			fmt.Println(bus.ReadInboxJSON("lead"))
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
	roundsWithoutTodo := 0
	for {
		microcompact(*messages)
		if estimateTokens(*messages) > tokenThreshold {
			fmt.Println("[auto-compact triggered]")
			*messages = autoCompact(client, *messages)
		}

		notifs := bg.Drain()
		if len(notifs) > 0 {
			lines := make([]string, 0, len(notifs))
			for _, n := range notifs {
				lines = append(lines, fmt.Sprintf("[bg:%s] %s: %s", asString(n["task_id"]), asString(n["status"]), asString(n["result"])))
			}
			*messages = append(*messages, llm.UserText("<background-results>\n"+strings.Join(lines, "\n")+"\n</background-results>"))
		}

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
		usedTodo := false
		manualCompact := false
		for _, block := range response.Content {
			if block.Type != "tool_use" {
				continue
			}
			if block.Name == "compress" {
				manualCompact = true
			}
			output := runTool(client, block.Name, block.Input)
			fmt.Printf("> %s:\n", block.Name)
			fmt.Println(truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
			if block.Name == "TodoWrite" {
				usedTodo = true
			}
		}

		if usedTodo {
			roundsWithoutTodo = 0
		} else {
			roundsWithoutTodo++
		}
		if todo.HasOpenItems() && roundsWithoutTodo >= 3 {
			results = append(results, llm.Text("<reminder>Update your todos.</reminder>"))
		}

		*messages = append(*messages, llm.UserBlocks(results))
		if manualCompact {
			fmt.Println("[manual compact]")
			*messages = autoCompact(client, *messages)
			return nil
		}
	}
}
