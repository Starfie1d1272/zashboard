package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const recorderServiceHelp = "zashboard history service status|start|stop|uninstall\n\nManage only the existing desktop installer-owned per-user Recorder service. Uninstall unregisters the service but retains the standalone executable, configuration and history. Native/system/procd/container deployments must use their existing supervisor. Stop unloads the macOS job until the next login and disables Windows recovery triggers until start. Service state does not prove collection health; use history status."

type recorderServiceState struct {
	Manager    string `json:"manager"`
	Name       string `json:"name"`
	Definition string `json:"definition,omitempty"`
	Binary     string `json:"retainedBinary"`
	Config     string `json:"retainedConfig"`
	History    string `json:"retainedHistory"`
	Installed  bool   `json:"installed"`
	Owned      bool   `json:"owned"`
	State      string `json:"serviceState"`
	Enabled    *bool  `json:"enabled,omitempty"`
}
type serviceCommand func(context.Context, string, ...string) (string, error)

func runServiceCommand(ctx context.Context, executable string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, executable, args...).CombinedOutput()
	return string(out), err
}

func (a *application) recorderServiceCommand(ctx context.Context, args []string) result {
	if len(args) != 1 || !oneOf(args[0], "status", "start", "stop", "uninstall") {
		return invalid("history service", recorderServiceHelp)
	}
	op := "history service " + args[0]
	if a.profileID != "" {
		return invalid(op, "Recorder service lifecycle is local; do not pass a Controller profile")
	}
	if args[0] != "status" {
		lock, e := recorderServiceWriteLock()
		if e != nil {
			return failed(op, "", e)
		}
		defer lock.Close()
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	var state recorderServiceState
	var e *commandError
	switch runtime.GOOS {
	case "linux":
		home, err := os.UserHomeDir()
		if err != nil {
			return failed(op, "", failure("service_home", "Could not identify the local user home"))
		}
		owner, err := user.Current()
		if err != nil {
			return failed(op, "", failure("service_owner", "Could not identify the local user"))
		}
		configHome := os.Getenv("XDG_CONFIG_HOME")
		if configHome == "" {
			configHome = filepath.Join(home, ".config")
		}
		if !filepath.IsAbs(configHome) {
			return invalid(op, "XDG_CONFIG_HOME must be absolute")
		}
		d := recorderServiceState{
			Manager: "systemd-user", Name: "zashboard-recorder.service",
			Definition: filepath.Join(home, ".config/systemd/user/zashboard-recorder.service"),
			Binary:     filepath.Join(home, ".local/bin/zashboard-recorder"),
			Config:     filepath.Join(configHome, "zashboard-recorder/config.json"),
		}
		d.History = filepath.Join(filepath.Dir(d.Config), "history")
		state, e = manageLinuxRecorderService(ctx, runServiceCommand, d, owner.Username, owner.Uid, filepath.Join(home, ".config/zashboard-recorder/config.json"), args[0])
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return failed(op, "", failure("service_home", "Could not identify the local user home"))
		}
		d := recorderServiceState{
			Manager: "launchd-user", Name: "io.zashboard.recorder",
			Definition: filepath.Join(home, "Library/LaunchAgents/io.zashboard.recorder.plist"),
			Binary:     filepath.Join(home, ".local/bin/zashboard-recorder"),
			Config:     filepath.Join(home, "Library/Application Support/zashboard-recorder/config.json"),
		}
		d.History = filepath.Join(filepath.Dir(d.Config), "history")
		state, e = manageMacRecorderService(ctx, runServiceCommand, d, strconv.Itoa(os.Getuid()), args[0])
	case "windows":
		state, e = manageWindowsRecorderService(ctx, runServiceCommand, args[0])
	default:
		return failed(op, "", unsupported("No desktop Recorder service manager is supported on this platform"))
	}
	if e != nil {
		r := failed(op, "", e)
		if state.Manager != "" {
			r.Data = state
		}
		return r
	}
	human := fmt.Sprintf("%s: %s (%s)", state.Name, state.State, state.Manager)
	if args[0] == "uninstall" {
		human += "\nNo installer-owned service registration remains; executable, config and history retained."
	}
	r := verified(op, "", state, human)
	r.Evidence = []readEvidence{{"LOCAL", state.Manager, "verified"}}
	return r
}

func serviceUnavailable() *commandError {
	return unknown("service_unavailable", "Could not verify the existing per-user service manager; use the existing deployment supervisor")
}

func serviceOwnership() *commandError {
	return failure("service_ownership", "Existing service does not match the desktop installer's verified identity; no service changes were made")
}

func serviceOutcome() *commandError {
	return unknown("service_unconfirmed", "Service operation was attempted but its final state could not be verified; check status before retrying")
}

func serviceMissing() *commandError {
	return failure("service_not_installed", "No desktop installer-owned service is registered; no alternate service was created")
}

func regularServiceFile(path string) (os.FileInfo, *commandError) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, serviceOwnership()
	}
	return info, nil
}

