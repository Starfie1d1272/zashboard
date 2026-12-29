package recorder

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"syscall"
	"time"
)

// Run executes the original recorder command contract against its existing
// configuration, journal, and transport. Both executable entrypoints use it.
func Run(args []string, out io.Writer) error { return cmd(args, out) }

// ExitCode preserves legacy Recorder CLI exit semantics.
func ExitCode(e error) int {
	if e == nil {
		return 0
	}
	var failure *cliFailure
	if errors.As(e, &failure) {
		return failure.Code
	}
	return 1
}
func cmd(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		_, e := fmt.Fprintln(out, `zashboard-recorder: native runtime history CLI
Commands: init add config serve status doctor capabilities diagnose overview query verify migration-check export-legacy pair pair-status pair-cancel version
Use COMMAND --help for options. 'status' exits 3 on unavailable/degraded collection.`)
		return e
	}
	switch args[0] {
	case "status", "doctor", "capabilities", "diagnose", "overview":
		return agentReadCommand(args, out)
	case "config":
		return configCommand(args[1:], out)
	case "pair-cancel":
		return pairCancelCommand(args[1:], out)
	case "verify", "migration-check":
		return offlineCheckCommand(args, out)
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(out)
	p := f.String("config", defaultPath(), "private Recorder configuration")
	id := f.String("id", "", "stable backend ID")
	u := f.String("url", "", "Controller base (add), Recorder base (query)")
	sec := f.String("secret-env", "", "environment variable holding Controller secret")
	tok := f.String("token-env", "", "environment variable holding read-only token")
	connections := f.Bool("connections", false, "record connection metadata for the authorized device scope")
	alias := f.String("controller-alias", "", "explicit canonical Controller URL as seen by this dashboard")
	link := f.Bool("link", false, "return five-minute single-use authorization link")
	managedLink := f.Bool("managed-link", false, "return a managed local single-use authorization link")
	requestID := f.String("request-id", "", "managed pairing request ID")
	wait := f.Int("wait", 0, "wait for managed pairing confirmation, seconds")
	dashboard := f.String("dashboard", "", "dashboard URL, including its install path")
	origin := f.String("origin", "", "exact dashboard origin")
	kind := f.String("kind", "", "event kind")
	from := f.String("from", "", "RFC3339 start")
	to := f.String("to", "", "RFC3339 end")
	limit := f.Int("limit", 100, "page size")
	cur := f.String("cursor", "", "opaque next cursor")
	all := f.Bool("all", false, "stream all pages as JSONL within one fixed upper time bound")
	versionJSON := f.Bool("json", false, "machine-readable version and build metadata")
	aggregate := f.Bool("aggregate", false, "aggregate observed connection counter deltas for --from and --to")
	exportPath := f.String("output", "", "new offline JSONL export path (export-legacy)")
	filters := map[string]*string{}
	for _, key := range []string{"source", "group", "provider", "node", "target", "host", "connectionId", "chain", "providerChain", "rule", "rulePayload", "destinationIP", "process"} {
		filters[key] = f.String(key, "", "exact history filter")
	}
	budget := f.Int64("budget", 32<<20, "per backend storage ceiling in bytes")
	interval := f.Int("interval", 30, "passive poll interval, seconds")
	listen := f.String("listen", addr, "loopback listener")
	base := f.String("public-base", "", "explicit HTTPS reverse proxy endpoint of this Recorder")
	if e := f.Parse(args[1:]); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil
		}
		return e
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	if args[0] == "version" {
		if *versionJSON {
			return json.NewEncoder(out).Encode(buildMetadata())
		}
		fmt.Fprintln(out, "1.0.0 (protocol v1)")
		return nil
	}
	if args[0] == "init" {
		if e := os.MkdirAll(filepath.Dir(*p), 0700); e != nil {
			return e
		}
		lock, e := configLock(*p)
		if e != nil {
			return errors.New("configuration is busy")
		}
		defer lock.Close()
		if _, e := os.Stat(*p); e == nil {
			return errors.New("configuration already exists (not overwritten)")
		} else if !os.IsNotExist(e) {
			return e
		}
		host, _ := os.Hostname()
		return save(*p, Config{Version: 1, Collector: host, Listen: *listen, PublicBase: *base, Interval: *interval, Budget: *budget})
	}
	var c Config
	var e error
	if args[0] != "add" && args[0] != "pair" && args[0] != "pair-status" && args[0] != "query" && args[0] != "serve" {
		c, e = readConfig(*p)
		if e != nil {
			return e
		}
	}
	switch args[0] {
	case "add":
		lock, e := configLock(*p)
		if e != nil {
			return errors.New("configuration is busy")
		}
		defer lock.Close()
		c, e = readConfig(*p)
		if e != nil {
			return e
		}
		v, e := safeURL(*u)
		if e != nil {
			return e
		}
		if !validID.MatchString(*id) {
			return errors.New("invalid stable backend ID")
		}
		secret := ""
		if *sec != "" {
			var ok bool
			secret, ok = os.LookupEnv(*sec)
			if !ok || secret == "" {
				return errors.New("secret environment variable is missing")
			}
		}
		for _, b := range c.Backends {
			if b.ID == *id && b.URL == v {
				if (secret != "" && b.Secret != secret) || (*connections && !b.Connections) {
					return errors.New("existing binding differs; edit private configuration explicitly, then restart")
				}
				return nil
			}
			if b.URL == v || b.ID == *id {
				return errors.New("duplicate Controller or conflicting backend ID")
			}
		}
		c.Backends = append(c.Backends, Backend{ID: *id, URL: v, Secret: secret, Read: token(), Receipt: token(), Connections: *connections})
		return save(*p, c)
	case "pair":
		if *link && *managedLink {
			return errors.New("--link and --managed-link are mutually exclusive")
		}
		if !browserOrigin(*origin) {
			return errors.New("expected exact HTTPS or loopback origin")
		}
		lock, e := configLock(*p)
		if e != nil {
			return errors.New("pairing state is busy")
		}
		defer lock.Close()
		// Pairing may modify shared origins; read them again under the lock.
		c, e = readConfig(*p)
		if e != nil {
			return e
		}
		for i, b := range c.Backends {
			if b.ID != *id {
				continue
			}
			managedController := ""
			if *managedLink {
				if _, e = pairDashboard(*origin, *dashboard); e != nil {
					return e
				}
				managedController = b.URL
				if *alias != "" {
					managedController, e = safeURL(*alias)
					if e != nil {
						return e
					}
				}
				if !validManagedPair(c, b, *origin, managedController) {
					return errors.New("managed authorization requires the exact registered loopback Controller, Dashboard and Recorder")
				}
				if e := managedGrantAvailable(*p, b.ID); e != nil {
					return e
				}
			}
			changed := false
			if !slices.Contains(b.Origins, *origin) {
				b.Origins = append(b.Origins, *origin)
				changed = true
			}
			if *alias != "" {
				a, e := safeURL(*alias)
				if e != nil {
					return e
				}
				if a != b.URL && !slices.Contains(b.Aliases, a) {
					b.Aliases = append(b.Aliases, a)
					changed = true
				}
			}
			if changed {
				c.Backends[i] = b
				if e = save(*p, c); e != nil {
					return e
				}
			}
			if *link || *managedLink {
				v, e := pairLink(*p, c, b, *origin, *dashboard, managedController)
				if e != nil {
					return e
				}
				_, e = fmt.Fprintln(out, v)
				return e
			}
			return json.NewEncoder(out).Encode(pairingData(c, b))
		}
		return errors.New("unknown backend")
	case "pair-status":
		return pairStatus(*p, *id, *requestID, *wait, out)
	case "serve":
		return serve(*p)
	case "export-legacy":
		b, e := backend(c, *id)
		if e != nil {
			return e
		}
		if *exportPath == "" {
			return errors.New("--output is required; export never overwrites a file")
		}
		dir := filepath.Join(filepath.Dir(*p), "history")
		if e = exportLegacyJournal(dir, b, *exportPath); e != nil {
			return e
		}
		_, e = fmt.Fprintln(out, "Verified retained history exported; existing files unchanged.")
		return e
	case "query":
		suppliedConfig := false
		f.Visit(func(x *flag.Flag) {
			if x.Name == "config" {
				suppliedConfig = true
			}
		})
		client, e := makeReadClient(*p, suppliedConfig, *u, *tok, *id)
		if e != nil {
			return e
		}
		if *all && *aggregate {
			return errors.New("--all and --aggregate are mutually exclusive")
		}

		q := url.Values{}
		for k, s := range map[string]string{"kind": *kind, "from": *from, "to": *to, "limit": fmt.Sprint(*limit), "cursor": *cur} {
			if s != "" {
				q.Set(k, s)
			}
		}
		for k, value := range filters {
			if *value != "" {
				q.Set(k, *value)
			}
		}
		endpoint := "history"
		if *aggregate {
			endpoint = "aggregate"
			q.Del("limit")
		}
		if *all {
			return client.queryAll(q, out)
		}
		return client.get(endpoint, q, out)

	default:
		return errors.New("unknown command")
	}
}

