package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	recorder "github.com/Starfie1d1272/zashboard/recorder/core"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"
)

var buildVersion = "0.0.0"
var buildCommit = "unknown"
var buildChannel = "development"

type application struct {
	out, errout       io.Writer
	in                io.Reader
	asJSON            bool
	profileID         string
	controllerToken   string
	timeout           time.Duration
	receiptConfigPath func() (string, error) // test seam; production uses canonical private Recorder config
}

type commandError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	state      string
	exit       int
	probeReply string // matched bounded official error payload, never serialized
}

type result struct {
	SchemaVersion int           `json:"schemaVersion"`
	Operation     string        `json:"operation"`
	Profile       string        `json:"profile,omitempty"`
	State         string        `json:"state"`
	ObservedAt    time.Time     `json:"observedAt"`
	Data          any           `json:"data,omitempty"`
	Error         *commandError `json:"error,omitempty"`
	Evidence      any           `json:"evidence,omitempty"`
	human         string
	streamed      bool
	jsonl         []feedbackEntry
}

func usage(msg string) *commandError {
	return &commandError{Code: "usage", Message: msg, state: "failed", exit: 2}
}
func failure(code, msg string) *commandError {
	return &commandError{Code: code, Message: msg, state: "failed", exit: 1}
}
func unsupported(msg string) *commandError {
	return &commandError{Code: "unsupported", Message: msg, state: "unsupported", exit: 3}
}
func unknown(code, msg string) *commandError {
	return &commandError{Code: code, Message: msg, state: "unknown", exit: 4}
}
func verified(op, id string, data any, human string) result {
	return result{Operation: op, Profile: id, State: "verified", Data: data, human: human}
}
func failed(op, id string, e *commandError) result {
	return result{Operation: op, Profile: id, State: e.state, Error: e}
}
func invalid(op, msg string) result { return failed(op, "", usage(msg)) }
func commandFlags(op string) *flag.FlagSet {
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}
func visited(fs *flag.FlagSet) map[string]bool {
	m := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { m[f.Name] = true })
	return m
}
func oneOf(s string, choices ...string) bool {
	for _, v := range choices {
		if s == v {
			return true
		}
	}
	return false
}
func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

type buildInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Channel string `json:"channel"`
	Edition string `json:"edition,omitempty"`
}

func localEdition() string {
	if len(fullUIArchive) > 0 {
		return "full"
	}
	return "headless"
}

func releaseInfo() buildInfo {
	return buildInfo{Version: buildVersion, Commit: buildCommit, Channel: buildChannel, Edition: localEdition()}
}

func editionHelp() string {
	if localEdition() == "full" {
		return "Local edition: full; embedded UI serve/export available."
	}
	return "Local edition: headless; local UI serve/export require the Full build. Controller UI update is separate."
}

func commandHelp(domain string) (string, bool) {
	s, ok := help[domain]
	if ok && domain == "ui" {
		s = editionHelp() + "\n" + s
	}
	return s, ok
}

func (a *application) parse(args []string) ([]string, *commandError) {
	a.timeout = 5 * time.Second
	var rest []string
	seen := map[string]bool{}
	// Determine output mode before reporting any usage errors. The -- delimiter ends options.
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--json" {
			a.asJSON = true
			break
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		key, val, hasValue := strings.Cut(arg, "=")
		if !oneOf(key, "--json", "--profile", "--timeout") {
			rest = append(rest, arg)
			continue
		}
		if seen[key] {
			return nil, usage("Global options must not be repeated")
		}
		seen[key] = true
		if key == "--json" {
			if hasValue {
				return nil, usage("--json does not take a value")
			}
			a.asJSON = true
			continue
		}
		if !hasValue {
			i++
			if i == len(args) || strings.HasPrefix(args[i], "--") {
				return nil, usage("Missing global option value")
			}
			val = args[i]
		}
		if key == "--profile" {
			if !profileID.MatchString(val) {
				return nil, usage("Invalid --profile ID")
			}
			a.profileID = val
			continue
		}
		t, e := time.ParseDuration(val)
		if e != nil || t <= 0 || t > 2*time.Minute {
			return nil, usage("--timeout must be a duration greater than zero and at most 2m")
		}
		a.timeout = t
	}
	return rest, nil
}

