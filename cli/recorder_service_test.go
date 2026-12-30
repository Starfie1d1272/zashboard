package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func serviceFixture(t *testing.T, manager, name, definition string) recorderServiceState {
	t.Helper()
	root := t.TempDir()
	d := recorderServiceState{Manager: manager, Name: name, Definition: filepath.Join(root, definition), Binary: filepath.Join(root, "zashboard-recorder"), Config: filepath.Join(root, "config.json"), History: filepath.Join(root, "history")}
	for _, path := range []string{d.Definition, d.Binary, d.Config, d.History} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestLinuxServiceOwnershipAndLifecycle(t *testing.T) {
	for _, mode := range []string{"owned", "foreign-owner", "foreign-stop", "stale-definition", "ignored-start"} {
		t.Run(mode, func(t *testing.T) {
			d := serviceFixture(t, "systemd-user", "zashboard-recorder.service", "zashboard-recorder.service")
			var mutations []string
			state, enabled := "inactive", "enabled"
			run := func(ctx context.Context, bin string, args ...string) (string, error) {
				if bin != "systemctl" || len(args) < 2 || args[0] != "--user" {
					t.Fatalf("Unexpected command %s %v", bin, args)
				}
				action := args[1]
				if action == "show" {
					if _, err := os.Stat(d.Definition); os.IsNotExist(err) {
						return "LoadState=not-found\n", errors.New("not found")
					}
					owner, stop, stale := "", "", "no"
					if mode == "foreign-owner" {
						owner = "root"
					}
					if mode == "foreign-stop" {
						stop = "/foreign/bin"
					}
					if mode == "stale-definition" {
						stale = "yes"
					}
					return fmt.Sprintf("LoadState=loaded\nActiveState=%s\nUnitFileState=%s\nFragmentPath=%s\nExecStart={ path=%s ; argv[]=%s serve --config %s ; ignore_errors=no ; start_time=[n/a] }\nUser=%s\nExecStop=%s\nNeedDaemonReload=%s\n", state, enabled, d.Definition, d.Binary, d.Binary, d.Config, owner, stop, stale), nil
				}
				mutations = append(mutations, action)
				switch action {
				case "start":
					if mode != "ignored-start" {
						state = "active"
					}
				case "stop":
					state = "inactive"
				case "disable":
					enabled = "disabled"
				case "daemon-reload":
				default:
					t.Fatalf("Unexpected mutation %s", action)
				}
				return "", nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			operate := func(action string) (recorderServiceState, *commandError) {
				return manageLinuxRecorderService(ctx, run, d, "owner", "1000", d.Config, action)
			}
			observed, e := operate("start")
			switch mode {
			case "foreign-owner", "foreign-stop", "stale-definition":
				if e == nil || e.Code != "service_ownership" || len(mutations) != 0 {
					t.Fatalf("Foreign or unverified service modified: %+v %v", e, mutations)
				}
				return
			case "ignored-start":
				if e == nil || e.state != "unknown" || len(mutations) != 1 {
					t.Fatalf("Start acknowledgement incorrectly trusted: %+v %v", e, mutations)
				}
				return
			}
			if e != nil || !observed.Owned || observed.State != "active" {
				t.Fatalf("Start failed: %+v %+v", observed, e)
			}
			observed, e = operate("uninstall")
			if e != nil || observed.State != "not-installed" || strings.Join(mutations, ",") != "start,stop,disable,daemon-reload" {
				t.Fatalf("Uninstall failed: %+v %+v %v", observed, e, mutations)
			}
			for _, path := range []string{d.Binary, d.Config, d.History} {
				if _, err := os.Stat(path); err != nil {
					t.Fatal("Retained file was touched", err)
				}
			}
		})
	}
}

func TestMacServiceOwnershipAndLifecycle(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		d := serviceFixture(t, "launchd-user", "io.zashboard.recorder", "io.zashboard.recorder.plist")
		var mutations []string
		loaded := false
		spec, _ := json.Marshal(map[string]any{"Label": d.Name, "ProgramArguments": []string{d.Binary, "serve", "--config", d.Config}})
		run := func(ctx context.Context, bin string, args ...string) (string, error) {
			if bin == "plutil" {
				return string(spec), nil
			}
			if bin != "launchctl" {
				t.Fatalf("Unexpected command %s", bin)
			}
			switch args[0] {
			case "print":
				if args[1] != "gui/1000/"+d.Name {
					t.Fatalf("Unexpected broad service query: %v", args)
				}
				if !loaded && !foreign {
					return "Could not find service in domain", errors.New("not found")
				}
				binary := d.Binary
				if foreign {
					binary = "/foreign/recorder"
				}
				return fmt.Sprintf("state = running\npath = %s\nprogram = %s\narguments = {\n%s\nserve\n--config\n%s\n}\n", d.Definition, binary, binary, d.Config), nil
			case "bootstrap", "kickstart":
				loaded = true
			case "bootout":
				loaded = false
			default:
				t.Fatalf("Unexpected mutation %v", args)
			}
			mutations = append(mutations, args[0])
			return "", nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		observed, e := manageMacRecorderService(ctx, run, d, "1000", "start")
		if foreign {
			if e == nil || e.Code != "service_ownership" || len(mutations) != 0 {
				t.Fatalf("Foreign LaunchAgent modified: %+v %v", e, mutations)
			}
		} else {
			if e != nil || observed.State != "running" {
				t.Fatalf("LaunchAgent start failed: %+v %+v", observed, e)
			}
			observed, e = manageMacRecorderService(ctx, run, d, "1000", "uninstall")
			if e != nil || observed.State != "not-installed" || strings.Join(mutations, ",") != "bootstrap,bootout" {
				t.Fatalf("LaunchAgent uninstall failed: %+v %+v %v", observed, e, mutations)
			}
			for _, path := range []string{d.Binary, d.Config, d.History} {
				if _, err := os.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
		}
		cancel()
	}
}

func TestWindowsServiceResultClassification(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for _, mode := range []string{"ok", "ownership", "unconfirmed"} {
		run := func(ctx context.Context, bin string, args ...string) (string, error) {
			if bin != "powershell.exe" || len(args) != 4 || args[2] != "-EncodedCommand" {
				t.Fatal("Not invoking the fixed Scheduler script")
			}
			decoded, err := base64.StdEncoding.DecodeString(args[3])
			if err != nil || len(decoded)%2 != 0 {
				t.Fatal("Invalid Windows script encoding")
			}
			units := make([]uint16, len(decoded)/2)
			for i := range units {
				units[i] = binary.LittleEndian.Uint16(decoded[i*2:])
			}
			if !strings.Contains(string(utf16.Decode(units)), "Get-ScheduledTask -TaskName $name -TaskPath") {
				t.Fatal("Not using exact task API")
			}
			return fmt.Sprintf(`{"state":"disabled","installed":true,"owned":%v,"code":%q,"enabled":false}`, mode != "ownership", mode), nil
		}
		observed, e := manageWindowsRecorderService(context.Background(), run, "stop")
		if mode == "ok" {
			if e != nil || observed.State != "disabled" {
				t.Fatalf("Invalid verified result %+v %+v", observed, e)
			}
		} else if e == nil || (mode == "ownership" && e.Code != "service_ownership") || (mode == "unconfirmed" && e.state != "unknown") {
			t.Fatalf("Incorrect mutation result: %+v %+v", observed, e)
		}
	}
}

// Exercise the exact Task Scheduler ownership predicate with Windows PowerShell.
// The fixture replaces Get-ScheduledTask only: no actual task is queried or mutated.
func TestWindowsRecorderBackgroundTaskOwnership(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires native Windows PowerShell")
	}
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for _, test := range []struct {
		name, logon, level, sid, executable string
		owned                               bool
	}{
		{"background", "S4U", "Limited", "current", "owned", true},
		{"legacy", "Interactive", "Limited", "current", "owned", true},
		{"password", "Password", "Limited", "current", "owned", false},
		{"elevated", "S4U", "Highest", "current", "owned", false},
		{"foreign", "S4U", "Limited", "foreign", "owned", false},
		{"wrong-action", "S4U", "Limited", "current", "other", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := fmt.Sprintf("$fixtureLogon='%s'; $fixtureLevel='%s'; $fixtureSid='%s'; $fixtureExecutable='%s'; $action='status'\n", test.logon, test.level, test.sid, test.executable)
			prefix += `
function Get-ScheduledTask {
    [CmdletBinding()] param([string]$TaskName,[string]$TaskPath)
    if ($TaskName -ne 'Zashboard Runtime Recorder' -or $TaskPath -ne '\') { throw 'Unexpected task' }
    $currentSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $id = if ($fixtureSid -eq 'current') { $currentSid } elseif ($currentSid -eq 'S-1-5-18') { 'S-1-5-19' } else { 'S-1-5-18' }
    $exe = if ($fixtureExecutable -eq 'owned') { Join-Path $env:LOCALAPPDATA 'zashboard-recorder\zashboard-recorder.exe' } else { 'foreign.exe' }
    $conf = Join-Path $env:APPDATA 'zashboard-recorder\config.json'
    [PSCustomObject]@{
        Principal=[PSCustomObject]@{UserId=$id; LogonType=$fixtureLogon; RunLevel=$fixtureLevel}
        Actions=@([PSCustomObject]@{Execute=$exe; Arguments=('serve --config "' + $conf + '"')})
        State='Ready'
    }
}
`
			units := utf16.Encode([]rune(prefix + windowsRecorderServiceScript))
			encoded := make([]byte, 0, len(units)*2)
			for _, r := range units {
				encoded = binary.LittleEndian.AppendUint16(encoded, r)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(encoded)).CombinedOutput()
			if err != nil {
				t.Fatalf("ownership fixture: %v: %s", err, out)
			}
			var observed struct {
				Owned bool
				Code  string
			}
			if err := json.Unmarshal(out, &observed); err != nil {
				t.Fatalf("fixture result: %v: %s", err, out)
			}
			wantCode := "ownership"
			if test.owned {
				wantCode = "ok"
			}
			if observed.Owned != test.owned || observed.Code != wantCode {
				t.Fatalf("ownership: %+v, expected owned=%v code=%s", observed, test.owned, wantCode)
			}
		})
	}
}