var productVersion, productCommit string

// SetProductBuild attaches the unified executable's exact version identity.
// The standalone legacy wrapper leaves these values empty.
func SetProductBuild(version, commit string) { productVersion, productCommit = version, commit }

func buildMetadata() Data {
	d := Data{"version": "1.0.0", "protocolVersion": 1}
	if productVersion != "" && productCommit != "" {
		d["productVersion"] = productVersion
		d["productCommit"] = productCommit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, v := range info.Settings {
			switch v.Key {
			case "vcs.revision", "vcs.modified", "vcs.time", "GOOS", "GOARCH":
				d[v.Key] = v.Value
			}
		}
	}
	return d
}
func serve(path string) error {
	guard, e := configLock(path)
	if e != nil {
		return errors.New("configuration is busy")
	}
	defer func() {
		if guard != nil {
			guard.Close()
		}
	}()
	c, e := readConfig(path)
	if e != nil {
		return e
	}
	listener, e := net.Listen("tcp", c.Listen)
	if e != nil {
		return e
	}
	defer listener.Close()
	dir := filepath.Join(filepath.Dir(path), "history")
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	var locks []*os.File
	defer func() {
		for _, f := range locks {
			f.Close()
		}
	}()
	m := map[string]*history{}
	for _, b := range c.Backends {
		lock, e := lockJournal(filepath.Join(dir, b.ID+".lock"))
		if e != nil {
			return e
		}
		locks = append(locks, lock)
		h, e := openHistory(dir, b, c.Budget)
		if e != nil {
			return e
		}
		m[b.ID] = h
		cleanupJournalTemps(dir, b.ID)
	}
	guard.Close()
	guard = nil
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var wg sync.WaitGroup
	for _, b := range c.Backends {
		wg.Add(1)
		go func(b Backend) { defer wg.Done(); m[b.ID].run(ctx, b, c.Interval) }(b)
	}
	server := http.Server{Handler: service{c, path, m}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		<-ctx.Done()
		ctx2, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		server.Shutdown(ctx2)
	}()
	e = server.Serve(listener)
	cancel()
	wg.Wait()
	if e == http.ErrServerClosed {
		return nil
	}
	return e
}
