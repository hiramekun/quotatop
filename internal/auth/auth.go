package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

const statusOutputLimit = 64 << 10

type Provider string

const (
	Codex  Provider = "codex"
	Claude Provider = "claude"
)

func ParseProvider(value string) (Provider, error) {
	switch Provider(strings.ToLower(value)) {
	case Codex:
		return Codex, nil
	case Claude:
		return Claude, nil
	default:
		return "", fmt.Errorf("unknown provider %q; expected codex or claude", value)
	}
}

type Streams struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

type Status struct {
	Provider  Provider `json:"provider"`
	Available bool     `json:"available"`
	LoggedIn  bool     `json:"logged_in"`
	Method    string   `json:"method,omitempty"`
	Error     string   `json:"error,omitempty"`
}

type Executor interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, path string, args []string, streams Streams) error
}

type OSExecutor struct{}

func (OSExecutor) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (OSExecutor) Run(ctx context.Context, path string, args []string, streams Streams) error {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = streams.Stdin
	cmd.Stdout = streams.Stdout
	cmd.Stderr = streams.Stderr
	return cmd.Run()
}

type Manager struct {
	executor Executor
}

func NewManager(executor Executor) *Manager {
	if executor == nil {
		executor = OSExecutor{}
	}
	return &Manager{executor: executor}
}

// Login delegates the complete interactive login flow to the official CLI.
// The caller-provided streams are connected directly and are not inspected.
func (m *Manager) Login(ctx context.Context, provider Provider, streams Streams) error {
	command, err := loginCommand(provider)
	if err != nil {
		return err
	}
	return m.runDelegated(ctx, command, streams)
}

// Logout delegates credential removal to the official CLI. It is only called
// for an explicit user command.
func (m *Manager) Logout(ctx context.Context, provider Provider, streams Streams) error {
	command, err := logoutCommand(provider)
	if err != nil {
		return err
	}
	return m.runDelegated(ctx, command, streams)
}

func (m *Manager) Status(ctx context.Context) []Status {
	return []Status{
		m.providerStatus(ctx, Codex),
		m.providerStatus(ctx, Claude),
	}
}

type delegatedCommand struct {
	binary string
	args   []string
}

func loginCommand(provider Provider) (delegatedCommand, error) {
	switch provider {
	case Codex:
		// No API-key/token flags: use Codex CLI's managed ChatGPT browser flow.
		return delegatedCommand{binary: "codex", args: []string{"login"}}, nil
	case Claude:
		// Explicitly choose Anthropic's subscription login flow, not Console API billing.
		return delegatedCommand{binary: "claude", args: []string{"auth", "login", "--claudeai"}}, nil
	default:
		return delegatedCommand{}, fmt.Errorf("unsupported provider %q", provider)
	}
}

func logoutCommand(provider Provider) (delegatedCommand, error) {
	switch provider {
	case Codex:
		return delegatedCommand{binary: "codex", args: []string{"logout"}}, nil
	case Claude:
		return delegatedCommand{binary: "claude", args: []string{"auth", "logout"}}, nil
	default:
		return delegatedCommand{}, fmt.Errorf("unsupported provider %q", provider)
	}
}

func (m *Manager) runDelegated(ctx context.Context, command delegatedCommand, streams Streams) error {
	path, err := m.executor.LookPath(command.binary)
	if err != nil {
		return fmt.Errorf("%s CLI not found in PATH", command.binary)
	}
	if err := m.executor.Run(ctx, path, command.args, streams); err != nil {
		return fmt.Errorf("%s CLI: %w", command.binary, err)
	}
	return nil
}

func (m *Manager) providerStatus(ctx context.Context, provider Provider) Status {
	status := Status{Provider: provider, Method: "none"}
	command := delegatedCommand{}
	switch provider {
	case Codex:
		command = delegatedCommand{binary: "codex", args: []string{"login", "status"}}
	case Claude:
		command = delegatedCommand{binary: "claude", args: []string{"auth", "status", "--json"}}
	default:
		status.Error = "unsupported provider"
		return status
	}

	path, err := m.executor.LookPath(command.binary)
	if err != nil {
		status.Error = "CLI not found in PATH"
		return status
	}
	status.Available = true

	stdout := newBoundedBuffer(statusOutputLimit)
	stderr := newBoundedBuffer(statusOutputLimit)
	err = m.executor.Run(ctx, path, command.args, Streams{Stdout: stdout, Stderr: stderr})
	if provider == Codex {
		if err != nil {
			if ctx.Err() != nil {
				status.Error = safeStatusError(ctx)
				return status
			}
			if !isExitError(err) {
				status.Error = safeStatusError(ctx)
			}
			return status
		}
		status.LoggedIn = true
		status.Method = codexMethod(stdout.String() + "\n" + stderr.String())
		return status
	}

	var response struct {
		LoggedIn   bool   `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
	}
	if decodeErr := json.Unmarshal(stdout.Bytes(), &response); decodeErr != nil {
		if ctx.Err() != nil {
			status.Error = safeStatusError(ctx)
			return status
		}
		if err == nil {
			status.Error = "Claude CLI returned an unexpected status response"
		} else if !isExitError(err) {
			status.Error = safeStatusError(ctx)
		}
		return status
	}
	status.LoggedIn = response.LoggedIn
	status.Method = claudeMethod(response.AuthMethod, response.LoggedIn)
	return status
}

type boundedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func newBoundedBuffer(limit int) *boundedBuffer {
	return &boundedBuffer{limit: limit}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	originalLength := len(p)
	remaining := b.limit - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.buffer.Write(p)
	}
	// Report the original length so verbose child output cannot make the
	// official CLI fail with io.ErrShortWrite.
	return originalLength, nil
}

func (b *boundedBuffer) Bytes() []byte  { return b.buffer.Bytes() }
func (b *boundedBuffer) String() string { return b.buffer.String() }

func codexMethod(output string) string {
	lower := strings.ToLower(output)
	switch {
	case strings.Contains(lower, "chatgpt"):
		return "chatgpt"
	case strings.Contains(lower, "api key"), strings.Contains(lower, "api-key"):
		return "api-key"
	case strings.Contains(lower, "access token"), strings.Contains(lower, "personal access"):
		return "access-token"
	default:
		return "managed-by-codex-cli"
	}
}

func claudeMethod(method string, loggedIn bool) string {
	if !loggedIn {
		return "none"
	}
	normalized := strings.ToLower(strings.TrimSpace(method))
	switch normalized {
	case "oauth", "claudeai", "claude.ai", "subscription":
		return "claude-subscription"
	case "api_key", "api-key", "apikey", "console":
		return "api-key"
	case "sso":
		return "sso"
	case "bedrock", "vertex", "foundry":
		return normalized
	default:
		return "managed-by-claude-cli"
	}
}

func isExitError(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr)
}

func safeStatusError(ctx context.Context) string {
	if ctx.Err() != nil {
		return "status check timed out or was cancelled"
	}
	return "could not run CLI status check"
}
