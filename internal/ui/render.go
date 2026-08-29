package ui

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hiramekun/quotatop/internal/quota"
)

const (
	minWidth = 48
	maxWidth = 110
)

type Renderer struct {
	Color bool
	Width int
	Now   func() time.Time
}

func (r Renderer) Render(snapshots []quota.Snapshot, interval time.Duration) string {
	r = r.normalized()
	now := r.Now()

	var out strings.Builder
	out.WriteString(r.dashboardHeader(now))
	for _, snapshot := range snapshots {
		out.WriteByte('\n')
		out.WriteString(r.snapshot(snapshot, now))
	}
	out.WriteByte('\n')
	out.WriteString(r.dashboardFooter(interval))
	return out.String()
}

func (r Renderer) normalized() Renderer {
	if r.Width < minWidth {
		r.Width = minWidth
	}
	if r.Width > maxWidth {
		r.Width = maxWidth
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	return r
}

func (r Renderer) dashboardHeader(now time.Time) string {
	var out strings.Builder
	left := " quotatop "
	right := " ● LIVE "
	middle := max(1, r.Width-runeLen(left)-runeLen(right)-4)
	fmt.Fprintf(&out, "%s%s%s%s%s\n",
		r.dim("┏━"), r.brand(left), r.dim(strings.Repeat("━", middle)), r.green(right), r.dim("━┓"))
	out.WriteString(r.frameLine("┃", " Codex + Claude subscription quota", now.Format("15:04:05"), "┃"))
	out.WriteByte('\n')
	out.WriteString(r.dim("┗" + strings.Repeat("━", r.Width-2) + "┛"))
	out.WriteByte('\n')
	return out.String()
}

func (r Renderer) dashboardFooter(interval time.Duration) string {
	left := " Ctrl-C quit"
	right := "refresh " + interval.String() + " "
	return r.dim(r.frameLine("╰", left, right, "╯")) + "\n"
}

func (r Renderer) snapshot(snapshot quota.Snapshot, now time.Time) string {
	var out strings.Builder
	status := "READY"
	statusColor := r.green
	if snapshot.Error != "" {
		status = "ERROR"
		statusColor = r.red
	} else if len(snapshot.Windows) == 0 {
		status = "NO DATA"
		statusColor = r.yellow
	}

	title := " " + strings.ToUpper(snapshot.Provider)
	if snapshot.Plan != "" {
		title += " · " + strings.ToUpper(snapshot.Plan)
	}
	title += " "
	right := " " + status + " "
	middle := max(1, r.Width-runeLen(title)-runeLen(right)-4)
	fmt.Fprintf(&out, "%s%s%s%s%s\n",
		r.dim("┌─"), r.providerColor(snapshot.Provider, title), r.dim(strings.Repeat("─", middle)), statusColor(right), r.dim("─┐"))

	if snapshot.Error != "" {
		out.WriteString(r.contentLine(r.red("! ") + r.fit(snapshot.Error, r.Width-6)))
		out.WriteByte('\n')
		out.WriteString(r.contentLine(r.dim("Run quotatop doctor for diagnostics")))
		out.WriteByte('\n')
		out.WriteString(r.cardFooter("quota unavailable"))
		return out.String()
	}
	if len(snapshot.Windows) == 0 {
		out.WriteString(r.contentLine(r.dim("No numeric quota windows are available")))
		out.WriteByte('\n')
		out.WriteString(r.cardFooter("quota unavailable"))
		return out.String()
	}

	barWidth := max(10, r.Width-35)
	header := fmt.Sprintf(" %-10s %-*s %6s  %-5s", "WINDOW", barWidth, "USAGE", "USED", "STATE")
	out.WriteString(r.contentLine(r.dim(header)))
	out.WriteByte('\n')

	for i, window := range snapshot.Windows {
		if i > 0 {
			out.WriteString(r.contentLine(r.dim(" " + strings.Repeat("·", r.Width-4))))
			out.WriteByte('\n')
		}
		label := r.fit(window.Label(), 10)
		state, stateColor := r.usageState(window.Used)
		row := " " + padRight(label, 10) + " " + r.bar(window.Used, barWidth) +
			fmt.Sprintf(" %6.1f%%  ", window.Used) + stateColor(padRight(state, 5))
		out.WriteString(r.contentLine(row))
		out.WriteByte('\n')

		remaining := math.Max(0, 100-math.Max(0, math.Min(100, window.Used)))
		left := stateColor(fmt.Sprintf("LEFT %.1f%%", remaining))
		reset := r.resetIndicator(window.ResetsAt, now)
		detail := "            " + left + r.dim("  ·  ") + reset
		out.WriteString(r.contentLine(detail))
		out.WriteByte('\n')
	}

	age := now.Sub(snapshot.UpdatedAt)
	if age < 0 {
		age = 0
	}
	freshness := "observed " + shortDuration(age) + " ago"
	if snapshot.Provider == "Claude" && age > 15*time.Minute {
		freshness = "STALE · " + freshness
	}
	footer := freshness
	if snapshot.Source != "" {
		footer += " · " + snapshot.Source
	}
	out.WriteString(r.cardFooter(footer))
	return out.String()
}

func (r Renderer) cardFooter(text string) string {
	available := r.Width - 5
	label := " " + r.fit(text, available) + " "
	fill := max(1, r.Width-runeLen(label)-3)
	return r.dim("└─"+label+strings.Repeat("─", fill)+"┘") + "\n"
}

func (r Renderer) contentLine(content string) string {
	visible := visibleWidth(content)
	available := r.Width - 2
	if visible > available {
		content = r.fit(stripANSI(content), available)
		visible = visibleWidth(content)
	}
	return r.dim("│") + content + strings.Repeat(" ", available-visible) + r.dim("│")
}

func (r Renderer) frameLine(left, leftText, rightText, right string) string {
	available := r.Width - runeLen(left) - runeLen(right)
	rightWidth := runeLen(rightText)
	leftText = r.fit(leftText, max(0, available-rightWidth))
	gap := max(0, available-runeLen(leftText)-rightWidth)
	return left + leftText + strings.Repeat(" ", gap) + rightText + right
}

func (r Renderer) bar(used float64, width int) string {
	clamped := math.Max(0, math.Min(100, used))
	filled := int(math.Round(clamped / 100 * float64(width)))
	active := strings.Repeat("█", filled)
	empty := strings.Repeat("░", width-filled)
	switch {
	case used >= 90:
		return r.red(active) + r.dim(empty)
	case used >= 70:
		return r.yellow(active) + r.dim(empty)
	default:
		return r.green(active) + r.dim(empty)
	}
}

func (r Renderer) usageState(used float64) (string, func(string) string) {
	switch {
	case used >= 90:
		return "LIMIT", r.red
	case used >= 70:
		return "WATCH", r.yellow
	default:
		return "OK", r.green
	}
}

func (r Renderer) resetIndicator(reset, now time.Time) string {
	if reset.IsZero() {
		return r.yellow("↻ RESET UNKNOWN")
	}
	remaining := reset.Sub(now)
	if remaining <= 0 {
		return r.red("↻ RESET DUE")
	}
	label := "↻ RESET IN " + shortDuration(remaining)
	if remaining <= 30*time.Minute {
		return r.yellow(label)
	}
	return r.cyan(label)
}

func shortDuration(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	d = d.Round(time.Minute)
	days := d / (24 * time.Hour)
	d -= days * 24 * time.Hour
	hours := d / time.Hour
	d -= hours * time.Hour
	minutes := d / time.Minute
	parts := make([]string, 0, 2)
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 && len(parts) < 2 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 && len(parts) < 2 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	if len(parts) == 0 {
		return "<1m"
	}
	return strings.Join(parts, " ")
}

func (r Renderer) fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if runeLen(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	runes := []rune(s)
	return string(runes[:width-1]) + "…"
}

func padRight(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-runeLen(s)))
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func visibleWidth(s string) int { return runeLen(stripANSI(s)) }

func stripANSI(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) {
				c := s[i]
				i++
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func (r Renderer) providerColor(provider, s string) string {
	if strings.EqualFold(provider, "Claude") {
		return r.magenta(s)
	}
	return r.cyan(s)
}

func (r Renderer) style(code, s string) string {
	if !r.Color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (r Renderer) brand(s string) string   { return r.style("1;97;44", s) }
func (r Renderer) dim(s string) string     { return r.style("2", s) }
func (r Renderer) green(s string) string   { return r.style("1;32", s) }
func (r Renderer) yellow(s string) string  { return r.style("1;33", s) }
func (r Renderer) red(s string) string     { return r.style("1;31", s) }
func (r Renderer) cyan(s string) string    { return r.style("1;36", s) }
func (r Renderer) magenta(s string) string { return r.style("1;35", s) }
