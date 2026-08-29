package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/hiramekun/quotatop/internal/auth"
	"github.com/hiramekun/quotatop/internal/provider"
	"github.com/hiramekun/quotatop/internal/quota"
	"github.com/hiramekun/quotatop/internal/ui"
)

const version = "0.3.0"

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "auth":
			return runAuth(args[1:], stdin, stdout, stderr)
		case "doctor":
			return runDoctor(stdout)
		case "version":
			fmt.Fprintln(stdout, version)
			return 0
		case "help", "-h", "--help":
			printUsage(stdout)
			return 0
		}
	}

	flags := flag.NewFlagSet("quotatop", flag.ContinueOnError)
	flags.SetOutput(stderr)
	interval := flags.Duration("interval", 15*time.Second, "refresh interval")
	once := flags.Bool("once", false, "fetch once and exit")
	jsonOutput := flags.Bool("json", false, "print one JSON snapshot and exit")
	noColor := flags.Bool("no-color", false, "disable ANSI colors")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "unexpected argument: %s\n", flags.Arg(0))
		return 2
	}
	if *interval < time.Second {
		fmt.Fprintln(stderr, "--interval must be at least 1s")
		return 2
	}

	codex := provider.NewCodex("codex")
	defer codex.Close()
	claude := provider.NewClaude("claude")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fetch := func() []quota.Snapshot {
		fetchCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		type indexedSnapshot struct {
			index    int
			snapshot quota.Snapshot
		}
		results := make(chan indexedSnapshot, 2)
		go func() { results <- indexedSnapshot{0, codex.Fetch(fetchCtx)} }()
		go func() { results <- indexedSnapshot{1, claude.Fetch(fetchCtx)} }()
		snapshots := make([]quota.Snapshot, 2)
		for range 2 {
			result := <-results
			snapshots[result.index] = result.snapshot
		}
		return snapshots
	}

	if *once || *jsonOutput {
		snapshots := fetch()
		if *jsonOutput {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(snapshots); err != nil {
				fmt.Fprintf(stderr, "encode output: %v\n", err)
				return 1
			}
			return 0
		}
		renderer := newRenderer(stdout, *noColor)
		fmt.Fprint(stdout, renderer.Render(snapshots, *interval))
		return 0
	}

	renderer := newRenderer(stdout, *noColor)
	isTerminal := terminalWriter(stdout)
	if isTerminal {
		fmt.Fprint(stdout, "\x1b[?1049h\x1b[?25l")
		defer fmt.Fprint(stdout, "\x1b[?25h\x1b[?1049l")
	}
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	for {
		snapshots := fetch()
		if isTerminal {
			fmt.Fprint(stdout, "\x1b[H\x1b[2J")
		}
		fmt.Fprint(stdout, renderer.Render(snapshots, *interval))
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
		}
	}
}

func runAuth(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: quotatop auth <status|login|logout> [codex|claude]")
		return 2
	}

	manager := auth.NewManager(nil)
	switch args[0] {
	case "status":
		flags := flag.NewFlagSet("quotatop auth status", flag.ContinueOnError)
		flags.SetOutput(stderr)
		jsonOutput := flags.Bool("json", false, "print status as JSON")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			fmt.Fprintln(stderr, "usage: quotatop auth status [--json]")
			return 2
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		statuses := manager.Status(ctx)
		if *jsonOutput {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(statuses); err != nil {
				fmt.Fprintf(stderr, "encode auth status: %v\n", err)
				return 1
			}
		} else {
			printAuthStatuses(stdout, statuses)
		}
		for _, status := range statuses {
			if !status.Available || !status.LoggedIn || status.Error != "" {
				return 1
			}
		}
		return 0
	case "login", "logout":
		if len(args) != 2 {
			fmt.Fprintf(stderr, "usage: quotatop auth %s <codex|claude>\n", args[0])
			return 2
		}
		selected, err := auth.ParseProvider(args[1])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		fmt.Fprintf(stdout, "Delegating %s to the official %s CLI; quotatop will not read or store credentials.\n",
			args[0], providerDisplayName(selected))
		streams := auth.Streams{Stdin: stdin, Stdout: stdout, Stderr: stderr}
		if args[0] == "login" {
			err = manager.Login(ctx, selected, streams)
		} else {
			err = manager.Logout(ctx, selected, streams)
		}
		if err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(stderr, "%s failed: %v\n", args[0], err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(stderr, "usage: quotatop auth <status|login|logout> [codex|claude]")
		return 2
	}
}

