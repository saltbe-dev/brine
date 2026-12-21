package chat

import (
	"regexp"
	"strings"
	"time"
)

// Usage limits. Claude Code says so in its output (parse.go); the other CLIs
// only in the text of their error, which is matched here.

var limitText = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`hit your .{0,24}limit`, // Claude Code, Codex
	`\busage limit\b`,
	`exhausted your .{0,24}quota`, // Gemini CLI
	`exceeded your current quota`,
	`quota exceeded`, // Codex with an API key
	`RESOURCE_EXHAUSTED`,
	`insufficient_quota`,
	`credit balance is too low`,                             // Claude Code with an API key
	`exceed your (?:account's |organization's )?rate limit`, // the same, after its retries
	`Request rejected \(429\)`,
}, "|"))

// Codex: "try again at 7:20 PM", or "at Dec 25th, 2026 7:20 PM" on another day.
var resetText = regexp.MustCompile(`try again at (?:([A-Z][a-z]{2} \d{1,2})(?:st|nd|rd|th), (\d{4}) )?(\d{1,2}:\d{2} [AP]M)`)

// resetIn reads when the limit ends from a CLI's error (unix ms, 0 when it
// does not say). The CLI writes it in its container's time zone, which is UTC.
func resetIn(msg string, now time.Time) int64 {
	m := resetText.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	now = now.UTC()
	if m[1] != "" {
		t, err := time.Parse("Jan 2 2006 3:04 PM", m[1]+" "+m[2]+" "+m[3])
		if err != nil {
			return 0
		}
		return t.UnixMilli()
	}
	c, err := time.Parse("3:04 PM", m[3])
	if err != nil {
		return 0
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), c.Hour(), c.Minute(), 0, 0, time.UTC)
	if t.Before(now.Add(-time.Minute)) {
		t = t.AddDate(0, 0, 1)
	}
	return t.UnixMilli()
}
