package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hiramekun/quotatop/internal/quota"
)

func TestRenderMarksOldClaudeSnapshotStale(t *testing.T) {
	now := time.Unix(1700000000, 0)
	renderer := Renderer{Width: 72, Now: func() time.Time { return now }}
	got := renderer.Render([]quota.Snapshot{{
		Provider:  "Claude",
		Source:    "cache",
		UpdatedAt: now.Add(-20 * time.Minute),
		Windows:   []quota.Window{{Name: "5h", Used: 50, ResetsAt: now.Add(time.Hour)}},
	}}, 15*time.Second)
	for _, want := range []string{"CLAUDE", "50.0%", "LEFT 50.0%", "↻ RESET IN 1h", "STALE"} {
		if !strings.Contains(got, want) {
			t.Fatalf("render missing %q:\n%s", want, got)
		}
	}
}

func TestRenderEmphasizesResetUrgency(t *testing.T) {
	now := time.Unix(1700000000, 0)
	renderer := Renderer{Width: 72, Now: func() time.Time { return now }}
	got := renderer.Render([]quota.Snapshot{{
		Provider:  "Codex",
		UpdatedAt: now,
		Windows: []quota.Window{
			{Name: "soon", Used: 75, ResetsAt: now.Add(20 * time.Minute)},
			{Name: "due", Used: 95, ResetsAt: now.Add(-time.Minute)},
			{Name: "unknown", Used: 10},
		},
	}}, 15*time.Second)
	for _, want := range []string{"LEFT 25.0%", "↻ RESET IN 20m", "LEFT 5.0%", "↻ RESET DUE", "↻ RESET UNKNOWN"} {
		if !strings.Contains(got, want) {
			t.Fatalf("render missing %q:\n%s", want, got)
		}
	}
}

func TestRenderRichDashboardStates(t *testing.T) {
	now := time.Unix(1700000000, 0)
	renderer := Renderer{Width: 72, Now: func() time.Time { return now }}
	got := renderer.Render([]quota.Snapshot{{
		Provider:  "Codex",
		Plan:      "plus",
		Source:    "app-server",
		UpdatedAt: now,
		Windows: []quota.Window{
			{Name: "5h", Used: 34, ResetsAt: now.Add(time.Hour)},
			{Name: "7d", Used: 76, ResetsAt: now.Add(24 * time.Hour)},
			{Name: "model", Used: 94, ResetsAt: now.Add(48 * time.Hour)},
		},
	}}, 15*time.Second)

	for _, want := range []string{
		"quotatop", "● LIVE", "CODEX · PLUS", "READY", "WINDOW", "USAGE",
		"34.0%", "OK", "76.0%", "WATCH", "94.0%", "LIMIT", "Ctrl-C quit", "refresh 15s",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("render missing %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if width := visibleWidth(line); width > 72 {
			t.Fatalf("line width = %d, want <= 72: %q", width, line)
		}
	}
}

func TestRenderErrorCardRedactsLayoutOverflow(t *testing.T) {
	renderer := Renderer{Width: 48, Now: func() time.Time { return time.Unix(1700000000, 0) }}
	got := renderer.Render([]quota.Snapshot{{
		Provider: "Claude",
		Error:    strings.Repeat("very long error ", 10),
	}}, 5*time.Second)

	for _, want := range []string{"CLAUDE", "ERROR", "Run quotatop doctor", "quota unavailable", "…"} {
		if !strings.Contains(got, want) {
			t.Fatalf("render missing %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if width := visibleWidth(line); width > 48 {
			t.Fatalf("line width = %d, want <= 48: %q", width, line)
		}
	}
}

func TestRenderColorKeepsFrameWidth(t *testing.T) {
	renderer := Renderer{Color: true, Width: 60, Now: func() time.Time { return time.Unix(1700000000, 0) }}
	got := renderer.Render([]quota.Snapshot{{
		Provider:  "Claude",
		UpdatedAt: time.Unix(1700000000, 0),
		Windows:   []quota.Window{{Name: "5h", Used: 91}},
	}}, 15*time.Second)
	if !regexp.MustCompile(`\x1b\[[0-9;]+m`).MatchString(got) {
		t.Fatal("colored render has no ANSI styles")
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if width := visibleWidth(line); width > 60 {
			t.Fatalf("line width = %d, want <= 60: %q", width, line)
		}
	}
}
