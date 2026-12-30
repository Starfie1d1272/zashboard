package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

func readMacRecorder(ctx context.Context, run serviceCommand, d recorderServiceState, uid string) (recorderServiceState, os.FileInfo, *commandError) {
	domain := "gui/" + uid
	file, e := regularServiceFile(d.Definition)
	if e != nil {
		return d, nil, e
	}
	out, err := serviceCommandTimeout(ctx, run, "launchctl", "print", domain+"/"+d.Name)
	loaded := err == nil
	if !loaded && !strings.Contains(out, "Could not find service") && !strings.Contains(out, "could not find service") {
		return d, nil, serviceUnavailable()
	}
	if file == nil {
		if loaded {
			d.Installed = true
			return d, nil, serviceOwnership()
		}
		d.State = "not-installed"
		return d, nil, nil
	}
	d.Installed = true
	// Read only the actual plist, then verify the effective job independently.
	plist, err := serviceCommandTimeout(ctx, run, "plutil", "-convert", "json", "-o", "-", d.Definition)
	var spec struct {
		Label            string
		Program          string
		ProgramArguments []string
	}
	wanted := []string{d.Binary, "serve", "--config", d.Config}
	if err != nil || json.Unmarshal([]byte(plist), &spec) != nil || spec.Label != d.Name ||
		(spec.Program != "" && spec.Program != d.Binary) || !sameServiceArgs(spec.ProgramArguments, wanted) {
		return d, nil, serviceOwnership()
	}
	d.Owned = true
	d.State = "unloaded"
	if !loaded {
		return d, file, nil
	}
	extract := false
	var actual []string
	effectivePath, effectiveProgram, state := "", "", ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "arguments = {":
			extract = true
		case extract && line == "}":
			extract = false
		case extract:
			actual = append(actual, line)
		case strings.HasPrefix(line, "path = "):
			if effectivePath == "" {
				effectivePath = strings.TrimPrefix(line, "path = ")
			}
		case strings.HasPrefix(line, "program = "):
			effectiveProgram = strings.TrimPrefix(line, "program = ")
		case strings.HasPrefix(line, "state = "):
			if state == "" {
				state = strings.TrimPrefix(line, "state = ")
			}
		}
	}
	if effectivePath != d.Definition || (effectiveProgram != "" && effectiveProgram != d.Binary) || !sameServiceArgs(actual, wanted) || state == "" {
		d.Owned = false
		return d, nil, serviceOwnership()
	}
	d.State = state
	return d, file, nil
}
func sameServiceArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func manageMacRecorderService(ctx context.Context, run serviceCommand, d recorderServiceState, uid, action string) (recorderServiceState, *commandError) {
	read := func() (recorderServiceState, os.FileInfo, *commandError) { return readMacRecorder(ctx, run, d, uid) }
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
	domain := "gui/" + uid
	call := func(args ...string) bool {
		_, err := serviceCommandTimeout(ctx, run, "launchctl", args...)
		return err == nil
	}
	switch action {
	case "start":
		if current.State == "running" {
			return current, nil
		}
		if current.State == "unloaded" {
			if !call("bootstrap", domain, d.Definition) {
				return current, serviceOutcome()
			}
		} else if !call("kickstart", domain+"/"+d.Name) {
			return current, serviceOutcome()
		}
		for {
			after, _, e := read()
			if e == nil && after.Owned && after.State == "running" {
				return after, nil
			}
			if e != nil || !after.Owned {
				return after, serviceOutcome()
			}
			select {
			case <-ctx.Done():
				return after, serviceOutcome()
			case <-time.After(200 * time.Millisecond):
			}
		}
	case "stop":
		if current.State == "unloaded" {
			return current, nil
		}
		if !call("bootout", domain+"/"+d.Name) {
			return current, serviceOutcome()
		}
		after, _, e := read()
		if e != nil || !after.Owned || after.State != "unloaded" {
			return after, serviceOutcome()
		}
		return after, nil
	default:
		if current.State != "unloaded" && !call("bootout", domain+"/"+d.Name) {
			return current, serviceOutcome()
		}
		stopped, latest, e := read()
		if e != nil || stopped.State != "unloaded" || latest == nil || !os.SameFile(info, latest) {
			return stopped, serviceOutcome()
		}
		if os.Remove(d.Definition) != nil {
			return stopped, serviceOutcome()
		}
		after, _, e := read()
		if e != nil || after.Installed || after.State != "not-installed" {
			return after, serviceOutcome()
		}
		return after, nil
	}
}

