package recorder

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

func configSummary(c Config) Data {
	backends := make([]Data, 0, len(c.Backends))
	for _, b := range c.Backends {
		backends = append(backends, Data{"id": b.ID, "controllerUrl": b.URL, "controllerAliases": b.Aliases, "origins": b.Origins, "connections": b.Connections, "controllerAuthenticated": b.Secret != ""})
	}
	return Data{"version": c.Version, "collector": c.Collector, "listen": c.Listen, "publicBase": c.PublicBase, "intervalSeconds": c.Interval, "bytesPerBackend": c.Budget, "backends": backends}
}

func configCommand(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, e := fmt.Fprintln(out, "config list | check | set | revoke | remove; use config ACTION --help")
		return e
	}
	action := args[0]
	f := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	f.SetOutput(out)
	p := f.String("config", defaultPath(), "private Recorder configuration")
	id := f.String("id", "", "stable backend ID")
	interval := f.Int("interval", 0, "sampling interval seconds")
	budget := f.Int64("budget", 0, "physical journal bytes per backend")
	connections := f.Bool("connections", false, "record authorized connection metadata")
	sec := f.String("secret-env", "", "environment variable containing replacement Controller secret")
	origin := f.String("origin", "", "exact origin to revoke")
	alias := f.String("controller-alias", "", "exact alias to revoke")
	if e := f.Parse(args[1:]); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil
		}
		return e
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	c, e := readConfig(*p)
	if e != nil {
		return e
	}
	if action == "list" || action == "check" {
		unexpected := false
		f.Visit(func(v *flag.Flag) {
			if v.Name != "config" {
				unexpected = true
			}
		})
		if unexpected {
			return errors.New("unrelated configuration flags")
		}
		return json.NewEncoder(out).Encode(configSummary(c))
	}
	if action != "set" && action != "remove" && action != "revoke" {
		return errors.New("unknown config action")
	}
	// All offline configuration changes are serialized, including concurrent
	// CLI mutation once the entrypoint uses this same lock.
	lock, e := configLock(*p)
	if e != nil {
		return e
	}
	defer lock.Close()
	c, e = readConfig(*p)
	if e != nil {
		return e
	}
	originalBudget := c.Budget
	changed := false
	has := map[string]bool{}
	f.Visit(func(v *flag.Flag) { has[v.Name] = true })
	if *id != "" && !validID.MatchString(*id) {
		return errors.New("invalid stable backend ID")
	}
	index := -1
	for i, b := range c.Backends {
		if b.ID == *id {
			index = i
			break
		}
	}
	if *id != "" && index < 0 {
		if action == "remove" && !has["interval"] && !has["budget"] && !has["connections"] && !has["secret-env"] && !has["origin"] && !has["controller-alias"] {
			if e = os.Remove(grantPath(*p, *id)); e != nil && !os.IsNotExist(e) {
				return e
			}
			return json.NewEncoder(out).Encode(Data{"version": 1, "changed": false, "restartRequired": false, "configuration": configSummary(c)})
		}
		return errors.New("unknown backend")
	}
	if action == "set" {
		if has["origin"] || has["controller-alias"] {
			return errors.New("use config revoke for origins/aliases")
		}
		if has["interval"] {
			changed = changed || c.Interval != *interval
			c.Interval = *interval
		}
		if has["budget"] {
			changed = changed || c.Budget != *budget
			c.Budget = *budget
		}
		if has["connections"] || has["secret-env"] {
			if index < 0 {
				return errors.New("--id is required for backend settings")
			}
			if has["connections"] {
				changed = changed || c.Backends[index].Connections != *connections
				c.Backends[index].Connections = *connections
			}
			if has["secret-env"] {
				v, ok := os.LookupEnv(*sec)
				if !ok {
					return errors.New("secret environment variable is missing")
				}
				changed = changed || c.Backends[index].Secret != v
				c.Backends[index].Secret = v
			}
		}
	} else {
		if index < 0 {
			return errors.New("--id is required")
		}
		if has["interval"] || has["budget"] || has["connections"] || has["secret-env"] {
			return errors.New("unrelated configuration flags")
		}
		if action == "remove" {
			if has["origin"] || has["controller-alias"] {
				return errors.New("unrelated revocation flags")
			}
			c.Backends = append(c.Backends[:index], c.Backends[index+1:]...)
			changed = true
		} else {
			if !has["origin"] && !has["controller-alias"] {
				return errors.New("provide --origin or --controller-alias")
			}
			b := &c.Backends[index]
			if has["origin"] {
				if !browserOrigin(*origin) {
					return errors.New("invalid origin")
				}
				n := slices.DeleteFunc(b.Origins, func(x string) bool { return x == *origin })
				changed = changed || len(n) != len(b.Origins)
				b.Origins = n
			}
			if has["controller-alias"] {
				v, e := safeURL(*alias)
				if e != nil {
					return e
				}
				n := slices.DeleteFunc(b.Aliases, func(x string) bool { return x == v })
				changed = changed || len(n) != len(b.Aliases)
				b.Aliases = n
			}
		}
	}
	if action == "remove" || action == "revoke" {
		if e = os.Remove(grantPath(*p, *id)); e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	if changed {
		if c.Budget < originalBudget {
			dir := filepath.Join(filepath.Dir(*p), "history")
			if e = os.MkdirAll(dir, 0700); e != nil {
				return e
			}
			var locks []*os.File
			defer func() {
				for _, l := range locks {
					l.Close()
				}
			}()
			for _, b := range c.Backends {
				l, e := lockJournal(filepath.Join(dir, b.ID+".lock"))
				if e != nil {
					return errors.New("stop Recorder before lowering the journal budget")
				}
				locks = append(locks, l)
			}
		}
		// Lowering an active budget below existing storage would prevent startup.
		// Validation is nonmutating; intentional retention changes require an
		// explicit offline operation rather than silently dropping history.
		for _, b := range c.Backends {
			path := filepath.Join(filepath.Dir(*p), "history", b.ID+".journal")
			var retained int64
			if st, e := os.Stat(path); e == nil {
				retained = st.Size()
			} else if !os.IsNotExist(e) {
				return e
			}
			segments, e := listSegments(path, b.ID)
			if e != nil {
				return e
			}
			for _, m := range segments {
				retained += m.Size + m.IndexBytes
			}
			if retained+supportBytes(path) > c.Budget {
				return errors.New("new budget is smaller than retained journal")
			}
		}
		if e = save(*p, c); e != nil {
			return e
		}
	}
	return json.NewEncoder(out).Encode(Data{"version": 1, "changed": changed, "restartRequired": changed, "configuration": configSummary(c)})
}