const rootHelp = `Zashboard: control a Mihomo Controller from the terminal.

Usage: zashboard [--json] [--profile ID] [--timeout 5s] COMMAND

  profile list|show|add|edit|remove|use   Manage local Controller targets
  status                                Read the Controller version and reachability
  capabilities                          Discover Controller reads or local commands (--local)
  groups / nodes                        Inspect and change policy selections
  test / providers                      Probe or manage named resources
  rules / connections                   Inspect and control runtime policy
  routes add|list|remove|receipt         Local Native managed domain routes
  traffic / memory / logs               Watch bounded runtime streams
  config / dns / cache                  Read and manage runtime configuration
  network ip|latency|request|download   Host diagnostics and isolated node HTTP requests
  geo / core / ui / smart               Controller maintenance and Smart controls
  history / history service             Runtime Recorder history and service
  feedback add|list|export|clear         Manage explicitly written local feedback
  version                               Print product version and build identity

Select a target with --profile ID or profile use ID. With no saved profiles, live commands try the local Mihomo Controller at http://127.0.0.1:9090; nothing is saved or scanned.
ZASHBOARD_CONFIG_DIR selects isolated private state. On Windows choose a new direct LocalAppData child, not shared Temp.
Machine JSON is UTF-8; explicitly decode as UTF-8 in Windows shells with a different code page.
ZASHBOARD_FEEDBACK_HINT=0 hides development hints.
Use zashboard COMMAND --help for arguments.`

var help = map[string]string{
	"history": historyHelp,
	"groups":  groupsHelp, "nodes": nodesHelp, "test": testHelp, "providers": providersHelp,
	"rules": rulesHelp, "routes": routesHelp, "connections": connectionsHelp, "traffic": trafficHelp,
	"memory": memoryHelp, "logs": logsHelp, "config": configHelp, "dns": dnsHelp,
	"cache": cacheHelp, "geo": geoHelp, "core": coreHelp, "ui": uiHelp, "network": networkHelp,
	"smart": smartWeightsHelp + "\n" + smartMaintenanceHelp,
	"profile": `zashboard profile list
zashboard profile show [ID]
zashboard profile add ID (--url URL | --socket PATH | --pipe PATH) [--token-env NAME | --no-auth]
zashboard profile edit ID [--url URL | --socket PATH | --pipe PATH] [--token-env NAME | --no-auth]
zashboard profile remove ID
zashboard profile use ID

With no saved profiles, live commands discover the default local Controller without saving a profile. For a different endpoint or required authentication, add a profile and choose it explicitly.
An authenticated non-loopback HTTP Controller requires HTTPS. --token-env takes a variable name, not the token.
Use ZASHBOARD_CONFIG_DIR for isolated private profiles. Windows PowerShell example:
  $env:ZASHBOARD_CONFIG_DIR = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) ("zashboard-task-" + [guid]::NewGuid())
The CLI creates this private directory; writable ancestors are also checked. Avoid shared Temp.`,
	"status":       "zashboard [--profile ID] [--json] status\nRead the Controller, not Internet reachability through its proxies.",
	"capabilities": "zashboard [--profile ID] [--json] capabilities\nzashboard [--json] capabilities --local\nLocal lists built-in command help and edition offline. Reports discovery for the selected Controller. Only GET /version and GET / are probed; other read/write/probe domains remain unknown.",
	"feedback": `zashboard feedback add --expected TEXT --observed TEXT [--blocker TEXT] [--suggestion TEXT] [--domain DOMAIN] [--state STATE]
zashboard feedback add --stdin
zashboard feedback list [--json]
zashboard feedback export [--json]
zashboard feedback clear --yes

Domains: profile, status, capabilities, groups, nodes, test, providers, connections,
         rules, routes, config, logs, traffic, memory, dns, cache, geo, core, smart, history, ui, network, feedback, other.
States: verified, failed, unsupported, unknown, accepted, partial.
Feedback stays local, never auto-uploads, and expires after 30 days. Review exports before sharing.`,
	"version": "zashboard [--json] version",
}

