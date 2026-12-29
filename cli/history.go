package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	recorder "github.com/Starfie1d1272/zashboard/recorder/core"
)

const historyHelp = `zashboard history init|add|config|serve|status|doctor|capabilities|diagnose|overview|query|verify|migration-check|export-legacy|pair|pair-status|pair-cancel|version
zashboard history service install|update|status|start|stop|uninstall

History uses the existing Recorder configuration and backend IDs (--config, --id), not the live Controller profile store. Run history COMMAND --help for the original command options. Query --all streams the original Recorder events; with --json each event has a versioned CLI envelope followed by a summary. Recorder protocol versions remain separate from the product version. Global --timeout controls live Controller and service-state operations; Recorder commands retain their original request and wait limits.`

func isRecorderAlias(arg string) bool {
	name := strings.ToLower(filepath.Base(arg))
	return name == "zashboard-recorder" || name == "zashboard-recorder.exe"
}

type historyWriter struct {
	app       *application
	pending   []byte
	operation string
	count     int
}

func (w *historyWriter) Write(p []byte) (int, error) {
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(w.pending[:i])
		w.pending = w.pending[i+1:]
		if len(line) == 0 {
			continue
		}
		if len(line) > bodyLimit || !json.Valid(line) {
			return 0, fmt.Errorf("invalid Recorder event")
		}
		if w.app.asJSON {
			r := verified(w.operation, "", map[string]any{"kind": "sample", "sample": safeRuntimeJSON(json.RawMessage(line), w.app.controllerToken)}, "")
			r.SchemaVersion, r.ObservedAt = 1, time.Now().UTC()
			if e := json.NewEncoder(w.app.out).Encode(r); e != nil {
				return 0, e
			}
		} else {
			if w.app.controllerToken != "" {
				if safe, e := json.Marshal(safeRuntimeJSON(json.RawMessage(line), w.app.controllerToken)); e == nil {
					line = safe
				}
			}
			if _, e := w.app.out.Write(append(line, '\n')); e != nil {
				return 0, e
			}
		}
		w.count++
	}
	if len(w.pending) > bodyLimit {
		return 0, fmt.Errorf("Recorder event exceeds limit")
	}
	return len(p), nil
}

type boundedHistoryBuffer struct{ bytes.Buffer }

func (b *boundedHistoryBuffer) WriteString(value string) (int, error) { return b.Write([]byte(value)) }
func (b *boundedHistoryBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > bodyLimit {
		return 0, fmt.Errorf("Recorder output exceeds limit")
	}
	return b.Buffer.Write(p)
}

