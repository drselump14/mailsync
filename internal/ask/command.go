package ask

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// LLM is what Rewrite needs: one reply to a list of messages.
type LLM interface {
	Chat(ctx context.Context, msgs []Message, maxTokens int) (string, error)
}

// Command is an LLM run as a shell command, e.g.
// `aichat -S -m deepseek:deepseek-chat` or `llm -m gpt-4o-mini`: the
// messages go to its stdin as one text (system prompt first), and its
// stdout is the reply. The command owns model choice and API keys.
type Command struct {
	Cmd string
}

func (c *Command) Chat(ctx context.Context, msgs []Message, _ int) (string, error) {
	var in strings.Builder
	for i, m := range msgs {
		if i > 0 {
			in.WriteString("\n\n")
		}
		in.WriteString(m.Content)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", c.Cmd)
	cmd.Stdin = strings.NewReader(in.String())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("LLM command %q: %w: %s", c.Cmd, err, clip(strings.TrimSpace(stderr.String()), 300))
	}
	return string(out), nil
}
