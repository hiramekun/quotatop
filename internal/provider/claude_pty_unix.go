//go:build !windows

package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
)

const maxClaudePTYOutput = 1 << 20

type claudePTYProbe struct {
	binary string
}

func newClaudePTYProbe(binary string) claudeUsageProbe {
	return &claudePTYProbe{binary: binary}
}

func (p *claudePTYProbe) Probe(ctx context.Context) ([]byte, error) {
	binary, err := exec.LookPath(p.binary)
	if err != nil {
		return nil, ErrClaudeNotInstalled
	}
	loggedIn, err := claudeCLIAuthenticated(ctx, binary, claudeProbeEnvironment(os.Environ(), ""))
	if err != nil {
		return nil, err
	}
	if !loggedIn {
		return nil, ErrClaudeNotSignedIn
	}
	probeDir, sessionID, err := prepareClaudeProbeState()
	if err != nil {
		return nil, err
	}
	cleanupClaudeProbeTranscript(sessionID)
	defer cleanupClaudeProbeTranscript(sessionID)

	cmd := exec.CommandContext(ctx, binary,
		"--safe-mode",
		"--allowed-tools", "",
		"--strict-mcp-config",
		"--session-id", sessionID,
	)
	cmd.Dir = probeDir
	cmd.Env = claudeProbeEnvironment(os.Environ(), probeDir)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 50, Cols: 160})
	if err != nil {
		return nil, fmt.Errorf("start Claude Code PTY: %w", err)
	}

	done := make(chan struct{})
	var doneOnce sync.Once
	stopReads := func() { doneOnce.Do(func() { close(done) }) }
	readCh := make(chan claudePTYRead, 16)
	go readClaudePTY(ptmx, readCh, done)
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	waitConsumed := false

	defer func() {
		stopReads()
		_, _ = io.WriteString(ptmx, "/exit\r")
		_ = ptmx.Close()
		if waitConsumed {
			return
		}
		select {
		case <-waitCh:
		case <-time.After(500 * time.Millisecond):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case <-waitCh:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()

	startupTimer := time.NewTimer(2 * time.Second)
	defer startupTimer.Stop()
	retryTicker := time.NewTicker(3 * time.Second)
	defer retryTicker.Stop()
	enterTicker := time.NewTicker(800 * time.Millisecond)
	defer enterTicker.Stop()

	var output bytes.Buffer
	var scanTail string
	commandSent := false
	commandAttempts := 0
	triggered := make(map[string]bool)
	var settle <-chan time.Time
	var settleTimer *time.Timer
	defer func() {
		if settleTimer != nil {
			settleTimer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-startupTimer.C:
			if !commandSent {
				_, _ = io.WriteString(ptmx, "/usage\r")
				commandSent = true
				commandAttempts++
			}
		case <-retryTicker.C:
			if commandSent && commandAttempts < 3 && !claudeUsageOutputComplete(scanTail) {
				_, _ = io.WriteString(ptmx, "/usage\r")
				commandAttempts++
			}
		case <-enterTicker.C:
			if commandSent && !claudeUsageOutputComplete(scanTail) {
				_, _ = io.WriteString(ptmx, "\r")
			}
		case event := <-readCh:
			if len(event.data) > 0 {
				if output.Len()+len(event.data) > maxClaudePTYOutput {
					return nil, errors.New("Claude Code PTY output exceeded 1 MiB")
				}
				_, _ = output.Write(event.data)
				if bytes.Contains(event.data, []byte("\x1b[6n")) {
					_, _ = io.WriteString(ptmx, "\x1b[1;1R")
				}

				scanTail += string(event.data)
				if len(scanTail) > 64<<10 {
					scanTail = scanTail[len(scanTail)-(64<<10):]
				}
				normalized := compactClaudeText(stripClaudeTerminalControls(scanTail))
				claudeRespondToKnownPrompts(ptmx, normalized, triggered)

				if claudeUsageOutputComplete(scanTail) || claudeUsageOutputTerminalError(normalized) {
					if settleTimer != nil {
						settleTimer.Stop()
					}
					settleTimer = time.NewTimer(2 * time.Second)
					settle = settleTimer.C
				}
			}
			if event.err != nil && !errors.Is(event.err, io.EOF) {
				if output.Len() == 0 {
					return nil, errors.New("read Claude Code PTY")
				}
			}
		case err := <-waitCh:
			waitConsumed = true
			if drainErr := drainClaudePTY(readCh, &output, 150*time.Millisecond); drainErr != nil {
				return nil, drainErr
			}
			if output.Len() > 0 {
				return append([]byte(nil), output.Bytes()...), nil
			}
			if err != nil {
				return nil, errors.New("Claude Code exited before /usage was available")
			}
			return nil, errors.New("Claude Code exited without /usage output")
		case <-settle:
			return append([]byte(nil), output.Bytes()...), nil
		}
	}
}

func claudeCLIAuthenticated(ctx context.Context, binary string, environment []string) (bool, error) {
	cmd := exec.CommandContext(ctx, binary, "auth", "status", "--json")
	cmd.Env = environment
	var output claudeBoundedBuffer
	output.limit = 64 << 10
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
	runErr := cmd.Run()
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if err := json.Unmarshal(output.Bytes(), &status); err == nil {
		return status.LoggedIn, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if runErr != nil {
		return false, errors.New("Claude Code auth status failed")
	}
	return false, errors.New("Claude Code auth status returned invalid JSON")
}

type claudeBoundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *claudeBoundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, errors.New("Claude Code auth status output exceeded 64 KiB")
	}
	return b.Buffer.Write(p)
}

