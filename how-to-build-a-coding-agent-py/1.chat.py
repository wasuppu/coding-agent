import os
from anthropic import Anthropic
from dotenv import load_dotenv

load_dotenv(override=True)

BLUE = "\033[94m"
YELLOW = "\033[93m"
GREY = "\033[90m"
RESET = "\033[0m"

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
                messages=self.conversation
            )
            self.conversation.append({"role": "assistant", "content": response.content})

            if response.stop_reason == "end_turn":
                for block in response.content:
                    if block.type == "thinking":
                        print(f"\n{GREY}[Thinking]: {block.thinking}{RESET}")
                    elif block.type == "text":
                        print(f"\n{YELLOW}DeepSeek{RESET}: {block.text}")
                return


if __name__ == "__main__":
    agent = Agent()
    agent.run()