func (a *application) dispatch(ctx context.Context, args []string) result {
	if len(args) == 0 || (len(args) == 1 && oneOf(args[0], "help", "--help", "-h")) {
		s := rootHelp + "\n" + editionHelp()
		if hintsEnabled() {
			s += "\nDevelopment candidate: record reproducible CLI friction with zashboard feedback add."
		}
		return verified("help", "", map[string]string{"help": s}, s)
	}
	if len(args) >= 3 && args[0] == "history" && oneOf(args[len(args)-1], "--help", "-h") {
		return a.historyCommand(ctx, args[1:])
	}
	if len(args) >= 2 && oneOf(args[len(args)-1], "--help", "-h") {
		if s, ok := commandHelp(args[0]); ok {
			return verified("help", "", map[string]string{"help": s}, s)
		}
	}
	if len(args) == 2 && args[0] == "help" {
		if s, ok := commandHelp(args[1]); ok {
			return verified("help", "", map[string]string{"help": s}, s)
		}
	}
	switch args[0] {
	case "version", "--version":
		if len(args) != 1 {
			return invalid("version", "Usage: zashboard version")
		}
		return verified("version", "", releaseInfo(), fmt.Sprintf("zashboard %s (%s, %s, %s)", buildVersion, buildCommit, buildChannel, localEdition()))
	case "profile":
		return a.profileCommand(args[1:])
	case "status", "capabilities":
		if args[0] == "capabilities" && len(args) == 2 && args[1] == "--local" {
			return a.localCapabilities()
		}
		if len(args) != 1 {
			return invalid(args[0], "Use --profile ID and --timeout before or after the command")
		}
		return a.observe(ctx, args[0])
	case "groups":
		return a.groupsCommand(ctx, args[1:])
	case "nodes":
		return a.nodesCommand(ctx, args[1:])
	case "test":
		return a.testCommand(ctx, args[1:])
	case "providers":
		return a.providersCommand(ctx, args[1:])
	case "rules":
		return a.rulesCommand(ctx, args[1:])
	case "routes":
		return a.routesCommand(ctx, args[1:])
	case "connections":
		return a.connectionsCommand(ctx, args[1:])
	case "traffic", "memory", "logs":
		return a.telemetryCommand(ctx, args[0], args[1:])
	case "config":
		return a.configCommand(ctx, args[1:])
	case "dns":
		return a.dnsCommand(ctx, args[1:])
	case "cache":
		return a.cacheCommand(ctx, args[1:])
	case "geo":
		return a.geoCommand(ctx, args[1:])
	case "network":
		return a.networkCommand(ctx, args[1:])
	case "core":
		return a.coreCommand(ctx, args[1:])
	case "ui":
		return a.uiCommand(ctx, args[1:])
	case "smart":
		if len(args) > 1 && args[1] == "weights" {
			return a.smartWeights(ctx, args[2:])
		}
		return a.smartMaintenanceCommand(ctx, args[1:])
	case "history":
		return a.historyCommand(ctx, args[1:])
	case "feedback":
		return a.feedbackCommand(args[1:])
	default:
		return invalid("help", "Unknown command; run zashboard --help")
	}
}

func (a *application) run(ctx context.Context, args []string) int {
	rest, e := a.parse(args)
	var r result
	if e != nil {
		r = failed("help", "", e)
	} else {
		r = a.dispatch(ctx, rest)
	}
	r.SchemaVersion = 1
	r.ObservedAt = time.Now().UTC()
	// Every Controller domain shares one output boundary. Even an echoed bearer
	// token inside a typed node/provider/result field must not reach the user.
	if a.controllerToken != "" {
		if r.Data != nil {
			if raw, err := json.Marshal(r.Data); err == nil {
				r.Data = safeRuntimeJSON(raw, a.controllerToken)
			}
		}
		r.human = redactRuntimeString(r.human, a.controllerToken)
		if r.Error != nil {
			r.Error.Message = redactRuntimeString(r.Error.Message, a.controllerToken)
		}
	}
	var err error
	switch {
	case a.asJSON:
		err = json.NewEncoder(a.out).Encode(r)
	case r.Error != nil:
		_, err = fmt.Fprintln(a.errout, r.Error.Message)
	case r.streamed:
		// Raw Recorder query stream already writes its native JSONL.
	case r.jsonl != nil:
		enc := json.NewEncoder(a.out)
		for _, entry := range r.jsonl {
			if err = enc.Encode(entry); err != nil {
				break
			}
		}
	default:
		_, err = fmt.Fprintln(a.out, r.human)
	}
	if err != nil {
		return 1
	}
	if r.Error != nil {
		if r.Operation != "help" && !strings.HasPrefix(r.Operation, "feedback") {
			a.feedbackHint()
		}
		return r.Error.exit
	}
	return 0
}

func main() {
	recorder.SetProductBuild(buildVersion, buildCommit)
	if isRecorderAlias(os.Args[0]) {
		if err := recorder.Run(os.Args[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "zashboard-recorder:", err)
			os.Exit(recorder.ExitCode(err))
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	a := application{out: os.Stdout, errout: os.Stderr, in: os.Stdin}
	os.Exit(a.run(ctx, os.Args[1:]))
}
