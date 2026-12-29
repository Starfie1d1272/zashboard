package recorder

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const version = 1
const addr = "127.0.0.1:9877"

var validID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}$")

func ValidBackendID(id string) bool { return validID.MatchString(id) }

type Backend struct {
	ID          string   `json:"id"`
	URL         string   `json:"url"`
	Secret      string   `json:"secret,omitempty"`
	Read        string   `json:"readToken"`
	Receipt     string   `json:"receiptToken"`
	Aliases     []string `json:"controllerAliases,omitempty"`
	Connections bool     `json:"connections"`
	Origins     []string `json:"origins,omitempty"`
}
type Config struct {
	Version    int       `json:"version"`
	Listen     string    `json:"listen"`
	PublicBase string    `json:"publicBase,omitempty"`
	Collector  string    `json:"collector"`
	Interval   int       `json:"intervalSeconds"`
	Budget     int64     `json:"bytesPerBackend"`
	Backends   []Backend `json:"backends"`
}

func token() string {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func now() string                  { return timestamp(time.Now()) }
func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }
func date(s string) (string, error) {
	v, e := time.Parse(time.RFC3339Nano, s)
	if e != nil {
		return "", errors.New("invalid RFC3339 time")
	}
	return timestamp(v), nil
}
func safeURL(s string) (string, error) {
	u, e := url.Parse(s)
	if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("expected http(s) base URL without credentials, query or fragment")
	}
	u.Host = strings.ToLower(u.Host)
	if (u.Scheme == "http" && u.Port() == "80") || (u.Scheme == "https" && u.Port() == "443") {
		h := u.Hostname()
		if strings.Contains(h, ":") {
			h = "[" + h + "]"
		}
		u.Host = h
	}
	return strings.TrimRight(u.String(), "/"), nil
}
func browserOrigin(s string) bool {
	v, e := safeURL(s)
	u, _ := url.Parse(v)
	return e == nil && v == s && u.Path == "" && (u.Scheme == "https" || u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
}

// ConfiguredListen returns only the validated local service endpoint, never
// the private backend credentials. Missing config uses the Recorder default.
func ConfiguredListen(path string) (string, error) {
	c, e := readConfig(path)
	if os.IsNotExist(e) {
		return addr, nil
	}
	if e != nil {
		return "", e
	}
	return c.Listen, nil
}
func defaultPath() string {
	p, e := os.UserConfigDir()
	if e != nil {
		return ""
	}
	return filepath.Join(p, "zashboard-recorder", "config.json")
}
func validate(c Config) error {
	h, _, e := net.SplitHostPort(c.Listen)
	if c.Version != 1 || e != nil || !net.ParseIP(h).IsLoopback() || c.Interval < 1 || c.Interval > 3600 || c.Budget < 65536 || c.Budget > 1<<30 || len(c.Backends) > 32 || c.Collector == "" {
		return errors.New("invalid config version, loopback address, collector, sampling interval, budget or backend count")
	}
	if c.PublicBase != "" {
		b, e := safeURL(c.PublicBase)
		if e != nil || !strings.HasPrefix(b, "https://") {
			return errors.New("publicBase must be explicit HTTPS")
		}
	}
	ids, urls, keys := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, b := range c.Backends {
		u, e := safeURL(b.URL)
		if !validID.MatchString(b.ID) || e != nil || u != b.URL || ids[b.ID] || urls[u] || len(b.Read) < 32 || len(b.Receipt) < 32 || b.Read == b.Receipt || keys[b.Read] || keys[b.Receipt] {
			return errors.New("invalid or ambiguous backend identity or credentials")
		}
		for _, o := range b.Origins {
			if !browserOrigin(o) {
				return errors.New("invalid allowed origin")
			}
		}
		ids[b.ID] = true
		urls[u] = true
		for _, a := range b.Aliases {
			canonical, e := safeURL(a)
			if e != nil || canonical != a || urls[a] {
				return errors.New("invalid or ambiguous controller alias")
			}
			urls[a] = true
		}
		keys[b.Read] = true
		keys[b.Receipt] = true
	}
	return nil
}
func readConfig(path string) (Config, error) {
	var c Config
	b, e := os.ReadFile(path)
	if e == nil {
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		e = d.Decode(&c)
	}
	if e == nil {
		e = validate(c)
	}
	return c, e
}
func save(path string, c Config) error {
	if e := validate(c); e != nil {
		return e
	}
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	b, e := json.MarshalIndent(c, "", "  ")
	if e != nil {
		return e
	}
	return replace(path, append(b, '\n'))
}
func replace(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".recorder-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
func backend(c Config, id string) (Backend, error) {
	for _, b := range c.Backends {
		if b.ID == id {
			return b, nil
		}
	}
	return Backend{}, fmt.Errorf("unconfigured backend ID")
}
