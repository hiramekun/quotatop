package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseClaudeUsage(t *testing.T) {
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.August, 29, 10, 0, 0, 0, location)
	raw := []byte("\x1b[2JSettings: Usage\r\n" +
		"Current session\r\n████ 12% used\r\nResets 3:30pm (Asia/Tokyo)\r\n" +
		"Current week (all models)\r\n████████ 40% used\r\nResets Sep 2 at 11pm (Asia/Tokyo)\r\n" +
		"Current week (Fable)\r\n██ 70% left\r\nResets Sep 2 at 11pm (Asia/Tokyo)\r\n" +
		"Account: secret@example.com\r\nOrganization: secret-org")

	snapshot, err := parseClaudeUsage(raw, now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Source != "Claude Code /usage PTY" || !snapshot.UpdatedAt.Equal(now) {
		t.Fatalf("snapshot metadata = %#v", snapshot)
	}
	if len(snapshot.Windows) != 3 {
		t.Fatalf("windows = %#v", snapshot.Windows)
	}
	wants := []struct {
		name string
		used float64
	}{
		{"5h", 12},
		{"7d", 40},
		{"7d Fable", 30},
	}
	for index, want := range wants {
		window := snapshot.Windows[index]
		if window.Name != want.name || window.Used != want.used {
			t.Fatalf("window %d = %#v, want name=%q used=%v", index, window, want.name, want.used)
		}
		if window.ResetsAt.IsZero() {
			t.Fatalf("window %d reset was not parsed", index)
		}
	}
	if got := snapshot.Windows[0].ResetsAt; got.Hour() != 15 || got.Minute() != 30 {
		t.Fatalf("session reset = %s", got)
	}

	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"secret@example.com", "secret-org"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("snapshot retained identity %q", secret)
		}
	}
}

func TestParseClaudeUsageHandlesRemainingAndRelativeReset(t *testing.T) {
	now := time.Date(2026, time.August, 29, 12, 0, 0, 0, time.UTC)
	snapshot, err := parseClaudeUsage([]byte(`Current session
95% remaining
Resets in 2 hr 16 min`), now)
	if err != nil {
		t.Fatal(err)
	}
	window := snapshot.Windows[0]
	if window.Used != 5 {
		t.Fatalf("used = %v", window.Used)
	}
	if want := now.Add(2*time.Hour + 16*time.Minute); !window.ResetsAt.Equal(want) {
		t.Fatalf("reset = %s, want %s", window.ResetsAt, want)
	}
}

func TestParseClaudeUsageRedactsAuthenticationFailure(t *testing.T) {
	_, err := parseClaudeUsage([]byte("Account: secret@example.com\nauthentication_error: token_expired"), time.Now())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret@example.com") || !strings.Contains(err.Error(), "auth login claude") {
		t.Fatalf("unsafe or unhelpful error: %v", err)
	}
}

func TestClaudeFetchThrottlesSuccessfulProbe(t *testing.T) {
	now := time.Date(2026, time.August, 29, 12, 0, 0, 0, time.UTC)
	probe := &fakeClaudeProbe{output: []byte("Current session\n10% used\nResets 3pm")}
	claude := &Claude{probe: probe, now: func() time.Time { return now }}

	first := claude.Fetch(context.Background())
	second := claude.Fetch(context.Background())
	if first.Error != "" || second.Error != "" || probe.calls != 1 {
		t.Fatalf("first=%#v second=%#v calls=%d", first, second, probe.calls)
	}
	now = now.Add(claudeSuccessProbeInterval)
	_ = claude.Fetch(context.Background())
	if probe.calls != 2 {
		t.Fatalf("calls after interval = %d", probe.calls)
	}
}

func TestClaudeFetchDoesNotExposeProbeError(t *testing.T) {
	probe := &fakeClaudeProbe{err: errors.New("secret@example.com token=secret")}
	claude := &Claude{probe: probe, now: time.Now}
	snapshot := claude.Fetch(context.Background())
	if snapshot.Error != "Claude Code /usage probe failed" {
		t.Fatalf("error = %q", snapshot.Error)
	}
}

type fakeClaudeProbe struct {
	output []byte
	err    error
	calls  int
}

func (p *fakeClaudeProbe) Probe(context.Context) ([]byte, error) {
	p.calls++
	return append([]byte(nil), p.output...), p.err
}
