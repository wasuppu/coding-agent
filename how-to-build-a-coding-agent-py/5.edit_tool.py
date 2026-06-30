import json
import os
import subprocess
from pathlib import Path
from anthropic import Anthropic
from dotenv import load_dotenv

load_dotenv(override=True)

BLUE = "\033[94m"
YELLOW = "\033[93m"
GREY = "\033[90m"
CYAN = "\033[96m"
GREEN = "\033[92m"
RED = "\033[91m"
RESET = "\033[0m"


def read_file(path):
    with open(path, "r", encoding="utf-8") as f:
        return f.read()


def list_files(path="."):
    root = Path(path or ".")
    files = []

    for current, dirs, names in os.walk(root):
        current = Path(current)
        for name in dirs:
            files.append(str((current / name).relative_to(root)) + "/")
        for name in names:
            files.append(str((current / name).relative_to(root)))

    return json.dumps(files, ensure_ascii=False)


def bash(command):
    result = subprocess.run(command, shell=True, capture_output=True, text=True)
    output = (result.stdout + result.stderr).strip()
    if result.returncode:
        return f"Command failed with error: exit status {result.returncode}\nOutput: {output}"
    return output


def edit_file(path, old_str, new_str):
    file = Path(path)

    if not file.exists() and old_str == "":
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(new_str, encoding="utf-8")
        return f"Created {path}"

    content = file.read_text(encoding="utf-8")
    if old_str not in content:
        return f"Error: Text not found in {path}"

    file.write_text(content.replace(old_str, new_str, 1), encoding="utf-8")
    return f"Edited {path}"


TOOL_HANDLERS = {
    "read_file": lambda **kw: read_file(kw["path"]),
    "list_files": lambda **kw: list_files(kw.get("path", ".")),
    "bash": lambda **kw: bash(kw["command"]),
    "edit_file": lambda **kw: edit_file(kw["path"], kw["old_str"], kw["new_str"]),
}

TOOLS = [
    {
        "name": "read_file",
        "description": "Read the contents of a given relative file path. Use this when you want to see what's inside a file. Do not use this with directory names.",
        "input_schema": {
            "type": "object",
            "properties": {
                "path": {
                    "type": "string",
                    "description": "The relative path of a file in the working directory.",
                }
            },
            "required": ["path"],
            "additionalProperties": False,
        },
    },
    {
        "name": "list_files",
        "description": "List files and directories at a given path. If no path is provided, lists files in the current directory.",
        "input_schema": {
            "type": "object",
            "properties": {
                "path": {
                    "type": "string",
                    "description": "Optional relative path to list files from. Defaults to current directory if not provided.",
                }
            },
            "additionalProperties": False,
        },
    },
    {
        "name": "bash",
        "description": "Execute a bash command and return its output. Use this to run shell commands.",
        "input_schema": {
            "type": "object",
            "properties": {
                "command": {
                    "type": "string",
                    "description": "The bash command to execute.",
                }
            },
            "required": ["command"],
            "additionalProperties": False,
        },
    },
    {
        "name": "edit_file",
        "description": "Make edits to a text file.\n\nReplaces 'old_str' with 'new_str' in the given file. 'old_str' and 'new_str' MUST be different from each other.\n\nIf the file specified with path doesn't exist, it will be created.",
        "input_schema": {
            "type": "object",
            "properties": {
                "path": {
                    "type": "string",
                    "description": "The path to the file",
                },
                "old_str": {
                    "type": "string",
                    "description": "Text to search for - must match exactly and must only have one match exactly",
                },
                "new_str": {
                    "type": "string",
                    "description": "Text to replace old_str with",
                },
            },
            "required": ["path", "old_str", "new_str"],
            "additionalProperties": False,
        },
    },
]


class Agent:
    def __init__(self):
        self.client = Anthropic(base_url=os.getenv("ANTHROPIC_BASE_URL"))
        self.model = os.environ["MODEL_ID"]
        self.conversation = []

    def run(self):
        print(f"{YELLOW}Chat with DeepSeek (Anthropic SDK) | Ctrl+C to quit{RESET}")
        while True:
            try:
                query = input(f"\n{BLUE}You{RESET}: ").strip()
            except (KeyboardInterrupt, EOFError):
                print("\n\nGoodbye!")
                break
            if query.strip().lower() in ("q", "exit", ""):
                break
            if not query:
                continue
            self.conversation.append({"role": "user", "content": query})
            self.loop()

    def loop(self):
        while True:
            response = self.client.messages.create(
                model=self.model,
                max_tokens=1024,
                messages=self.conversation,
                tools=TOOLS,
            )
            self.conversation.append({"role": "assistant", "content": response.content})

            print(response)

            if response.stop_reason != "tool_use":
                self.print_message(response)
                return

            self.conversation.append({"role": "user", "content": self.handle_tools(response)})

    def handle_tools(self, response):
        results = []
        for block in response.content:
            if block.type != "tool_use":
                continue

            print(f"\n{CYAN}tool{RESET}: {block.name}({json.dumps(block.input, ensure_ascii=False)})")
            handler = TOOL_HANDLERS.get(block.name)

            try:
                output = handler(**block.input) if handler else f"Unknown tool: {block.name}"
                print(f"{GREEN}result{RESET}: {output}")
                results.append({"type": "tool_result", "tool_use_id": block.id, "content": output})
            except Exception as e:
                print(f"{RED}error{RESET}: {e}")
                results.append({
                    "type": "tool_result",
                    "tool_use_id": block.id,
                    "content": str(e),
                    "is_error": True,
                })

        return results

    def print_message(self, response):
        for block in response.content:
            if block.type == "thinking":
                print(f"\n{GREY}[Thinking]: {block.thinking}{RESET}")
            elif block.type == "text":
                print(f"\n{YELLOW}DeepSeek{RESET}: {block.text}")


if __name__ == "__main__":
    agent = Agent()
    agent.run()
