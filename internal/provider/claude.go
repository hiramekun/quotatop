package provider

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hiramekun/quotatop/internal/quota"
)

const (
	claudeSuccessProbeInterval = 5 * time.Minute
	claudeFailureProbeInterval = time.Minute
)

var (
	ErrClaudeNotInstalled   = errors.New("Claude Code CLI is not installed or not in PATH")
	ErrClaudeNotSignedIn    = errors.New("Claude Code is not signed in")
	ErrClaudePTYUnsupported = errors.New("Claude Code PTY probing is not supported on this platform")

	claudeANSIControlRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	claudeANSIOSCRE     = regexp.MustCompile("\\x1b\\][^\\x07\\x1b]*(?:\\x07|\\x1b\\\\)")
	claudeUsageLabelRE  = regexp.MustCompile(`(?i)current[ \t]+session|current[ \t]+week[ \t]*\(([^)\r\n]+)\)`)
	claudePercentRE     = regexp.MustCompile(`(?i)([0-9]{1,3}(?:\.[0-9]+)?)[ \t]*%[ \t]*(used|spent|consumed|left|remaining|available)?`)
	claudeResetRE       = regexp.MustCompile(`(?i)\bresets?\b[^\r\n]*`)
	claudeResetZoneRE   = regexp.MustCompile(`\(([^()]*)\)[ \t]*$`)
	claudeDurationRE    = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)[ \t]*(days?|d|hours?|hrs?|hr|h|minutes?|mins?|min|m)\b`)
)

type claudeUsageProbe interface {
	Probe(context.Context) ([]byte, error)
}

// Claude fetches subscription quota by driving the official Claude Code CLI in
// a PTY and parsing its built-in /usage panel. It never reads credentials,
// Keychain entries, browser cookies, or Claude's credential files.
type Claude struct {
	probe claudeUsageProbe
	now   func() time.Time

	mu        sync.Mutex
	nextProbe time.Time
	last      quota.Snapshot
}

func NewClaude(binary string) *Claude {
	if binary == "" {
		binary = "claude"
	}
	return &Claude{
		probe: newClaudePTYProbe(binary),
		now:   time.Now,
	}
}

func (c *Claude) Fetch(ctx context.Context) quota.Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	if !c.nextProbe.IsZero() && now.Before(c.nextProbe) {
		return cloneSnapshot(c.last)
	}

	raw, err := c.probe.Probe(ctx)
	if err != nil {
		c.last = quota.Snapshot{
			Provider: "Claude",
			Source:   "Claude Code /usage PTY",
			Error:    claudeProbeError(err),
		}
		c.nextProbe = now.Add(claudeFailureProbeInterval)
		return c.last
	}

	snapshot, err := parseClaudeUsage(raw, now)
	if err != nil {
		c.last = quota.Snapshot{
			Provider: "Claude",
			Source:   "Claude Code /usage PTY",
			Error:    err.Error(),
		}
		c.nextProbe = now.Add(claudeFailureProbeInterval)
		return c.last
	}

	c.last = snapshot
	c.nextProbe = now.Add(claudeSuccessProbeInterval)
	return cloneSnapshot(c.last)
}

func cloneSnapshot(snapshot quota.Snapshot) quota.Snapshot {
	if snapshot.Windows != nil {
		snapshot.Windows = append([]quota.Window(nil), snapshot.Windows...)
	}
	return snapshot
}

func claudeProbeError(err error) string {
	switch {
	case errors.Is(err, ErrClaudeNotInstalled):
		return "Claude Code CLI not found in PATH"
	case errors.Is(err, ErrClaudeNotSignedIn):
		return "Claude Code is not signed in with a subscription; run `quotatop auth login claude`"
	case errors.Is(err, ErrClaudePTYUnsupported):
		return err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "Claude Code /usage probe timed out; run `/usage` manually to verify it loads"
	case errors.Is(err, context.Canceled):
		return "Claude Code /usage probe canceled"
	default:
		return "Claude Code /usage probe failed"
	}
}

func parseClaudeUsage(raw []byte, now time.Time) (quota.Snapshot, error) {
	clean := stripClaudeTerminalControls(string(raw))
	lower := strings.ToLower(clean)
	compact := compactClaudeText(lower)

	switch {
	case containsAny(lower,
		"authentication_error",
		"token_expired",
		"token has expired",
		"oauth account information not found",
		"not authenticated",
		"not logged in",
		"run /login",
		"invalid api key",
		"unauthorized"):
		return quota.Snapshot{}, errors.New("Claude Code is not signed in with a subscription; run `quotatop auth login claude`")
	case strings.Contains(compact, "failedtoloadusagedata") && containsAny(lower, "rate_limit_error", "rate limited"):
		return quota.Snapshot{}, errors.New("Claude Code /usage is temporarily rate limited; retry later")
	case strings.Contains(compact, "failedtoloadusagedata"):
		return quota.Snapshot{}, errors.New("Claude Code could not load /usage; open Claude Code and retry `/usage`")
	}

	matches := claudeUsageLabelRE.FindAllStringSubmatchIndex(clean, -1)
	windowsByName := make(map[string]quota.Window)
	order := make([]string, 0, len(matches))
	for i, match := range matches {
		segmentEnd := len(clean)
		if i+1 < len(matches) {
			segmentEnd = matches[i+1][0]
		}
		if segmentEnd-match[0] > 4096 {
			segmentEnd = match[0] + 4096
		}
		segment := clean[match[0]:segmentEnd]
		used, ok := claudeUsedPercent(segment)
		if !ok {
			continue
		}

		label := clean[match[0]:match[1]]
		name, duration := claudeWindowName(label)
		if name == "" {
			continue
		}
		window := quota.Window{
			Name:     name,
			Used:     used,
			Duration: duration,
		}
		if reset := claudeResetRE.FindString(segment); reset != "" {
			window.ResetsAt = parseClaudeReset(reset, now)
		}
		if _, exists := windowsByName[name]; !exists {
			order = append(order, name)
		}
		// PTY output contains redraw fragments. Prefer the last complete copy.
		windowsByName[name] = window
	}

	if len(windowsByName) == 0 {
		switch {
		case strings.Contains(compact, "currentlyusingyoursubscription") && strings.Contains(compact, "claudecodeusage"):
			return quota.Snapshot{}, errors.New("Claude Code /usage did not expose numeric subscription limits for this account")
		case strings.Contains(compact, "loadingusage"):
			return quota.Snapshot{}, errors.New("Claude Code /usage did not finish loading before the probe timeout")
		case strings.Contains(lower, "do you trust the files in this folder?"):
			return quota.Snapshot{}, errors.New("Claude Code folder trust blocked the dedicated probe; run `claude` once and complete its safety prompt")
		default:
			return quota.Snapshot{}, errors.New("could not parse Claude Code /usage; run `/usage` manually and verify quota bars are present")
		}
	}

	windows := make([]quota.Window, 0, len(order))
	for _, name := range order {
		windows = append(windows, windowsByName[name])
	}
	return quota.Snapshot{
		Provider:  "Claude",
		Source:    "Claude Code /usage PTY",
		UpdatedAt: now,
		Windows:   windows,
	}, nil
}

func claudeUsedPercent(segment string) (float64, bool) {
	matches := claudePercentRE.FindAllStringSubmatchIndex(segment, -1)
	for _, match := range matches {
		raw := segment[match[2]:match[3]]
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || value < 0 || value > 100 {
			continue
		}

		keyword := ""
		if match[4] >= 0 {
			keyword = strings.ToLower(segment[match[4]:match[5]])
		}
		if keyword == "" {
			start := max(0, match[0]-48)
			end := min(len(segment), match[1]+48)
			context := strings.ToLower(segment[start:end])
			switch {
			case containsAny(context, "used", "spent", "consumed"):
				keyword = "used"
			case containsAny(context, "left", "remaining", "available"):
				keyword = "remaining"
			default:
				continue
			}
		}

		if keyword == "left" || keyword == "remaining" || keyword == "available" {
			value = 100 - value
		}
		return math.Max(0, math.Min(100, value)), true
	}
	return 0, false
}

func claudeWindowName(label string) (string, time.Duration) {
	lower := strings.ToLower(label)
	if strings.Contains(lower, "current session") {
		return "5h", 5 * time.Hour
	}
	open := strings.Index(label, "(")
	close := strings.LastIndex(label, ")")
	if open < 0 || close <= open {
		return "", 0
	}
	model := strings.TrimSpace(label[open+1 : close])
	normalized := compactClaudeText(strings.ToLower(model))
	if normalized == "allmodels" {
		return "7d", 7 * 24 * time.Hour
	}
	model = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(model, " only"), " Only"))
	if model == "" {
		return "", 0
	}
	return "7d " + model, 7 * 24 * time.Hour
}

func parseClaudeReset(reset string, now time.Time) time.Time {
	value := strings.TrimSpace(claudeResetRE.ReplaceAllStringFunc(reset, func(match string) string {
		parts := strings.Fields(match)
		if len(parts) <= 1 {
			return ""
		}
		return strings.Join(parts[1:], " ")
	}))
	value = strings.Trim(value, " │┆┊")
	if value == "" {
		return time.Time{}
	}

	location := now.Location()
	if zone := claudeResetZoneRE.FindStringSubmatch(value); len(zone) == 2 {
		if loaded, err := time.LoadLocation(strings.TrimSpace(zone[1])); err == nil {
			location = loaded
		}
		value = strings.TrimSpace(claudeResetZoneRE.ReplaceAllString(value, ""))
	}
	localNow := now.In(location)

	if strings.HasPrefix(strings.ToLower(value), "in ") {
		var duration time.Duration
		for _, match := range claudeDurationRE.FindAllStringSubmatch(value, -1) {
			amount, err := strconv.ParseFloat(match[1], 64)
			if err != nil {
				continue
			}
			switch strings.ToLower(match[2]) {
			case "d", "day", "days":
				duration += time.Duration(amount * float64(24*time.Hour))
			case "h", "hr", "hrs", "hour", "hours":
				duration += time.Duration(amount * float64(time.Hour))
			default:
				duration += time.Duration(amount * float64(time.Minute))
			}
		}
		if duration > 0 {
			return now.Add(duration)
		}
	}

	value = strings.TrimSpace(strings.TrimSuffix(value, ")"))
	if strings.HasPrefix(strings.ToLower(value), "tomorrow") {
		timeText := strings.TrimSpace(value[len("tomorrow"):])
		timeText = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(timeText), "at "))
		if hour, minute, ok := parseClaudeClock(timeText); ok {
			tomorrow := localNow.AddDate(0, 0, 1)
			return time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), hour, minute, 0, 0, location)
		}
	}

	dateTimeLayouts := []string{
		"Jan 2 at 3:04pm", "Jan 2 at 3pm", "Jan 2, 3:04pm", "Jan 2, 3pm",
		"January 2 at 3:04pm", "January 2 at 3pm", "January 2, 3:04pm", "January 2, 3pm",
		"Jan 2 at 3:04PM", "Jan 2 at 3PM", "Jan 2, 3:04PM", "Jan 2, 3PM",
		"Jan 2, 2006 at 3:04pm", "Jan 2, 2006 at 3pm", "Jan 2, 2006, 3:04pm", "Jan 2, 2006, 3pm",
	}
	for _, layout := range dateTimeLayouts {
		parsed, err := time.ParseInLocation(layout, value, location)
		if err != nil {
			continue
		}
		year := parsed.Year()
		if year == 0 {
			year = localNow.Year()
		}
		candidate := time.Date(year, parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), 0, 0, location)
		if candidate.Before(localNow.Add(-time.Minute)) && parsed.Year() == 0 {
			candidate = candidate.AddDate(1, 0, 0)
		}
		return candidate
	}

	if hour, minute, ok := parseClaudeClock(value); ok {
		candidate := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), hour, minute, 0, 0, location)
		if candidate.Before(localNow.Add(-time.Minute)) {
			candidate = candidate.AddDate(0, 0, 1)
		}
		return candidate
	}

	for _, layout := range []string{"Jan 2", "January 2"} {
		parsed, err := time.ParseInLocation(layout, value, location)
		if err != nil {
			continue
		}
		candidate := time.Date(localNow.Year(), parsed.Month(), parsed.Day(), 0, 0, 0, 0, location)
		if candidate.Before(localNow.Add(-time.Minute)) {
			candidate = candidate.AddDate(1, 0, 0)
		}
		return candidate
	}

	return time.Time{}
}

func parseClaudeClock(value string) (hour, minute int, ok bool) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"3:04pm", "3pm", "3:04PM", "3PM"} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.Hour(), parsed.Minute(), true
		}
	}
	return 0, 0, false
}

func stripClaudeTerminalControls(text string) string {
	text = claudeANSIOSCRE.ReplaceAllString(text, "")
	text = claudeANSIControlRE.ReplaceAllString(text, "")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, text)
}

func compactClaudeText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '%' {
			return unicode.ToLower(r)
		}
		return -1
	}, text)
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}