func manageWindowsRecorderService(ctx context.Context, run serviceCommand, action string) (recorderServiceState, *commandError) {
	d := recorderServiceState{Manager: "windows-task-scheduler", Name: "Zashboard Runtime Recorder", Definition: "\\Zashboard Runtime Recorder"}
	appData, localData := os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(appData) || !filepath.IsAbs(localData) {
		return d, serviceUnavailable()
	}
	d.Binary = filepath.Join(localData, "zashboard-recorder", "zashboard-recorder.exe")
	d.Config = filepath.Join(appData, "zashboard-recorder", "config.json")
	d.History = filepath.Join(filepath.Dir(d.Config), "history")
	// Command is a fixed script; action is selected by the validated CLI enum.
	// PowerShell computes paths and effective principal in the local user context.
	script := utf16.Encode([]rune("$action='" + action + "'\n" + windowsRecorderServiceScript))
	encoded := make([]byte, 0, len(script)*2)
	for _, r := range script {
		encoded = binary.LittleEndian.AppendUint16(encoded, r)
	}
	out, err := serviceCommandTimeout(ctx, run, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(encoded))
	if errors.Is(err, exec.ErrNotFound) {
		return d, unsupported("Windows Task Scheduler PowerShell interface is unavailable")
	}
	var observed struct {
		State     string
		Owned     bool
		Installed bool
		Code      string
		Enabled   *bool
	}
	if err != nil || json.Unmarshal([]byte(out), &observed) != nil {
		return d, serviceOutcome()
	}
	d.State, d.Installed, d.Owned, d.Enabled = observed.State, observed.Installed, observed.Owned, observed.Enabled
	switch observed.Code {
	case "ok":
		return d, nil
	case "missing":
		return d, serviceMissing()
	case "ownership":
		return d, serviceOwnership()
	case "unavailable":
		return d, serviceUnavailable()
	default:
		return d, serviceOutcome()
	}
}

const windowsRecorderServiceScript = `
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$WarningPreference = 'SilentlyContinue'
$name = 'Zashboard Runtime Recorder'
$binary = Join-Path $env:LOCALAPPDATA 'zashboard-recorder\zashboard-recorder.exe'
$config = Join-Path $env:APPDATA 'zashboard-recorder\config.json'
function Read-Task {
    try { Get-ScheduledTask -TaskName $name -TaskPath '\' -ErrorAction Stop }
    catch {
        if ($_.FullyQualifiedErrorId -like 'CmdletizationQuery_NotFound_TaskName,*') { return $null }
        throw
    }
}
function Owned($t) {
    if (!$t) { return $false }
    try {
        $sid = if ($t.Principal.UserId -match '^S-1-') {
            [System.Security.Principal.SecurityIdentifier]::new($t.Principal.UserId)
        } else {
            [System.Security.Principal.NTAccount]::new($t.Principal.UserId).Translate([System.Security.Principal.SecurityIdentifier])
        }
        return ($sid.Value -eq [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value -and
            $t.Principal.LogonType -in @('Interactive','S4U') -and $t.Principal.RunLevel -eq 'Limited' -and
            $t.Actions.Count -eq 1 -and $t.Actions[0].Execute -eq $binary -and
            $t.Actions[0].Arguments -eq ('serve --config "' + $config + '"'))
    } catch { return $false }
}
function Report($t,$code) {
    $owned = Owned $t
    $state = if ($t) { $t.State.ToString().ToLowerInvariant() } elseif ($code -eq 'ok' -or $code -eq 'missing') { 'not-installed' } else { 'unknown' }
    $enabled = if ($owned) { [bool]($t.State -ne 'Disabled') } else { $null }
    [PSCustomObject]@{state=$state;owned=$owned;installed=[bool]($null -ne $t);code=$code;enabled=$enabled} |
        ConvertTo-Json -Compress
}
try { $task = Read-Task } catch { Report $null 'unavailable'; exit 0 }
if (!$task) {
    $code = if ($action -eq 'status' -or $action -eq 'uninstall') { 'ok' } else { 'missing' }
    Report $null $code; exit 0
}
if (!(Owned $task)) { Report $task 'ownership'; exit 0 }
if ($action -eq 'status') { Report $task 'ok'; exit 0 }
try {
    if ($action -eq 'start') {
        if ($task.State -eq 'Disabled') { Enable-ScheduledTask -TaskName $name -TaskPath '\' | Out-Null }
        if ($task.State -ne 'Running') { Start-ScheduledTask -TaskName $name -TaskPath '\' }
        $expected = 'Running'
    } else {
        # Disable first: the existing task has a repeating recovery trigger.
        if ($task.State -ne 'Disabled') { Disable-ScheduledTask -TaskName $name -TaskPath '\' | Out-Null }
        Stop-ScheduledTask -TaskName $name -TaskPath '\'
        $expected = 'Disabled'
    }
    $after = Read-Task
    for ($i=0; $i -lt 8 -and (Owned $after) -and $after.State -ne $expected; $i++) {
        Start-Sleep -Milliseconds 200
        $after = Read-Task
    }
    if (!(Owned $after) -or $after.State -ne $expected) { Report $after 'unconfirmed'; exit 0 }
    if ($action -eq 'uninstall') {
        Unregister-ScheduledTask -TaskName $name -TaskPath '\' -Confirm:$false
        $after = Read-Task
        if ($after) { Report $after 'unconfirmed'; exit 0 }
    }
    Report $after 'ok'
} catch { Report $null 'unconfirmed' }
`
