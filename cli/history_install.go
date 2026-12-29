package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	installer "github.com/Starfie1d1272/zashboard/recorder/install"
)

const historyInstallHelp = `zashboard history service install [--controller URL --id ID --secret-env ENV --connections]
zashboard --profile ID history service install [--id RECORDER_ID] [--connections]
zashboard history service update
zashboard history service status|start|stop|uninstall

Install/update uses the existing verified per-user Recorder installer, its canonical service name, config and journal. An explicit Controller is required for a new binding. Update preserves configuration and does not start a second service. Uninstall unregisters the owned service and retains history. No proxy settings are changed.`

func (a *application) historyInstall(ctx context.Context, args []string) result {
	op := "history service " + args[0]
	update := args[0] == "update"
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return failed(op, "", unsupported("Recorder desktop installation is not supported on this platform"))
	}
	fs := commandFlags(op)
	controller := fs.String("controller", "", "Controller base URL")
	id := fs.String("id", "local", "stable Recorder backend ID")
	token := fs.String("secret-env", "", "environment variable containing Controller credential")
	connections := fs.Bool("connections", false, "record authorized connection metadata")
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
		return invalid(op, historyInstallHelp)
	}
	options := visited(fs)
	if update && (len(options) > 0 || a.profileID != "") {
		return invalid(op, "Update preserves the existing Recorder binding; no install options or --profile")
	}
	if a.profileID != "" {
		if options["controller"] || options["secret-env"] {
			return invalid(op, "Choose --profile or explicit Controller URL and credential reference")
		}
		p, c, e := a.target()
		if e != nil {
			return failed(op, p.ID, e)
		}
		c.http.CloseIdleConnections()
		if p.Transport != "http" {
			return failed(op, p.ID, unsupported("Recorder currently supports HTTP(S) Controller bindings"))
		}
		*controller, *token = p.Endpoint, p.TokenEnv
		if !options["id"] {
			*id = p.ID
		}
	}
	if *controller != "" {
		binding := profile{ID: *id, Transport: "http", Endpoint: *controller, TokenEnv: *token}
		if e := binding.validate(); e != nil {
			return failed(op, "", e)
		}
		if *token != "" && os.Getenv(*token) == "" {
			return failed(op, "", failure("credential_missing", "Set the Controller credential environment variable before invoking the installer"))
		}
	} else if options["id"] || options["secret-env"] || *connections {
		return invalid(op, "Binding options require --controller or an explicit --profile")
	}
	// The lifecycle verifier knows the exact existing installer-owned supervisor
	// identity, including effective commands and drop-ins. Fail before staging
	// if an existing service cannot be verified; never take over a foreign one.
	local := *a
	local.profileID = ""
	observed := local.recorderServiceCommand(ctx, []string{"status"})
	if observed.Error != nil {
		return failed(op, "", observed.Error)
	}
	service, ok := observed.Data.(recorderServiceState)
	if !ok || (service.Installed && !service.Owned) {
		return failed(op, "", failure("service_ownership", "Existing Recorder service could not be verified"))
	}
	if update && !service.Installed {
		return failed(op, "", serviceMissing())
	}
	// The staged candidate is exactly the invoking binary, addressed under the
	// established compatibility filename expected by the current installers.
	source, e := os.Executable()
	if e != nil {
		return failed(op, "", failure("installer_source", "Cannot locate the current executable"))
	}
	home, e := stateHome()
	if e != nil {
		return failed(op, "", failure("installer_stage", "Cannot locate the private user data location"))
	}
	var nonce [16]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		return failed(op, "", failure("installer_stage", "Cannot generate a private staging name"))
	}
	dir := filepath.Join(home, "zashboard", "cli", "installer-stage-"+hex.EncodeToString(nonce[:]))
	e = stateDirectory(dir, true)
	if e != nil {
		return failed(op, "", failure("installer_stage", "Cannot create a private installer staging directory"))
	}
	defer os.RemoveAll(dir)
	candidateName := "zashboard-recorder"
	scriptName := "install.sh"
	script := installer.Unix
	shell := "/bin/sh"
	if runtime.GOOS == "windows" {
		candidateName += ".exe"
		scriptName = "install.ps1"
		script = installer.Windows
		shell = filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	}
	candidate := filepath.Join(dir, candidateName)
	in, e := os.Open(source)
	if e != nil {
		return failed(op, "", failure("installer_source", "Cannot open current executable"))
	}
	out, e := os.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if e != nil {
		in.Close()
		return failed(op, "", failure("installer_stage", "Cannot stage Recorder executable"))
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, hash), in)
	closeErr := out.Close()
	in.Close()
	if copyErr != nil || closeErr != nil {
		return failed(op, "", failure("installer_stage", "Could not copy current executable"))
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	scriptPath := filepath.Join(dir, scriptName)
	if e = os.WriteFile(scriptPath, script, 0700); e != nil {
		return failed(op, "", failure("installer_stage", "Cannot stage the existing installer"))
	}
	for _, path := range []string{candidate, scriptPath} {
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || !privateStateFile(path, info) {
			return failed(op, "", failure("installer_stage", "Staged installer files are not private to the current account"))
		}
	}
	// Verify that the copied compatibility entrypoint identifies the same
	// source revision and Recorder protocol before any supervisor action.
	if buildCommit == "unknown" {
		return failed(op, "", failure("installer_build", "Use a versioned Full build produced by cli/build.sh"))
	}
	var metadata struct {
		Protocol int    `json:"protocolVersion"`
		Revision string `json:"productCommit"`
	}
	info, err := exec.Command(candidate, "version", "--json").Output()
	if err != nil || json.Unmarshal(info, &metadata) != nil || metadata.Protocol != 1 || metadata.Revision != buildCommit {
		return failed(op, "", failure("installer_build", "Staged Recorder companion does not match this product build"))
	}
	argv := []string{scriptPath, "--non-interactive", "--sha256", digest}
	if runtime.GOOS == "windows" {
		argv = []string{"-NoProfile", "-NonInteractive", "-File", scriptPath, "-NonInteractive", "-SHA256", digest}
	}
	if update {
		if runtime.GOOS == "windows" {
			argv = append(argv, "-Update")
		} else {
			argv = append(argv, "--update")
		}
	} else if *controller != "" {
		if runtime.GOOS == "windows" {
			argv = append(argv, "-Controller", *controller, "-Id", *id)
			if *token != "" {
				argv = append(argv, "-SecretEnv", *token)
			}
			if *connections {
				argv = append(argv, "-Connections")
			}
		} else {
			argv = append(argv, "--controller", *controller, "--id", *id)
			if *token != "" {
				argv = append(argv, "--secret-env", *token)
			}
			if *connections {
				argv = append(argv, "--connections")
			}
		}
	}
	// The mature installer owns its rollback/health checks. Do not forcibly
	// kill it on a CLI timeout or retry a partially completed installation.
	cmd := exec.Command(shell, argv...)
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	var diagnostic boundedHistoryBuffer
	cmd.Stderr = &diagnostic
	if e = cmd.Run(); e != nil {
		msg := "Installer did not confirm completion; inspect history service status and existing Recorder configuration before retrying"
		detail := feedbackText(redactRuntimeString(diagnostic.String(), os.Getenv(*token)))
		if len(detail) > 0 && len(detail) < 512 {
			msg += ". " + detail
		}
		return failed(op, "", unknown("recorder_service_install", msg))
	}
	return verified(op, "", map[string]any{"supervisor": "canonical_per_user", "legacyBinaryName": candidateName, "candidateSha256": digest}, "Recorder installer completed and verified the existing per-user service lifecycle.")
}
