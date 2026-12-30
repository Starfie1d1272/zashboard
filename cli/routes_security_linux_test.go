//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A real POSIX ACL and ordinary owner subprocess exercise the boundary used
// by Native provisioning, without requiring an external setfacl package or
// touching /etc/mihomo. Run explicitly as root on the disposable CI runner.
func fixtureNamedACL(t *testing.T, path, attribute string, uid uint32, permission uint16) {
	t.Helper()
	data := make([]byte, 4+5*8)
	binary.LittleEndian.PutUint32(data, 2)
	entries := []struct {
		tag, perm uint16
		id        uint32
	}{{1, 7, ^uint32(0)}, {2, permission, uid}, {4, 0, ^uint32(0)}, {16, permission, ^uint32(0)}, {32, 0, ^uint32(0)}}
	for i, e := range entries {
		at := 4 + i*8
		binary.LittleEndian.PutUint16(data[at:], e.tag)
		binary.LittleEndian.PutUint16(data[at+2:], e.perm)
		binary.LittleEndian.PutUint32(data[at+4:], e.id)
	}
	if e := unix.Setxattr(path, attribute, data, 0); e != nil {
		t.Fatal(e)
	}
}
func TestRouteNativeOwnerInboxLinux(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("run as root in an isolated test runner to verify user ACLs")
	}
	base, e := os.MkdirTemp("", "zashboard-route-owner-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(base)
	if e = os.Chmod(base, 0711); e != nil {
		t.Fatal(e)
	}
	const owner = uint32(65534)
	root := filepath.Join(base, "route-overrides")
	if e = os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"slots", "processing", "receipts", "requests"} {
		if e = os.Mkdir(filepath.Join(root, name), 0700); e != nil {
			t.Fatal(e)
		}
	}
	for _, name := range []string{"", "receipts"} {
		path := filepath.Join(root, name)
		fixtureNamedACL(t, path, "system.posix_acl_access", owner, 5)
		fixtureNamedACL(t, path, "system.posix_acl_default", owner, 4)
	}
	fixtureNamedACL(t, filepath.Join(root, "requests"), "system.posix_acl_access", owner, 7)
	m := routeFixtureManifest()
	candidate := []byte("fixture native config, cannot expose raw data\n")
	m.RenderedConfigSHA256 = routeDigest(candidate)
	for _, name := range []string{"config.yaml", "config.yaml.new"} {
		if e = os.WriteFile(filepath.Join(base, name), candidate, 0600); e != nil {
			t.Fatal(e)
		}
	}
	sidecar := filepath.Join(root, "processing", "manifest.input")
	data, _ := json.Marshal(m)
	if e = os.WriteFile(sidecar, data, 0600); e != nil {
		t.Fatal(e)
	}
	token := filepath.Join(root, "processing", "controller-token.input")
	if e = os.WriteFile(token, []byte("fixture-token"), 0600); e != nil {
		t.Fatal(e)
	}
	var out, errout bytes.Buffer
	a := application{out: &out, errout: &errout}
	if code := a.run(context.Background(), []string{"--json", "routes", "provision", "--native-root", root, "--owner", "65534", "--manifest", sidecar, "--controller-token-file", token}); code != 0 {
		t.Fatalf("provision: %s %s", out.String(), errout.String())
	}
	native, m, ce := routeOpenForUser(root)
	if ce != nil {
		t.Fatal(ce)
	}
	defer native.close()
	if e = native.verifyConfig(m, false); e != nil {
		t.Fatal(e)
	}
	// Matching staged bytes cannot authorize online mutations when active
	// config has changed; offline accepts only the separately checked candidate.
	if e = os.WriteFile(filepath.Join(base, "config.yaml"), []byte("different active config"), 0600); e != nil {
		t.Fatal(e)
	}
	if native.verifyConfig(m, false) == nil || native.verifyConfig(m, true) != nil {
		t.Fatal("active/staged digest boundary failed")
	}
	var mismatchOut, mismatchErr bytes.Buffer
	check := application{out: &mismatchOut, errout: &mismatchErr}
	if code := check.run(context.Background(), []string{"--json", "routes", "reconcile", "--native-root", root, "--online"}); code == 0 || !strings.Contains(mismatchOut.String(), "route_config_mismatch") {
		t.Fatalf("online mismatched config was not rejected: %s %s", mismatchOut.String(), mismatchErr.String())
	}
	if e = os.WriteFile(filepath.Join(base, "config.yaml"), candidate, 0600); e != nil {
		t.Fatal(e)
	}
	lock, e := native.lock()
	if e != nil {
		t.Fatal(e)
	}
	if other, e := native.lock(); e == nil {
		other.Close()
		t.Fatal("second lock was accepted")
	}
	lock.Close()
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	program := filepath.Join(base, "owner.test")
	raw, e := os.ReadFile(self)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(program, raw, 0755); e != nil {
		t.Fatal(e)
	}
	child := func(mode, id string) result {
		t.Helper()
		cmd := exec.Command(program, "-test.run", "^TestRouteOwnerChild$")
		cmd.Env = append(os.Environ(), "ZASHBOARD_ROUTE_OWNER_CHILD="+mode, "ZASHBOARD_ROUTE_OWNER_ROOT="+root, "ZASHBOARD_ROUTE_OWNER_ID="+id)
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: owner, Gid: owner, NoSetGroups: true}}
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("owner child %s: %v %s", mode, e, b)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "ROUTE_JSON:") {
				var r result
				if e = json.Unmarshal([]byte(strings.TrimPrefix(line, "ROUTE_JSON:")), &r); e != nil {
					t.Fatal(e)
				}
				return r
			}
		}
		t.Fatalf("owner child output: %s", b)
		return result{}
	}
	submitted := child("submit", "")
	if submitted.State != "accepted" {
		t.Fatalf("owner submit: %+v", submitted)
	}
	id := submitted.Data.(map[string]any)["requestId"].(string)
	b, e := native.claim(id)
	if e != nil {
		t.Fatal(e)
	}
	r, e := parseRouteRequest(b, m.Device, id, time.Now().UTC())
	if e != nil {
		t.Fatal(e)
	}
	if r.Domain != "owner-fixture.invalid" || r.Target == nil || r.Target.Node != "DIRECT" || r.ExpiresAt == nil {
		t.Fatalf("unexpected claimed request %+v", r)
	}
	state, e := native.readState(m)
	if e != nil {
		t.Fatal(e)
	}
	if _, ce = state.plan(m, r); ce != nil {
		t.Fatal(ce)
	}
	if e = native.saveState(state); e != nil {
		t.Fatal(e)
	}
	// Preflight initially selected a valid target, but it disappears before
	// publication. Verified empty runtime/provider file must terminate the
	// request as suspended and let the ordinary owner remove the lease.
	ctrl := &routeFakeController{files: native, groups: map[string]routeGroupState{}, providers: map[string]routeRuleState{}}
	for _, slot := range m.Slots {
		ctrl.groups[slot.ID] = routeGroupState{"REJECT", []string{"REJECT"}}
		ctrl.providers[slot.ID] = routeRuleState{}
	}
	engine := routeEngine{files: native, controller: ctrl}
	if ce = routeCompletePending(native, engine, &state, m, context.Background()); ce != nil || state.Pending != nil || len(state.Leases) != 1 {
		t.Fatalf("suspension left blocking pending state: %v %+v", ce, state)
	}
	got := child("failed", id)
	if got.State != "failed" || got.Error == nil || got.Error.Code != "route_target_suspended" {
		t.Fatalf("terminal suspended receipt: %+v", got)
	}
	removed := child("remove", "")
	if removed.State != "accepted" {
		t.Fatalf("owner remove: %+v", removed)
	}
	removeID := removed.Data.(map[string]any)["requestId"].(string)
	b, e = native.claim(removeID)
	if e != nil {
		t.Fatal(e)
	}
	remove, e := parseRouteRequest(b, m.Device, removeID, time.Now().UTC())
	if e != nil {
		t.Fatal(e)
	}
	if _, ce = state.plan(m, remove); ce != nil {
		t.Fatal(ce)
	}
	if e = native.saveState(state); e != nil {
		t.Fatal(e)
	}
	if ce = routeCompletePending(native, engine, &state, m, context.Background()); ce != nil || state.Pending != nil || len(state.Leases) != 0 {
		t.Fatalf("remove after suspension: %v %+v", ce, state)
	}
	if got = child("receipt", removeID); got.State != "verified" {
		t.Fatalf("owner remove receipt: %+v", got)
	}

	missing := child("unknown", strings.Repeat("f", 32))
	if missing.State != "unknown" {
		t.Fatalf("unseen receipt falsely accepted: %+v", missing)
	}
	// A user-created symlink to credential input isn't claimed or read.
	bad := strings.Repeat("d", 32)
	child("link", bad)
	if _, e = native.claim(bad); e == nil {
		t.Fatal("claimed an untrusted symlink")
	}
	if _, e = os.Lstat(filepath.Join(root, "processing", "req-"+bad+".json")); !os.IsNotExist(e) {
		t.Fatal("symlink moved into processing")
	}
}
func TestRouteOwnerChild(t *testing.T) {
	mode := os.Getenv("ZASHBOARD_ROUTE_OWNER_CHILD")
	if mode == "" {
		t.Skip("invoked by root ACL fixture only")
	}
	root := os.Getenv("ZASHBOARD_ROUTE_OWNER_ROOT")
	id := os.Getenv("ZASHBOARD_ROUTE_OWNER_ID")
	for _, name := range []string{"manifest.json", "state.json", "controller-token"} {
		f, e := os.OpenFile(filepath.Join(root, name), os.O_WRONLY, 0)
		if e == nil {
			f.Close()
			t.Fatalf("owner could write protected %s", name)
		}
	}
	if _, e := os.ReadFile(filepath.Join(root, "controller-token")); e == nil {
		t.Fatal("owner could read private token")
	}
	var out, errout bytes.Buffer
	a := application{out: &out, errout: &errout}
	var args []string
	switch mode {
	case "submit":
		args = []string{"--json", "--timeout", "100ms", "routes", "add", "owner-fixture.invalid", "--match", "exact", "--node", "DIRECT", "--ttl", "1h", "--native-root", root}
	case "remove":
		args = []string{"--json", "--timeout", "100ms", "routes", "remove", "owner-fixture.invalid", "--match", "exact", "--native-root", root}
	case "receipt", "unknown", "failed":
		args = []string{"--json", "routes", "receipt", id, "--native-root", root}
	case "link":
		if e := os.Symlink(filepath.Join(root, "controller-token"), filepath.Join(root, "requests", "req-"+id+".json")); e != nil {
			t.Fatal(e)
		}
		fmt.Println("ROUTE_JSON:{\"state\":\"verified\"}")
		return
	default:
		t.Fatal("unknown fixture child mode")
	}
	wantCode := 0
	if mode == "unknown" {
		wantCode = 4
	}
	if mode == "failed" {
		wantCode = 1
	}
	if code := a.run(context.Background(), args); code != wantCode {
		t.Fatalf("owner command %d: %s %s", code, out.String(), errout.String())
	}
	fmt.Printf("ROUTE_JSON:%s", out.String())
}
