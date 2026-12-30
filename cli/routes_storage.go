package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type routeRole uint8

const (
	routePrivate routeRole = iota
	routeRootDirectory
	routeReadOnly
	routeRequests
	routeOwnerRequest
	routeConfig
)

var errRouteRequestPublished = errors.New("route request publication durability unknown")

type routeFS struct {
	path  string
	root  *os.Root
	owner string
}

func defaultRouteRoot() (string, error) {
	switch runtime.GOOS {
	case "linux":
		return "/etc/mihomo/route-overrides", nil
	case "darwin":
		return "/Library/Application Support/mihomo/route-overrides", nil
	case "windows":
		return windowsRouteRoot()
	default:
		return "", errors.New("unsupported native route platform")
	}
}

func canonicalRouteRoot(path string) (string, error) {
	if path == "" {
		return defaultRouteRoot()
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != "route-overrides" {
		return "", errors.New("invalid native route root")
	}
	return path, nil
}

func openRouteFS(path, owner string) (*routeFS, error) {
	path, e := canonicalRouteRoot(path)
	if e != nil {
		return nil, e
	}
	if e = routeCheckAncestors(path); e != nil {
		return nil, e
	}
	info, e := os.Lstat(path)
	if e != nil || !info.IsDir() {
		return nil, errors.New("native route root is absent or unsafe")
	}
	r, e := os.OpenRoot(path)
	if e != nil {
		return nil, e
	}
	fs := &routeFS{path: path, root: r, owner: owner}
	if owner != "" {
		if e = fs.checkDirectories(); e != nil {
			r.Close()
			return nil, e
		}
	}
	return fs, nil
}

func (f *routeFS) close()                    { f.root.Close() }
func (f *routeFS) native(name string) string { return filepath.Join(f.path, filepath.FromSlash(name)) }
func (f *routeFS) checkDirectories() error {
	if !routeCheckAccess(f.path, f.owner, routeRootDirectory, true) {
		return errors.New("unsafe route root ACL")
	}
	for _, d := range []struct {
		name string
		role routeRole
	}{{"slots", routePrivate}, {"processing", routePrivate}, {"receipts", routeReadOnly}, {"requests", routeRequests}} {
		if d.role == routePrivate && !routePrivileged() {
			continue
		}
		info, e := f.root.Lstat(d.name)
		if e != nil || !info.IsDir() || !routeCheckAccess(f.native(d.name), f.owner, d.role, true) {
			return errors.New("unsafe native route directory")
		}
	}
	return nil
}

func (f *routeFS) read(name string, limit int, role routeRole) ([]byte, error) {
	info, e := f.root.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) || !routeCheckAccess(f.native(name), f.owner, role, false) {
		return nil, errors.New("unsafe native route file")
	}
	h, e := f.root.Open(name)
	if e != nil {
		return nil, e
	}
	defer h.Close()
	opened, e := h.Stat()
	if e != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("native route file changed")
	}
	b, e := io.ReadAll(io.LimitReader(h, int64(limit)+1))
	if e != nil || len(b) > limit {
		return nil, errors.New("native route file unreadable or too large")
	}
	return b, nil
}

