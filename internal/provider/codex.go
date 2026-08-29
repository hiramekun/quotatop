package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"sync"
	"time"

	"github.com/hiramekun/quotatop/internal/quota"
)

const maxRPCMessageSize = 4 << 20

// Codex obtains rate limits through the Codex CLI app-server. The child CLI
// owns authentication; quotatop never reads the Codex credential store.
type Codex struct {
	binary string

	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lines   chan []byte
	process chan error
	nextID  int64
}

func NewCodex(binary string) *Codex {
	if binary == "" {
		binary = "codex"
	}
	return &Codex{binary: binary, nextID: 1}
}

func (c *Codex) Fetch(ctx context.Context) quota.Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	snapshot := quota.Snapshot{Provider: "Codex", Source: "codex app-server"}
	if err := c.ensureStarted(ctx); err != nil {
		snapshot.Error = err.Error()
		return snapshot
	}

	id := c.nextID
	c.nextID++
	if err := c.writeRequest(id, "account/rateLimits/read", nil); err != nil {
		c.resetLocked()
		snapshot.Error = fmt.Sprintf("request rate limits: %v", err)
		return snapshot
	}

	result, err := c.await(ctx, id)
	if err != nil {
		c.resetLocked()
		snapshot.Error = fmt.Sprintf("read rate limits: %v", err)
		return snapshot
	}

	snapshot, err = parseCodexRateLimits(result, time.Now())
	if err != nil {
		snapshot = quota.Snapshot{
			Provider: "Codex",
			Source:   "codex app-server",
			Error:    fmt.Sprintf("decode rate limits: %v", err),
		}
	}
	return snapshot
}

func (c *Codex) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked()
}

func (c *Codex) ensureStarted(ctx context.Context) error {
	if c.cmd != nil {
		return nil
	}

	cmd := exec.Command(c.binary, "app-server", "--stdio")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("open stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("open stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", c.binary, err)
	}

	c.cmd = cmd
	c.stdin = stdin
	c.lines = make(chan []byte, 16)
	process := make(chan error, 1)
	c.process = process

	go scanLines(stdout, c.lines)
	go func() {
		_, _ = io.Copy(io.Discard, stderr)
	}()
	go func(done chan<- error) {
		done <- cmd.Wait()
	}(process)

	id := c.nextID
	c.nextID++
	params := map[string]any{
		"clientInfo": map[string]string{
			"name":    "quotatop",
			"version": "0.3.0",
		},
		"capabilities": map[string]bool{"experimentalApi": true},
	}
	if err := c.writeRequest(id, "initialize", params); err != nil {
		c.resetLocked()
		return fmt.Errorf("initialize app-server: %w", err)
	}
	if _, err := c.await(ctx, id); err != nil {
		c.resetLocked()
		return fmt.Errorf("initialize app-server: %w", err)
	}
	return nil
}

func scanLines(r io.Reader, out chan<- []byte) {
	defer close(out)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxRPCMessageSize)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		out <- line
	}
}

func (c *Codex) writeRequest(id int64, method string, params any) error {
	req := struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{ID: id, Method: method, Params: params}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = c.stdin.Write(b)
	return err
}

type rpcEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Codex) await(ctx context.Context, expectedID int64) (json.RawMessage, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-c.process:
			if err == nil {
				err = errors.New("app-server exited")
			}
			return nil, err
		case line, ok := <-c.lines:
			if !ok {
				return nil, errors.New("app-server closed stdout")
			}
			var msg rpcEnvelope
			if err := json.Unmarshal(line, &msg); err != nil {
				continue
			}
			if len(msg.ID) == 0 {
				continue // notification
			}
			var id int64
			if err := json.Unmarshal(msg.ID, &id); err != nil || id != expectedID {
				continue
			}
			if msg.Error != nil {
				return nil, fmt.Errorf("RPC %d: %s", msg.Error.Code, msg.Error.Message)
			}
			return msg.Result, nil
		}
	}
}

func (c *Codex) resetLocked() {
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	c.cmd = nil
	c.stdin = nil
	c.lines = nil
	c.process = nil
}

type codexRateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins *int64  `json:"windowDurationMins"`
	ResetsAt           *int64  `json:"resetsAt"`
}

type codexRateLimit struct {
	LimitID   *string               `json:"limitId"`
	LimitName *string               `json:"limitName"`
	PlanType  *string               `json:"planType"`
	Primary   *codexRateLimitWindow `json:"primary"`
	Secondary *codexRateLimitWindow `json:"secondary"`
}

func parseCodexRateLimits(raw json.RawMessage, now time.Time) (quota.Snapshot, error) {
	var response struct {
		RateLimits          codexRateLimit            `json:"rateLimits"`
		RateLimitsByLimitID map[string]codexRateLimit `json:"rateLimitsByLimitId"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return quota.Snapshot{}, err
	}

	snapshot := quota.Snapshot{
		Provider:  "Codex",
		Source:    "codex app-server",
		UpdatedAt: now,
	}

	limits := response.RateLimitsByLimitID
	if len(limits) == 0 {
		limits = map[string]codexRateLimit{"codex": response.RateLimits}
	}
	keys := make([]string, 0, len(limits))
	for key := range limits {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		limit := limits[key]
		if snapshot.Plan == "" && limit.PlanType != nil {
			snapshot.Plan = *limit.PlanType
		}
		prefix := ""
		if len(limits) > 1 {
			prefix = key + " "
		}
		if limit.LimitName != nil && *limit.LimitName != "" {
			prefix = *limit.LimitName + " "
		}
		if limit.Primary != nil {
			snapshot.Windows = append(snapshot.Windows, codexWindow(prefix, *limit.Primary))
		}
		if limit.Secondary != nil {
			snapshot.Windows = append(snapshot.Windows, codexWindow(prefix, *limit.Secondary))
		}
	}
	if len(snapshot.Windows) == 0 {
		return snapshot, errors.New("the active Codex login did not return subscription rate limits")
	}
	return snapshot, nil
}

func codexWindow(prefix string, window codexRateLimitWindow) quota.Window {
	w := quota.Window{Used: window.UsedPercent}
	if window.WindowDurationMins != nil {
		w.DurationMins = *window.WindowDurationMins
		w.Duration = time.Duration(*window.WindowDurationMins) * time.Minute
		w.Name = prefix + durationLabel(w.Duration)
	}
	if window.ResetsAt != nil {
		w.ResetsAt = time.Unix(*window.ResetsAt, 0)
	}
	return w
}

func durationLabel(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", int64(d/(24*time.Hour)))
	}
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int64(d/time.Hour))
	}
	return fmt.Sprintf("%dm", int64(d/time.Minute))
}