func serviceCommandTimeout(ctx context.Context, run serviceCommand, bin string, args ...string) (string, error) {
	// Avoid hanging if called by independent tests without the global CLI timeout.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return run(ctx, bin, args...)
}

func systemdProperties(output string) map[string]string {
	props := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		k, v, found := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if found {
			props[k] = v
		}
	}
	return props
}

func readLinuxRecorder(ctx context.Context, run serviceCommand, d recorderServiceState, username, uid, legacyConfig string) (recorderServiceState, os.FileInfo, *commandError) {
	out, err := serviceCommandTimeout(ctx, run, "systemctl", "--user", "show", d.Name,
		"-p", "LoadState", "-p", "ActiveState", "-p", "UnitFileState", "-p", "FragmentPath", "-p", "ExecStart", "-p", "ExecStartPre", "-p", "ExecStartPost", "-p", "ExecStop", "-p", "ExecStopPost", "-p", "ExecCondition", "-p", "DropInPaths", "-p", "User", "-p", "NeedDaemonReload")
	if errors.Is(err, exec.ErrNotFound) {
		return d, nil, unsupported("systemd is unavailable; use the existing deployment supervisor")
	}
	p := systemdProperties(out)
	info, e := regularServiceFile(d.Definition)
	if e != nil {
		return d, nil, e
	}
	if p["LoadState"] == "not-found" && info == nil {
		d.State = "not-installed"
		return d, nil, nil
	}
	if err != nil || p["LoadState"] == "" {
		return d, nil, serviceUnavailable()
	}
	d.Installed = true
	if info == nil || p["LoadState"] != "loaded" || p["FragmentPath"] != d.Definition ||
		(p["User"] != "" && p["User"] != username && p["User"] != uid) ||
		p["NeedDaemonReload"] == "yes" || p["DropInPaths"] != "" || p["ExecStartPre"] != "" || p["ExecStartPost"] != "" || p["ExecStop"] != "" || p["ExecStopPost"] != "" || p["ExecCondition"] != "" {
		return d, nil, serviceOwnership()
	}
	// systemctl's effective ExecStart representation includes executable and argv,
	// not the source unit text. Accept only the documented current/legacy form.
	body := p["ExecStart"]
	command, rest, found := strings.Cut(body, " ; argv[]=")
	argv, flags, tail := strings.Cut(rest, " ; ignore_errors=")
	if !found || !tail || !strings.HasPrefix(flags, "no ;") || strings.Count(body, "argv[]=") != 1 || strings.TrimSpace(command) != "{ path="+d.Binary ||
		!strings.HasSuffix(strings.TrimSpace(body), "}") || strings.Contains(body, "} ; {") ||
		(argv != d.Binary+" serve --config "+d.Config && !(d.Config == legacyConfig && argv == d.Binary+" serve")) {
		return d, nil, serviceOwnership()
	}
	d.Owned = true
	d.State = p["ActiveState"]
	if d.State == "" {
		return d, nil, serviceUnavailable()
	}
	switch p["UnitFileState"] {
	case "enabled", "enabled-runtime":
		v := true
		d.Enabled = &v
	case "disabled":
		v := false
		d.Enabled = &v
	}
	return d, info, nil
}

func manageLinuxRecorderService(ctx context.Context, run serviceCommand, d recorderServiceState, username, uid, legacyConfig, action string) (recorderServiceState, *commandError) {
	read := func() (recorderServiceState, os.FileInfo, *commandError) {
		return readLinuxRecorder(ctx, run, d, username, uid, legacyConfig)
	}
	current, info, e := read()
	if e != nil || action == "status" {
		return current, e
	}
	if !current.Installed {
		if action == "uninstall" {
			return current, nil
		}
		return current, serviceMissing()
	}
	call := func(args ...string) bool {
		_, err := serviceCommandTimeout(ctx, run, "systemctl", append([]string{"--user"}, args...)...)
		return err == nil
	}
	if action == "start" || action == "stop" {
		want := "active"
		if action == "stop" {
			want = "inactive"
		}
		if current.State == want {
			return current, nil
		}
		ok := call(action, d.Name)
		after, _, e := read()
		if !ok || e != nil || after.State != want || !after.Owned {
			return after, serviceOutcome()
		}
		return after, nil
	}
	if current.State != "inactive" && !call("stop", d.Name) {
		return current, serviceOutcome()
	}
	stopped, stoppedInfo, e := read()
	if e != nil || stopped.State != "inactive" || stoppedInfo == nil || !os.SameFile(info, stoppedInfo) {
		return stopped, serviceOutcome()
	}
	if !call("disable", d.Name) {
		return stopped, serviceOutcome()
	}
	disabled, latest, e := read()
	if e != nil || disabled.State != "inactive" || disabled.Enabled == nil || *disabled.Enabled || latest == nil || !os.SameFile(info, latest) {
		return disabled, serviceOutcome()
	}
	if os.Remove(d.Definition) != nil || !call("daemon-reload") {
		return disabled, serviceOutcome()
	}
	after, _, e := read()
	if e != nil || after.Installed || after.State != "not-installed" {
		return after, serviceOutcome()
	}
	return after, nil
}