func offlineCheckCommand(args []string, out io.Writer) error {
	action := args[0]
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	f.SetOutput(out)
	p := f.String("config", defaultPath(), "private Recorder config")
	id := f.String("id", "", "stable backend ID")
	if e := f.Parse(args[1:]); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil
		}
		return e
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	c, e := readConfig(*p)
	if e != nil {
		return e
	}
	b, e := backend(c, *id)
	if e != nil {
		return e
	}
	dir := filepath.Join(filepath.Dir(*p), "history")
	lock, e := lockJournal(filepath.Join(dir, b.ID+".lock"))
	if e != nil {
		return e
	}
	defer lock.Close()
	path := filepath.Join(dir, b.ID+".journal")
	old := filepath.Join(dir, b.ID+".jsonl")
	// Match journal authority before examining data, never disclose event data.
	marker := filepath.Join(dir, b.ID+".authority")
	if raw, e := os.ReadFile(marker); e == nil && string(raw) != b.URL {
		return errors.New("journal authority mismatch")
	} else if e != nil && !os.IsNotExist(e) {
		return e
	}
	result := Data{"version": 1, "id": b.ID, "budget": c.Budget}
	if src, e := os.Open(path); e == nil {
		defer src.Close()
		ident, e := journalIdentity(src)
		if e != nil {
			return e
		}
		if e = validateLegacy(old, ident); e != nil {
			return e
		}
		count := 0
		frames, size, e := scanFrames(src, b.ID, false, func(row) error { count++; return nil })
		if e != nil {
			return e
		}
		segments, e := listSegments(path, b.ID)
		if e != nil {
			return e
		}
		frameCount := len(frames)
		for _, m := range segments {
			f, e := os.Open(segmentPath(path+".segments", m.Seq))
			if e != nil {
				return e
			}
			segmentIdentity, e := journalIdentity(f)
			if e != nil || segmentIdentity != ident {
				f.Close()
				return errors.New("segment journal identity mismatch")
			}
			fs, n, e := scanFrames(f, b.ID, false, func(row) error { count++; return nil })
			f.Close()
			if e != nil {
				return e
			}
			frameCount += len(fs)
			size += n + m.IndexBytes
		}
		size += supportBytes(path)
		if size > c.Budget {
			return errors.New("journal exceeds configured budget")
		}
		result["segments"] = len(segments) + 1
		result["state"] = "verified"
		result["format"] = "journal"
		result["rows"] = count
		result["frames"] = frameCount
		result["bytes"] = size
		if action == "migration-check" {
			result["migrationRequired"] = false
		}
	} else if !os.IsNotExist(e) {
		return e
	} else {
		if action != "migration-check" {
			return errors.New("journal is not present; use migration-check for existing legacy input")
		}
		src, e := os.Open(old)
		if e != nil {
			return e
		}
		defer src.Close()
		st, e := src.Stat()
		if e != nil {
			return e
		}
		if st.Size() > 1<<30+(4<<20) {
			return errors.New("legacy journal exceeds migration safety ceiling")
		}
		before, e := fileSHA(old)
		if e != nil {
			return e
		}
		// Same raw frame boundaries, gzip writer and hard ceiling as actual
		// migration, but no candidate file is written or published.
		var raw bytes.Buffer
		br := bufio.NewReader(src)
		size := int64(journalHeaderSize)
		count := 0
		flush := func() error {
			n, e := writeFrame(io.Discard, raw.Bytes(), c.Budget-size)
			size += n
			raw.Reset()
			return e
		}
		for {
			line, e := readBoundedLine(br)
			if e == io.EOF && len(line) == 0 {
				break
			}
			if e != nil {
				return errors.New("incomplete or oversized legacy row")
			}
			if _, e = parseRow(line, b.ID); e != nil {
				return e
			}
			if raw.Len() > 0 && raw.Len()+len(line) > frameTarget {
				if e = flush(); e != nil {
					return e
				}
			}
			raw.Write(line)
			count++
		}
		if e = flush(); e != nil {
			return e
		}
		after, e := fileSHA(old)
		if e != nil {
			return e
		}
		if before != after {
			return errors.New("legacy journal changed during preflight")
		}
		if e = ensureScratch(dir, 2*c.Budget); e != nil {
			return e
		}
		result["state"] = "ready"
		result["migrationRequired"] = true
		result["format"] = "legacy"
		result["rows"] = count
		result["legacyBytes"] = st.Size()
		result["estimatedJournalBytes"] = size
		result["requiredFreeBytes"] = 2 * c.Budget
	}
	free, e := availableSpace(dir)
	if e != nil {
		return fmt.Errorf("disk space check failed: %w", e)
	}
	result["freeBytes"] = free
	return json.NewEncoder(out).Encode(result)
}
