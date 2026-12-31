package recorder

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureAdminConfig(t *testing.T) (string, Config) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	c := Config{Version: 1, Listen: addr, Collector: "fixture", Interval: 30, Budget: 1 << 20, Backends: []Backend{{ID: "fixture", URL: "http://127.0.0.1:9090", Secret: "controller-private-secret", Read: strings.Repeat("r", 32), Receipt: strings.Repeat("s", 32), Connections: true, Origins: []string{"https://fixture.example"}}}}
	if e := save(path, c); e != nil {
		t.Fatal(e)
	}
	return path, c
}
func TestAgentConfigListsNoSecretsAndUpdatesIdempotently(t *testing.T) {
	path, c := fixtureAdminConfig(t)
	var out bytes.Buffer
	if e := configCommand([]string{"list", "--config", path}, &out); e != nil {
		t.Fatal(e)
	}
	for _, s := range []string{c.Backends[0].Secret, c.Backends[0].Read, c.Backends[0].Receipt} {
		if strings.Contains(out.String(), s) {
			t.Fatal("configuration leaked credential")
		}
	}
	args := []string{"set", "--config", path, "--id", "fixture", "--connections=false", "--interval", "60"}
	out.Reset()
	if e := configCommand(args, &out); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), `"changed":true`) {
		t.Fatal(out.String())
	}
	out.Reset()
	if e := configCommand(args, &out); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), `"changed":false`) {
		t.Fatal(out.String())
	}
	got, e := readConfig(path)
	if e != nil || got.Backends[0].Connections || got.Interval != 60 || got.Backends[0].Read != c.Backends[0].Read {
		t.Fatal("incorrect new configuration", e)
	}
	out.Reset()
	if e := configCommand([]string{"revoke", "--config", path, "--id", "fixture", "--origin", "https://fixture.example"}, &out); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), `"changed":true`) {
		t.Fatal(out.String())
	}
}
func TestAgentOfflineVerifyAndMigrationPreflight(t *testing.T) {
	path, c := fixtureAdminConfig(t)
	dir := filepath.Join(filepath.Dir(path), "history")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	h := &history{id: "fixture"}
	ts := now()
	r := h.event("health", ts, ts, "node", Data{"node": "node", "delayMs": 1, "success": true})
	old := filepath.Join(dir, "fixture.jsonl")
	original := append(encoded(r), '\n')
	if e := os.WriteFile(old, original, 0600); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	args := []string{"migration-check", "--config", path, "--id", "fixture"}
	if e := offlineCheckCommand(args, &out); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), `"migrationRequired":true`) || !strings.Contains(out.String(), `"rows":1`) {
		t.Fatal(out.String())
	}
	if _, e := os.Stat(filepath.Join(dir, "fixture.journal")); !os.IsNotExist(e) {
		t.Fatal("preflight published journal")
	}
	after, _ := os.ReadFile(old)
	if !bytes.Equal(after, original) {
		t.Fatal("preflight changed source")
	}
	if _, e := openHistory(dir, c.Backends[0], c.Budget); e != nil {
		t.Fatal(e)
	}
	args[0] = "verify"
	out.Reset()
	if e := offlineCheckCommand(args, &out); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), `"state":"verified"`) || !strings.Contains(out.String(), `"rows":1`) {
		t.Fatal(out.String())
	}
	lock, e := lockJournal(filepath.Join(dir, "fixture.lock"))
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Close()
	if e = offlineCheckCommand(args, &out); e == nil {
		t.Fatal("allowed offline verification with active lock")
	}
}

func TestAgentBudgetAndPendingGrantUseSharedLocks(t *testing.T) {
	path, c := fixtureAdminConfig(t)
	dir := filepath.Join(filepath.Dir(path), "history")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	lock, e := lockJournal(filepath.Join(dir, "fixture.lock"))
	if e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	args := []string{"set", "--config", path, "--budget", "65536"}
	e = configCommand(args, &out)
	lock.Close()
	if e == nil {
		t.Fatal("budget lowered underneath active writer")
	}
	got, _ := readConfig(path)
	if got.Budget != c.Budget {
		t.Fatal("budget changed despite locked writer")
	}
	out.Reset()
	if e = configCommand(args, &out); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(grantPath(path, "fixture"), []byte("pending"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = configCommand([]string{"revoke", "--config", path, "--id", "fixture", "--origin", "https://fixture.example"}, &out); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(grantPath(path, "fixture")); !os.IsNotExist(e) {
		t.Fatal("pending grant survived revocation")
	}
}

func TestLiveConfigChangeDoesNotInspectArchives(t *testing.T) {
	path, c := fixtureAdminConfig(t)
	dir := filepath.Join(filepath.Dir(path), "history")
	// A segment can disappear between directory listing and opening it
	// during rotation. A non-lowering config change has no reason to read
	// segment contents at all; simulate an unavailable archive entry.
	archive := filepath.Join(dir, c.Backends[0].ID+".journal.segments")
	if e := os.MkdirAll(archive, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(segmentPath(archive, 0), []byte("unavailable"), 0600); e != nil {
		t.Fatal(e)
	}
	lock, e := lockJournal(filepath.Join(dir, c.Backends[0].ID+".lock"))
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Close()
	var out bytes.Buffer
	if e = configCommand([]string{"set", "--config", path, "--interval", "60"}, &out); e != nil {
		t.Fatal("non-lowering config inspected archive", e)
	}
	if e = configCommand([]string{"set", "--config", path, "--budget", "65536"}, &out); e == nil {
		t.Fatal("lowering budget while writer locked accepted")
	}
}