func printAuthStatuses(w io.Writer, statuses []auth.Status) {
	fmt.Fprintln(w, "PROVIDER  STATUS       METHOD")
	for _, status := range statuses {
		state := "signed out"
		method := "-"
		if !status.Available {
			state = "unavailable"
		} else if status.Error != "" {
			state = "error"
		} else if status.LoggedIn {
			state = "signed in"
		}
		if status.Method != "" && status.Method != "none" {
			method = status.Method
		}
		fmt.Fprintf(w, "%-9s %-12s %s\n", status.Provider, state, method)
	}
}

func providerDisplayName(provider auth.Provider) string {
	if provider == auth.Codex {
		return "Codex"
	}
	return "Claude"
}

func runDoctor(stdout io.Writer) int {
	type result struct {
		name   string
		status string
		ok     bool
	}
	results := make([]result, 0, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	statuses := auth.NewManager(nil).Status(ctx)
	cancel()
	claudeLoggedIn := false
	for _, status := range statuses {
		name := providerDisplayName(status.Provider) + " auth"
		if !status.Available {
			results = append(results, result{name, "CLI not found in PATH", false})
		} else if status.Error != "" {
			results = append(results, result{name, status.Error, false})
		} else if !status.LoggedIn {
			results = append(results, result{name, "not logged in", false})
		} else {
			results = append(results, result{name, status.Method + " (checked by official CLI)", true})
			if status.Provider == auth.Claude {
				claudeLoggedIn = true
			}
		}
	}
	if !claudeLoggedIn {
		results = append(results, result{"Claude quota", "probe skipped until Claude Code subscription login succeeds", false})
	} else {
		quotaCtx, quotaCancel := context.WithTimeout(context.Background(), 25*time.Second)
		snapshot := provider.NewClaude("claude").Fetch(quotaCtx)
		quotaCancel()
		if snapshot.Error != "" {
			results = append(results, result{"Claude quota", snapshot.Error, false})
		} else {
			results = append(results, result{
				"Claude quota",
				fmt.Sprintf("%d window(s) available via official CLI /usage PTY", len(snapshot.Windows)),
				true,
			})
		}
	}

	ok := true
	for _, item := range results {
		mark := "OK"
		if !item.ok {
			mark = "--"
			ok = false
		}
		fmt.Fprintf(stdout, "%-2s  %-13s %s\n", mark, item.name, item.status)
	}
	fmt.Fprintln(stdout, "\nquotatop never reads either provider's credential file or macOS Keychain.")
	if ok {
		return 0
	}
	return 1
}

func newRenderer(w io.Writer, noColor bool) ui.Renderer {
	width := 72
	if value, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && value > 0 {
		width = value
	}
	color := terminalWriter(w) && !noColor && os.Getenv("NO_COLOR") == ""
	return ui.Renderer{Color: color, Width: width}
}

func terminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `quotatop - watch Codex and Claude quota in one terminal

Usage:
  quotatop [--interval 15s] [--once] [--json] [--no-color]
  quotatop auth status [--json]
  quotatop auth login <codex|claude>
  quotatop auth logout <codex|claude>
  quotatop doctor
  quotatop version

Claude quota:
  quotatop launches the official Claude Code CLI in an isolated PTY and reads
  its built-in /usage panel. No settings.json change is required.
`)
}