func (f *routeFS) write(name string, b []byte, role routeRole) error {
	// Readable state and receipts must inherit the exact read ACL from their
	// owning Native-prepared directory. Private writes start in processing,
	// never in the root's read-ACL inheritance scope.
	if len(b) > routeStateLimit {
		return errors.New("route file size limit")
	}
	dir := filepath.ToSlash(filepath.Dir(name))
	if dir == "." {
		dir = ""
	}
	tempDir := dir
	if role == routePrivate {
		tempDir = "processing"
	}
	id, e := routeID()
	if e != nil {
		return e
	}
	temp := strings.TrimPrefix(tempDir+"/.write-"+id, "/")
	h, e := f.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer f.root.Remove(temp)
	_, e = h.Write(b)
	if e == nil {
		e = h.Sync()
	}
	if e == nil {
		e = routePrepareFile(h, f.native(temp), f.owner, role)
	}
	if e == nil {
		e = h.Sync()
	}
	ce := h.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if !routeCheckAccess(f.native(temp), f.owner, role, false) {
		return errors.New("native route temp ACL is unsafe")
	}
	if old, e := f.root.Lstat(name); e == nil {
		if !old.Mode().IsRegular() || !routeCheckAccess(f.native(name), f.owner, role, false) {
			return errors.New("unsafe existing route file")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if e = replaceState(f.native(temp), f.native(name)); e != nil {
		return e
	}
	if !routeCheckAccess(f.native(name), f.owner, role, false) {
		return errors.New("route file ACL changed after replacement")
	}
	dirName := f.path
	if dir != "" {
		dirName = f.native(dir)
	}
	return routeSyncDirectory(dirName)
}
func (f *routeFS) writeJSON(name string, value any, role routeRole) error {
	b, e := json.Marshal(value)
	if e != nil {
		return e
	}
	return f.write(name, append(b, '\n'), role)
}

// Only Native's fixed active/staged config paths are considered. The privileged
// reader never follows caller-selected paths, reads an unbounded config, or
// returns its contents (which can contain subscription and Controller secrets).
func (f *routeFS) verifyConfig(m routeManifest, staged bool) error {
	name := "config.yaml"
	if staged {
		name += ".new"
	}
	path := filepath.Join(filepath.Dir(f.path), name)
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > bodyLimit || !routeCheckAccess(path, m.Owner, routeConfig, false) {
		return errors.New("unsafe Native config")
	}
	h, e := os.Open(path)
	if e != nil {
		return e
	}
	defer h.Close()
	opened, e := h.Stat()
	if e != nil || !os.SameFile(info, opened) {
		return errors.New("Native config changed")
	}
	b, e := io.ReadAll(io.LimitReader(h, bodyLimit+1))
	if e != nil || len(b) > bodyLimit {
		return errors.New("Native config limit")
	}
	after, e := h.Stat()
	current, ce := os.Lstat(path)
	if e != nil || ce != nil || !os.SameFile(info, current) || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) || routeDigest(b) != m.RenderedConfigSHA256 {
		return errors.New("Native config digest mismatch")
	}
	return nil
}

func (f *routeFS) readManifest() (routeManifest, error) {
	var m routeManifest
	b, e := f.read("manifest.json", routeManifestLimit, routeReadOnly)
	if e != nil {
		return m, e
	}
	if e = strictRouteJSON(b, &m); e != nil {
		return m, e
	}
	if e = m.validate(true); e != nil {
		return m, e
	}
	if f.owner != "" && f.owner != m.Owner {
		return m, errors.New("route owner changed")
	}
	f.owner = m.Owner
	if e = f.checkDirectories(); e != nil {
		return m, e
	}
	// Recheck the same file under its now-known owner binding. No privileged
	// operation occurs until the tree and read ACL have been validated.
	if !routeCheckAccess(f.native("manifest.json"), m.Owner, routeReadOnly, false) {
		return m, errors.New("unsafe manifest ACL")
	}
	return m, nil
}
func (f *routeFS) readState(m routeManifest) (routeState, error) {
	var s routeState
	b, e := f.read("state.json", routeStateLimit, routeReadOnly)
	if e != nil {
		return s, e
	}
	if e = strictRouteJSON(b, &s); e != nil {
		return s, e
	}
	return s, s.validate(m)
}
func (f *routeFS) saveState(s routeState) error { return f.writeJSON("state.json", s, routeReadOnly) }
func (f *routeFS) lock() (*os.File, error) {
	path := f.native("state.lock")
	if info, e := f.root.Lstat("state.lock"); e == nil {
		if !info.Mode().IsRegular() || !routeCheckAccess(path, f.owner, routePrivate, false) {
			return nil, errors.New("unsafe route operation lock")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	} else {
		// First creation must never replace an existing lock inode. Publish a
		// private temporary inode with an atomic no-overwrite hard link.
		id, err := routeID()
		if err != nil {
			return nil, err
		}
		temp := "processing/.lock-" + id
		h, err := f.root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		defer f.root.Remove(temp)
		err = routePrepareFile(h, f.native(temp), f.owner, routePrivate)
		ce := h.Close()
		if err != nil || ce != nil {
			return nil, errors.New("cannot prepare route operation lock")
		}
		if err = f.root.Link(temp, "state.lock"); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if err = routeSyncDirectory(f.path); err != nil {
			return nil, err
		}
	}
	h, e := lockState(path)
	if e != nil {
		return nil, e
	}
	info, e := h.Stat()
	current, ce := f.root.Lstat("state.lock")
	if e != nil || ce != nil || !os.SameFile(info, current) || !routeCheckAccess(path, f.owner, routePrivate, false) {
		h.Close()
		return nil, errors.New("route lock changed")
	}
	return h, nil
}

func (f *routeFS) readReceipt(id string) (routeReceipt, error) {
	var r routeReceipt
	if !routeHex32.MatchString(id) {
		return r, errors.New("invalid route receipt identity")
	}
	b, e := f.read("receipts/req-"+id+".json", routeReceiptLimit, routeReadOnly)
	if e != nil {
		return r, e
	}
	if e = strictRouteJSON(b, &r); e != nil {
		return r, e
	}
	if r.SchemaVersion != routeSchema || r.RequestID != id || r.Data.TrafficVerified || !oneOf(r.State, "verified", "failed", "unknown") {
		return r, errors.New("invalid route receipt")
	}
	return r, nil
}
func (f *routeFS) writeReceipt(r routeReceipt) error {
	if !routeHex32.MatchString(r.RequestID) {
		return errors.New("invalid receipt identity")
	}
	return f.writeJSON("receipts/req-"+r.RequestID+".json", r, routeReadOnly)
}
func (f *routeFS) claim(id string) ([]byte, error) {
	if !routeHex32.MatchString(id) {
		return nil, errors.New("invalid request name")
	}
	name := "req-" + id + ".json"
	dst := "processing/" + name
	if _, e := f.root.Lstat(dst); errors.Is(e, os.ErrNotExist) {
		// Reject obvious non-files without moving an entire user-owned directory.
		// Recheck after claim because the owner can still replace the entry.
		source := "requests/" + name
		info, checkErr := f.root.Lstat(source)
		if checkErr != nil || !info.Mode().IsRegular() || info.Size() > routeMaxRequest || !routeCheckAccess(f.native(source), f.owner, routeOwnerRequest, false) {
			return nil, errors.New("unsafe route request entry")
		}
		// Rename the entry itself before inspection/open; a raced link will
		// fail the protected post-claim no-follow check.
		if e = f.root.Rename(source, dst); e != nil {
			return nil, e
		}
	} else if e != nil {
		return nil, e
	}
	return f.read(dst, routeMaxRequest, routeOwnerRequest)
}
func (f *routeFS) requestIDs(dir string) ([]string, error) {
	if dir != "requests" && dir != "processing" {
		return nil, errors.New("invalid route request directory")
	}
	h, e := f.root.Open(dir)
	if e != nil {
		return nil, e
	}
	defer h.Close()
	var ids []string
	// Bound work even if the user spams the request directory. Invalid names
	// never create paths outside the managed protocol.
	for scanned := 0; scanned < 2048; {
		names, e := h.Readdirnames(64)
		scanned += len(names)
		for _, name := range names {
			if strings.HasPrefix(name, "req-") && strings.HasSuffix(name, ".json") {
				id := strings.TrimSuffix(strings.TrimPrefix(name, "req-"), ".json")
				if routeHex32.MatchString(id) {
					ids = append(ids, id)
				}
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
	}
	return ids, nil
}
func (f *routeFS) removeClaim(id string) error {
	if !routeHex32.MatchString(id) {
		return errors.New("invalid claimed ID")
	}
	e := f.root.Remove("processing/req-" + id + ".json")
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	return e
}
func (f *routeFS) submit(r routeRequest) error {
	if !routeHex32.MatchString(r.RequestID) {
		return errors.New("invalid request identity")
	}
	b, e := json.Marshal(r)
	if e != nil || len(b) > routeMaxRequest {
		return errors.New("request exceeds size limit")
	}
	tmp := "requests/.write-" + r.RequestID
	h, e := f.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer f.root.Remove(tmp)
	_, e = h.Write(b)
	if e == nil {
		e = h.Sync()
	}
	ce := h.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if !routeCheckAccess(f.native(tmp), f.owner, routeOwnerRequest, false) {
		return errors.New("unsafe request file ownership")
	}
	dst := "requests/req-" + r.RequestID + ".json"
	if _, e = f.root.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
		return errors.New("request ID already exists")
	}
	if runtime.GOOS == "windows" {
		// The underlying native replacement uses MoveFileEx WRITE_THROUGH.
		// The destination is a freshly generated 128-bit owner request ID.
		e = replaceState(f.native(tmp), f.native(dst))
	} else {
		e = f.root.Rename(tmp, dst)
	}
	if e != nil {
		if _, observed := f.root.Lstat(dst); observed == nil {
			return errRouteRequestPublished
		}
		return e
	}
	if e = routeSyncDirectory(f.native("requests")); e != nil {
		return errRouteRequestPublished
	}
	return nil
}