func (a *application) historyCommand(ctx context.Context, args []string) result {
	if len(args) == 0 || oneOf(args[0], "help", "--help", "-h") {
		return verified("help", "", map[string]string{"help": historyHelp}, historyHelp)
	}
	if args[0] == "service" {
		if len(args) == 1 || oneOf(args[1], "--help", "-h", "help") || oneOf(args[len(args)-1], "--help", "-h") {
			s := historyInstallHelp + "\n" + recorderServiceHelp
			return verified("help", "", map[string]string{"help": s}, s)
		}
		if oneOf(args[1], "install", "update") {
			return a.historyInstall(ctx, args[1:])
		}
		return a.recorderServiceCommand(ctx, args[1:])
	}
	op := "history " + args[0]
	// Redact credentials injected by explicit environment reference, including
	// hypothetical echoes from a remote Recorder, without reading unrelated env.
	for i, arg := range args {
		key, value, has := strings.Cut(arg, "=")
		if oneOf(key, "--token-env", "-token-env", "--secret-env", "-secret-env") {
			if !has && i+1 < len(args) {
				value = args[i+1]
			}
			if envName.MatchString(value) {
				a.controllerToken = os.Getenv(value)
			}
		}
	}
	if a.profileID != "" {
		return invalid(op, "History uses Recorder --id and --config, not --profile; only history service install may select a Controller profile")
	}
	if !oneOf(args[0], "init", "add", "config", "serve", "status", "doctor", "capabilities", "diagnose", "overview", "query", "verify", "migration-check", "export-legacy", "pair", "pair-status", "pair-cancel", "version") {
		return invalid("history", historyHelp)
	}
	if oneOf(args[len(args)-1], "--help", "-h") {
		text := historyCommandHelp[args[0]]
		return verified("help", "", map[string]string{"help": text}, text)
	}
	managed := args[0] == "pair" && hasTrueHistoryFlag(args[1:], "managed-link")
	pairLink := args[0] == "pair" && hasTrueHistoryFlag(args[1:], "link")
	if args[0] == "pair" && !managed && !pairLink {
		return invalid(op, "Request --managed-link or --link for a one-use authorization URL; the unified CLI does not emit long-lived raw pairing tokens")
	}
	streaming := false
	if args[0] == "query" && !oneOf(args[len(args)-1], "--help", "-h") {
		for _, arg := range args[1:] {
			if oneOf(arg, "--all", "-all", "--all=true", "-all=true") {
				streaming = true
			}
		}
	}
	if streaming {
		w := historyWriter{app: a, operation: op}
		e := recorder.Run(args, &w)
		if e == nil && len(bytes.TrimSpace(w.pending)) > 0 {
			_, e = w.Write([]byte{'\n'})
		}
		data := map[string]any{"kind": "summary", "samples": w.count}
		if e != nil {
			r := failed(op, "", unknown("history_stream", "Recorder stream ended before completion"))
			r.Data = data
			return r
		}
		r := verified(op, "", data, "")
		r.streamed = true
		return r
	}
	if args[0] == "version" && a.asJSON {
		args = append(args, "--json")
	}
	var buffer boundedHistoryBuffer
	e := recorder.Run(args, &buffer)
	raw := bytes.TrimSpace(buffer.Bytes())
	var data any
	if json.Valid(raw) {
		data = json.RawMessage(raw)
	}
	if e != nil {
		var err *commandError
		if args[0] == "pair-status" && data != nil {
			var status struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal(raw, &status)
			if status.State == "cancelled" {
				err = failure("pairing_cancelled", "Recorder authorization request was cancelled")
			} else if status.State == "expired" {
				err = failure("pairing_expired", "Recorder authorization expired; explicitly issue a new link")
			} else {
				err = unknown("pairing_unconfirmed", "Recorder has not confirmed the browser binding; inspect pair-status before issuing another link")
			}
		} else if args[0] == "pair-cancel" && data != nil {
			var cancellation struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal(raw, &cancellation)
			switch cancellation.State {
			case "bound":
				err = failure("pairing_already_bound", "A confirmed browser binding cannot be cancelled")
			case "expired":
				err = failure("pairing_expired", "Recorder authorization request expired")
			default:
				err = unknown("pairing_cancel_unconfirmed", "No matching pending cancellation confirmed; inspect pair-status")
			}
		} else if recorder.ExitCode(e) == 3 {
			err = unknown("recorder_degraded", "One or more configured Recorder backends are unavailable or degraded")
		} else {
			message := feedbackText(redactRuntimeString(e.Error(), a.controllerToken))
			if len(message) > 512 {
				message = "Recorder command failed; inspect configuration and run history COMMAND --help"
			}
			err = failure("recorder_error", message)
		}
		r := failed(op, "", err)
		r.Data = data
		if !a.asJSON && data != nil {
			if b, e := json.Marshal(safeRuntimeJSON(raw, a.controllerToken)); e == nil {
				fmt.Fprintln(a.out, string(b))
			}
		}
		return r
	}
	if managed || pairLink {
		pair, ok := decodePairOutput(raw, managed)
		if !ok {
			return failed(op, "", unknown("pairing_output", "Recorder may have issued a grant but returned an unusable link; inspect pair-status before retrying"))
		}
		return result{Operation: op, State: "accepted", Data: pair, human: pair.URL}
	}
	human := string(raw)
	if human == "" {
		human = "Recorder command completed."
	}
	if data == nil {
		data = map[string]string{"output": human}
	}
	return verified(op, "", data, human)
}