func drainClaudePTY(ch <-chan claudePTYRead, output *bytes.Buffer, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case event := <-ch:
			if output.Len()+len(event.data) > maxClaudePTYOutput {
				return errors.New("Claude Code PTY output exceeded 1 MiB")
			}
			_, _ = output.Write(event.data)
			if event.err != nil {
				return nil
			}
		case <-timer.C:
			return nil
		}
	}
}

type claudePTYRead struct {
	data []byte
	err  error
}

func readClaudePTY(r io.Reader, ch chan<- claudePTYRead, done <-chan struct{}) {
	buffer := make([]byte, 16<<10)
	for {
		n, err := r.Read(buffer)
		event := claudePTYRead{err: err}
		if n > 0 {
			event.data = append([]byte(nil), buffer[:n]...)
		}
		select {
		case ch <- event:
		case <-done:
			return
		}
		if err != nil {
			return
		}
	}
}

func claudeRespondToKnownPrompts(w io.Writer, normalized string, triggered map[string]bool) {
	if !triggered["showplanusagelimits"] && strings.Contains(normalized, "showplanusagelimits") {
		_, _ = io.WriteString(w, "\r")
		triggered["showplanusagelimits"] = true
		triggered["showplan"] = true
	}
	prompts := []struct {
		needle string
		keys   string
	}{
		{"doyoutrustthefilesinthisfolder", "y\r"},
		{"quicksafetycheck", "\r"},
		{"yesitrustthisfolder", "\r"},
		{"readytocodehere", "\r"},
		{"pressentertocontinue", "\r"},
		{"showplan", "\r"},
	}
	for _, prompt := range prompts {
		if !triggered[prompt.needle] && strings.Contains(normalized, prompt.needle) {
			_, _ = io.WriteString(w, prompt.keys)
			triggered[prompt.needle] = true
		}
	}
}

func claudeUsageOutputComplete(raw string) bool {
	clean := stripClaudeTerminalControls(raw)
	compact := compactClaudeText(clean)
	if strings.Contains(compact, "currentlyusingyoursubscription") && strings.Contains(compact, "claudecodeusage") {
		return true
	}
	_, err := parseClaudeUsage([]byte(raw), time.Now())
	return err == nil
}

func claudeUsageOutputTerminalError(normalized string) bool {
	return strings.Contains(normalized, "failedtoloadusagedata") ||
		strings.Contains(normalized, "notloggedin") ||
		strings.Contains(normalized, "authenticationerror") ||
		strings.Contains(normalized, "tokenexpired")
}

func prepareClaudeProbeState() (directory, sessionID string, err error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", "", fmt.Errorf("locate user cache directory: %w", err)
	}
	root := filepath.Join(cacheDir, "quotatop")
	if err := ensurePrivateDirectory(root); err != nil {
		return "", "", err
	}
	directory = filepath.Join(root, "claude-probe")
	if err := ensurePrivateDirectory(directory); err != nil {
		return "", "", err
	}

	idPath := filepath.Join(directory, ".session-id")
	if existing, readErr := os.ReadFile(idPath); readErr == nil {
		value := strings.TrimSpace(string(existing))
		if validClaudeSessionID(value) {
			return directory, value, nil
		}
	}
	sessionID, err = newClaudeSessionID()
	if err != nil {
		return "", "", fmt.Errorf("generate Claude probe session ID: %w", err)
	}
	if err := os.WriteFile(idPath, []byte(sessionID+"\n"), 0o600); err != nil {
		return "", "", fmt.Errorf("store Claude probe session ID: %w", err)
	}
	if err := os.Chmod(idPath, 0o600); err != nil {
		return "", "", fmt.Errorf("secure Claude probe session ID: %w", err)
	}
	return directory, sessionID, nil
}

func ensurePrivateDirectory(directory string) error {
	if info, err := os.Lstat(directory); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("Claude probe path is not a regular directory: %s", directory)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("Claude probe directory grants group or other access: %s", directory)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect Claude probe directory: %w", err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create Claude probe directory: %w", err)
	}
	return os.Chmod(directory, 0o700)
}

func newClaudeSessionID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		value[0:4], value[4:6], value[6:8], value[8:10], value[10:16]), nil
}

func validClaudeSessionID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index, r := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if r != '-' {
				return false
			}
			continue
		}
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func claudeProbeEnvironment(environment []string, directory string) []string {
	result := make([]string, 0, len(environment)+3)
	for _, entry := range environment {
		key, _, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if strings.HasPrefix(key, "ANTHROPIC_") || containsAny(key,
			"CLAUDE_CODE_USE_BEDROCK",
			"CLAUDE_CODE_USE_VERTEX",
			"CLAUDE_CODE_USE_FOUNDRY",
			"CLAUDE_CODE_USE_ANTHROPIC_AWS") {
			continue
		}
		if key == "DISABLE_AUTOUPDATER" || key == "PWD" {
			continue
		}
		result = append(result, entry)
	}
	result = append(result, "DISABLE_AUTOUPDATER=1")
	if directory != "" {
		result = append(result, "PWD="+directory)
	}
	return result
}

func cleanupClaudeProbeTranscript(sessionID string) {
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return
		}
		root = filepath.Join(home, ".claude")
	}
	matches, err := filepath.Glob(filepath.Join(root, "projects", "*", sessionID+".jsonl"))
	if err != nil {
		return
	}
	for _, match := range matches {
		_ = os.Remove(match)
	}
}
