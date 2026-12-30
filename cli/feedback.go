package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

const feedbackFile = "feedback.json"
const feedbackLimit = 64
const feedbackDays = 30

type feedbackInput struct {
	Expected   string `json:"expected"`
	Observed   string `json:"observed"`
	Blocker    string `json:"blocker,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
	Domain     string `json:"domain,omitempty"`
	State      string `json:"state,omitempty"`
}
type feedbackEntry struct {
	Build buildInfo `json:"build"`
	At    time.Time `json:"at"`
	feedbackInput
}
type feedbackState struct {
	Version int             `json:"version"`
	Entries []feedbackEntry `json:"entries"`
}

var feedbackMasks = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:bearer\s+[^\s,;]+|(?:secret|password|(?:api[_-]?)?token|api[_-]?key)\s*[:=]\s*[^\s,;]+)`),
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s<>"']+`),
	regexp.MustCompile(`(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`),
	regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b|\b[0-9a-fA-F]{0,4}:(?:[0-9a-fA-F]{0,4}:){1,6}[0-9a-fA-F]{0,4}\b`),
	regexp.MustCompile(`(?i)(?:/(?:home|users)/|[A-Z]:\\Users\\)[^\s,;]+`),
}

func feedbackText(s string) string {
	for _, m := range feedbackMasks {
		s = m.ReplaceAllString(s, "[redacted]")
	}
	return strings.TrimSpace(s)
}
func (i *feedbackInput) sanitize() *commandError {
	if i.Domain != "" && !oneOf(i.Domain, "profile", "status", "capabilities", "groups", "nodes", "test", "providers", "connections", "rules", "routes", "config", "logs", "traffic", "memory", "dns", "cache", "geo", "core", "smart", "history", "ui", "network", "feedback", "other") {
		return usage("Unknown feedback domain; use other for uncatalogued domains")
	}
	if i.State != "" && !oneOf(i.State, "verified", "failed", "unsupported", "unknown", "accepted", "partial") {
		return usage("Use a result state from CLI JSON")
	}
	for _, value := range []*string{&i.Expected, &i.Observed, &i.Blocker, &i.Suggestion} {
		if len(*value) > 1024 {
			return usage("Each feedback field may contain at most 1024 bytes")
		}
		*value = feedbackText(*value)
	}
	if i.Expected == "" || i.Observed == "" {
		return usage("Feedback requires expected and observed behavior")
	}
	return nil
}
func (s *feedbackState) prune(now time.Time) *commandError {
	if s.Version != 1 || len(s.Entries) > feedbackLimit {
		return stateReadError()
	}
	recent := make([]feedbackEntry, 0, len(s.Entries))
	for _, entry := range s.Entries {
		if now.Sub(entry.At) < feedbackDays*24*time.Hour {
			recent = append(recent, entry)
		}
	}
	s.Entries = recent
	return nil
}

func (a *application) feedbackCommand(args []string) result {
	if len(args) == 0 {
		return invalid("feedback", "Choose add, list, export or clear; run zashboard feedback --help")
	}
	sub := args[0]
	if !oneOf(sub, "add", "list", "export", "clear") {
		return invalid("feedback", "Unknown feedback command")
	}
	op := "feedback " + sub
	if a.profileID != "" {
		return invalid(op, "Feedback is local and does not take a profile")
	}
	s, e := localStore()
	if e != nil {
		return failed(op, "", e)
	}
	now := time.Now().UTC()
	data := feedbackState{Version: 1}
	if sub == "list" || sub == "export" {
		if len(args) != 1 {
			return invalid(op, "Use --json for structured output")
		}
		if err := s.read(feedbackFile, &data); err != nil {
			return failed(op, "", stateReadError(err))
		}
		if e = data.prune(now); e != nil {
			return failed(op, "", e)
		}
		entries := data.Entries
		if sub == "export" {
			// Do not include precise times, profiles, IDs or arbitrary environment data.
			safe := make([]feedbackEntry, 0, len(entries))
			for _, entry := range entries {
				if entry.feedbackInput.sanitize() != nil {
					continue
				}
				entry.At = entry.At.Truncate(24 * time.Hour)
				safe = append(safe, entry)
			}
			r := verified(op, "", safe, "")
			r.jsonl = safe
			return r
		}
		var lines []string
		for _, entry := range entries {
			lines = append(lines, fmt.Sprintf("%s %s: expected %q; observed %q; blocker %q; suggestion %q", entry.At.Format(time.DateOnly), orDash(entry.Domain), entry.Expected, entry.Observed, entry.Blocker, entry.Suggestion))
		}
		human := strings.Join(lines, "\n")
		if human == "" {
			human = "No local feedback"
		}
		return verified(op, "", entries, human)
	}
	fs := commandFlags(op)
	var input feedbackInput
	var stdin, yes *bool
	if sub == "add" {
		fs.StringVar(&input.Expected, "expected", "", "expected behavior")
		fs.StringVar(&input.Observed, "observed", "", "observed behavior")
		fs.StringVar(&input.Blocker, "blocker", "", "what blocked the task")
		fs.StringVar(&input.Suggestion, "suggestion", "", "optional improvement")
		fs.StringVar(&input.Domain, "domain", "", "command domain")
		fs.StringVar(&input.State, "state", "", "result state")
		stdin = fs.Bool("stdin", false, "read an explicit JSON object from stdin")
	} else {
		yes = fs.Bool("yes", false, "confirm clearing local feedback")
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
		return invalid(op, "Invalid arguments; run zashboard feedback --help")
	}
	if sub == "add" {
		if *stdin {
			if len(visited(fs)) != 1 {
				return invalid(op, "Choose --stdin or individual fields")
			}
			raw, err := io.ReadAll(io.LimitReader(a.in, 24<<10+1))
			if err != nil || len(raw) > 24<<10 || json.Unmarshal(raw, &input) != nil {
				return invalid(op, "Provide a bounded JSON feedback object on stdin")
			}
		}
		if e = input.sanitize(); e != nil {
			return failed(op, "", e)
		}
	} else if !*yes {
		return invalid(op, "Usage: zashboard feedback clear --yes")
	}
	e = s.mutate(feedbackFile, &data, func() *commandError {
		if e := data.prune(now); e != nil {
			return e
		}
		if sub == "clear" {
			data.Entries = nil
			return nil
		}
		data.Entries = append(data.Entries, feedbackEntry{releaseInfo(), now, input})
		if len(data.Entries) > feedbackLimit {
			data.Entries = data.Entries[len(data.Entries)-feedbackLimit:]
		}
		return nil
	})
	if e != nil {
		return failed(op, "", e)
	}
	human := "Saved local feedback (not uploaded)"
	if sub == "clear" {
		human = "Cleared local feedback"
	}
	return verified(op, "", map[string]int{"entries": len(data.Entries)}, human)
}

func hintsEnabled() bool {
	return buildChannel == "development" && os.Getenv("ZASHBOARD_FEEDBACK_HINT") != "0"
}
func (a *application) feedbackHint() {
	if !hintsEnabled() {
		return
	}
	s, e := localStore()
	if e != nil {
		return
	}
	var last time.Time
	now := time.Now().UTC()
	if s.mutate("feedback-hint.json", &last, func() *commandError {
		if now.Sub(last) < 24*time.Hour {
			return failure("hint_recent", "")
		}
		last = now
		return nil
	}) != nil {
		return
	}
	fmt.Fprintln(a.errout, "Development candidate: if CLI behavior blocked the task, run zashboard feedback add --help. Feedback stays local.")
}
