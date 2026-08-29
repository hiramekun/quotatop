//go:build !windows

package provider

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestClaudePTYProbeCapturesUsage(t *testing.T) {
	directory := t.TempDir()
	binary := filepath.Join(directory, "claude-stub")
	script := `#!/bin/sh
if [ "$1" = "auth" ]; then
  printf '{"loggedIn":true,"authMethod":"oauth"}\n'
  exit 0
fi
while IFS= read -r line; do
  case "$line" in
    *usage*)
      printf 'Settings: Usage\r\nCurrent session\r\n12%% used\r\nResets 3pm\r\nCurrent week (all models)\r\n40%% used\r\nResets Sep 2 at 11pm\r\n'
      ;;
    *exit*) exit 0 ;;
  esac
done
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(binary, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", directory)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(directory, "claude-config"))

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	raw, err := (&claudePTYProbe{binary: binary}).Probe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := parseClaudeUsage(raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Windows) != 2 || snapshot.Windows[0].Used != 12 || snapshot.Windows[1].Used != 40 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

func TestClaudeCLIAuthenticatedParsesSignedOutStatusWithNonzeroExit(t *testing.T) {
	directory := t.TempDir()
	binary := filepath.Join(directory, "claude-stub")
	script := `#!/bin/sh
printf '{"loggedIn":false,"authMethod":"none","email":"secret@example.com"}\n'
exit 1
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	loggedIn, err := claudeCLIAuthenticated(context.Background(), binary, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if loggedIn {
		t.Fatal("reported signed in")
	}
}

func TestClaudeProbeEnvironmentUsesSubscriptionAuth(t *testing.T) {
	environment := claudeProbeEnvironment([]string{
		"PATH=/usr/bin",
		"ANTHROPIC_API_KEY=secret",
		"ANTHROPIC_BASE_URL=https://example.invalid",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CONFIG_DIR=/private/config",
		"DISABLE_AUTOUPDATER=0",
	}, "/private/probe")
	for _, forbidden := range []string{
		"ANTHROPIC_API_KEY=secret",
		"ANTHROPIC_BASE_URL=https://example.invalid",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"DISABLE_AUTOUPDATER=0",
	} {
		if slices.Contains(environment, forbidden) {
			t.Fatalf("environment retained %q: %#v", forbidden, environment)
		}
	}
	for _, wanted := range []string{
		"PATH=/usr/bin",
		"CLAUDE_CONFIG_DIR=/private/config",
		"DISABLE_AUTOUPDATER=1",
		"PWD=/private/probe",
	} {
		if !slices.Contains(environment, wanted) {
			t.Fatalf("environment missing %q: %#v", wanted, environment)
		}
	}
}

func TestCleanupClaudeProbeTranscriptRemovesOnlyOwnedSession(t *testing.T) {
	config := t.TempDir()
	project := filepath.Join(config, "projects", "probe")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionID, err := newClaudeSessionID()
	if err != nil {
		t.Fatal(err)
	}
	owned := filepath.Join(project, sessionID+".jsonl")
	other := filepath.Join(project, "other.jsonl")
	for _, path := range []string{owned, other} {
		if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)

	cleanupClaudeProbeTranscript(sessionID)
	if _, err := os.Stat(owned); !os.IsNotExist(err) {
		t.Fatalf("owned transcript still exists: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("unrelated transcript changed: %v", err)
	}
}

func TestClaudeSessionID(t *testing.T) {
	value, err := newClaudeSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if !validClaudeSessionID(value) {
		t.Fatalf("invalid session ID %q", value)
	}
}
