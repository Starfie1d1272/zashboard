package recorder

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Read-side CLI uses the same scoped HTTP interface as the dashboard.
// No Controller credentials, history files, or service-manager mutations.
type recorderReadClient struct {
	base, id, token    string
	expectedController string
}

type cliFailure struct {
	Code    int
	Message string
}

func (e *cliFailure) Error() string { return e.Message }

func makeReadClient(configPath string, explicitConfig bool, remote, tokenEnv, id string) (recorderReadClient, error) {
	if !validID.MatchString(id) {
		return recorderReadClient{}, errors.New("invalid stable backend ID")
	}
	if remote == "" {
		if tokenEnv != "" {
			return recorderReadClient{}, errors.New("--token-env requires --url")
		}
		c, e := readConfig(configPath)
		if e != nil {
			return recorderReadClient{}, e
		}
		b, e := backend(c, id)
		if e != nil {
			return recorderReadClient{}, e
		}
		return recorderReadClient{"http://" + c.Listen, id, b.Read, b.URL}, nil
	}
	if explicitConfig {
		return recorderReadClient{}, errors.New("--url is mutually exclusive with --config")
	}
	v, e := safeURL(remote)
	if e != nil {
		return recorderReadClient{}, e
	}
	parsed, _ := url.Parse(v)
	if parsed.Scheme != "https" && parsed.Hostname() != "localhost" && !net.ParseIP(parsed.Hostname()).IsLoopback() {
		return recorderReadClient{}, errors.New("remote read tokens require HTTPS")
	}
	t := os.Getenv(tokenEnv)
	if t == "" {
		return recorderReadClient{}, errors.New("read token environment variable missing")
	}
	return recorderReadClient{v, id, t, ""}, nil
}

func (c recorderReadClient) get(endpoint string, q url.Values, out io.Writer) error {
	req, e := http.NewRequest(http.MethodGet, c.base+"/v1/backends/"+c.id+"/"+endpoint+"?"+q.Encode(), nil)
	if e != nil {
		return errors.New("invalid request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, e := transport.Do(req)
	if e != nil {
		return errors.New("recorder unreachable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("recorder returned HTTP %d", res.StatusCode)
	}
	// The Recorder bounds history pages, but an incompatible remote endpoint
	// must not silently stream unbounded data or truncate a successful response.
	const maxResponse = 8 << 20
	body, e := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if e != nil {
		return e
	}
	if len(body) > maxResponse {
		return errors.New("recorder response exceeds CLI ceiling")
	}
	if !json.Valid(body) {
		return errors.New("invalid recorder JSON response")
	}
	_, e = out.Write(body)
	return e
}

func (c recorderReadClient) decode(endpoint string, q url.Values, v any) error {
	var w strings.Builder
	if e := c.get(endpoint, q, &w); e != nil {
		return e
	}
	return json.Unmarshal([]byte(w.String()), v)
}

type cliCoverage struct {
	LastPollAt            string            `json:"lastPollAt"`
	IntervalSeconds       int               `json:"intervalSeconds"`
	StorageError          bool              `json:"storageError"`
	DetailDroppedThrough  string            `json:"detailDroppedThrough"`
	SummaryDroppedThrough string            `json:"summaryDroppedThrough"`
	Streams               map[string]stream `json:"streams"`
	Retention             Data              `json:"retention,omitempty"`
}

type cliHistoryPage struct {
	Version    int               `json:"version"`
	Events     []json.RawMessage `json:"events"`
	NextCursor string            `json:"nextCursor"`
	Coverage   cliCoverage       `json:"coverage"`
}

type cliCapabilities struct {
	Version           int      `json:"version"`
	BackendID         string   `json:"backendId"`
	ControllerURL     string   `json:"controllerUrl"`
	ControllerAliases []string `json:"controllerAliases"`
	Collector         string   `json:"collector"`
	IntervalSeconds   int      `json:"intervalSeconds"`
	Connections       bool     `json:"connections"`
	Receipt           bool     `json:"receipt"`
	Overview          bool     `json:"overview"`
	Build             Data     `json:"build,omitempty"`
}

type cliStatus struct {
	Version      int              `json:"version"`
	BackendID    string           `json:"backendId"`
	State        string           `json:"state"`
	Reason       string           `json:"reason,omitempty"`
	Capabilities *cliCapabilities `json:"capabilities,omitempty"`
	Coverage     *cliCoverage     `json:"coverage,omitempty"`
}

func (c recorderReadClient) status(at time.Time) cliStatus {
	s := cliStatus{Version: 1, BackendID: c.id, State: "unavailable"}
	var caps cliCapabilities
	if e := c.decode("capabilities", nil, &caps); e != nil {
		s.Reason = e.Error()
		return s
	}
	if caps.Version != 1 || caps.BackendID != c.id || (caps.IntervalSeconds < 1 || caps.IntervalSeconds > 3600) {
		s.Reason = "incompatible capabilities"
		return s
	}
	s.Capabilities = &caps
	if c.expectedController != "" && caps.ControllerURL != c.expectedController {
		s.Reason = "controller_binding_mismatch"
		return s
	}
	var p cliHistoryPage
	if e := c.decode("history", url.Values{"limit": {"1"}}, &p); e != nil {
		s.Reason = e.Error()
		return s
	}
	if p.Version != 1 {
		s.Reason = "incompatible history response"
		return s
	}
	s.Coverage = &p.Coverage
	if p.Coverage.StorageError {
		s.State = "degraded"
		s.Reason = "storage_error"
		return s
	}
	latest, e := time.Parse(time.RFC3339Nano, p.Coverage.LastPollAt)
	// Polling is sequential, with up to four eight-second requests. Grace
	// includes that maximum request time and two poll intervals.
	grace := time.Duration(2*caps.IntervalSeconds+40) * time.Second
	if e != nil || at.Sub(latest) > grace || latest.After(at.Add(grace)) {
		s.State = "degraded"
		s.Reason = "poll_not_fresh"
		return s
	}
	for _, name := range []string{"version", "proxies", "providers", "connections"} {
		if name == "connections" && !caps.Connections {
			continue
		}
		if v := p.Coverage.Streams[name]; v.State != "ok" {
			s.State = "degraded"
			s.Reason = "incomplete_controller_coverage"
			return s
		}
	}
	if v := p.Coverage.Streams["health-retention"]; v.State == "partial" {
		s.State = "degraded"
		s.Reason = "partial_health_retention"
		return s
	}
	if v := p.Coverage.Streams["journal"]; v.State == "partial" && v.At >= p.Coverage.LastPollAt {
		s.State = "degraded"
		s.Reason = "partial_journal_coverage"
		return s
	}
	s.State = "healthy"
	return s
}

// Query all pages inside a fixed observation-time window, one event per line.
// Completion is signalled by exit zero; errors leave only the emitted prefix.
func (c recorderReadClient) queryAll(q url.Values, out io.Writer) error {
	if q.Get("to") == "" {
		q.Set("to", now())
	}
	prev := q.Get("cursor")
	last := prev
	var detail, summary string
	first := true
	for {
		var wire struct {
			Version    int                `json:"version"`
			Events     *[]json.RawMessage `json:"events"`
			NextCursor *string            `json:"nextCursor"`
			Coverage   *json.RawMessage   `json:"coverage"`
		}
		if e := c.decode("history", q, &wire); e != nil {
			return e
		}
		if wire.Events == nil || wire.NextCursor == nil || wire.Coverage == nil {
			return errors.New("malformed or incomplete history page")
		}
		var cov cliCoverage
		var required map[string]json.RawMessage
		if e := json.Unmarshal(*wire.Coverage, &required); e != nil {
			return errors.New("invalid history coverage")
		}
		for _, field := range []string{"lastPollAt", "storageError", "detailDroppedThrough", "summaryDroppedThrough", "streams"} {
			if raw, ok := required[field]; !ok || bytes.Equal(raw, []byte("null")) {
				return errors.New("missing history coverage field")
			}
		}
		if e := json.Unmarshal(*wire.Coverage, &cov); e != nil {
			return errors.New("invalid history coverage")
		}
		p := cliHistoryPage{wire.Version, *wire.Events, *wire.NextCursor, cov}
		if p.Version != 1 {
			return errors.New("incompatible history response")
		}
		if p.Coverage.StorageError {
			return errors.New("journal storage error")
		}
		if first {
			detail, summary = p.Coverage.DetailDroppedThrough, p.Coverage.SummaryDroppedThrough
			first = false
		} else if detail != p.Coverage.DetailDroppedThrough || summary != p.Coverage.SummaryDroppedThrough {
			return errors.New("history retention changed during pagination; emitted prefix is incomplete")
		}
		for _, v := range p.Events {
			var event struct {
				ID       string                     `json:"id"`
				Backend  string                     `json:"backendId"`
				Observed string                     `json:"observedAt"`
				Kind     string                     `json:"kind"`
				At       string                     `json:"at"`
				Source   string                     `json:"source"`
				Data     map[string]json.RawMessage `json:"data"`
			}
			if e := json.Unmarshal(v, &event); e != nil || event.ID == "" || event.Backend != c.id || event.Kind == "" || event.Source == "" || event.Data == nil {
				return errors.New("malformed history event or wrong backend")
			}
			at, e := date(event.Observed)
			if e != nil || at != event.Observed {
				return errors.New("invalid observation time")
			}
			if _, e := date(event.At); e != nil {
				return errors.New("invalid event time")
			}
			lower, upper := q.Get("from"), q.Get("to")
			if lower != "" {
				lower, e = date(lower)
				if e != nil {
					return e
				}
			}
			if upper != "" {
				upper, e = date(upper)
				if e != nil {
					return e
				}
			}
			key := event.Observed + "~" + event.ID
			if (last != "" && key >= last) || (lower != "" && at < lower) || (upper != "" && at > upper) {
				return errors.New("history order or window changed during pagination")
			}
			last = key
			var compact bytes.Buffer
			if e := json.Compact(&compact, v); e != nil {
				return e
			}
			if _, e := fmt.Fprintf(out, "%s\n", compact.Bytes()); e != nil {
				return e
			}
		}
		if p.NextCursor == "" {
			return nil
		}
		if len(p.Events) == 0 || p.NextCursor != last || p.NextCursor == prev || (prev != "" && p.NextCursor >= prev) {
			return errors.New("recorder cursor did not advance")
		}
		prev = p.NextCursor
		q.Set("cursor", prev)
	}
}

func agentReadCommand(args []string, out io.Writer) error {
	command := args[0]
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(out)
	p := f.String("config", defaultPath(), "local private Recorder configuration")
	id := f.String("id", "", "stable backend ID (required for remote; local status checks all by default)")
	remote := f.String("url", "", "remote Recorder base, HTTPS or loopback")
	token := f.String("token-env", "", "environment variable containing scoped read token")
	var provider, target, asOf string
	fresh := 300
	if command == "diagnose" {
		f.StringVar(&provider, "provider", "", "provider display name")
		f.StringVar(&target, "target", "", "exact observed probe URL")
		f.StringVar(&asOf, "as-of", "", "RFC3339 diagnostic upper bound")
		f.IntVar(&fresh, "fresh-seconds", 300, "diagnostic freshness window in seconds")
	}
	if e := f.Parse(args[1:]); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil
		}
		return e
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	explicit := false
	f.Visit(func(x *flag.Flag) {
		if x.Name == "config" {
			explicit = true
		}
	})
	if command == "diagnose" || command == "capabilities" || command == "overview" {
		c, e := makeReadClient(*p, explicit, *remote, *token, *id)
		if e != nil {
			return e
		}
		if command != "diagnose" {
			return c.get(command, nil, out)
		}
		if provider == "" || target == "" || fresh < 1 || fresh > 86400 {
			return errors.New("diagnose requires --provider, --target and valid --fresh-seconds")
		}
		q := url.Values{"provider": {provider}, "target": {target}, "freshSeconds": {fmt.Sprint(fresh)}}
		if asOf != "" {
			s, e := date(asOf)
			if e != nil {
				return e
			}
			q.Set("asOf", s)
		}
		return c.get("diagnostics", q, out)
	}
	var clients []recorderReadClient
	if *id == "" && *remote == "" {
		if *token != "" {
			return errors.New("--token-env requires --url")
		}
		c, e := readConfig(*p)
		if e != nil {
			return e
		}
		for _, b := range c.Backends {
			clients = append(clients, recorderReadClient{"http://" + c.Listen, b.ID, b.Read, b.URL})
		}
	} else {
		c, e := makeReadClient(*p, explicit, *remote, *token, *id)
		if e != nil {
			return e
		}
		clients = append(clients, c)
	}
	results := make([]cliStatus, 0, len(clients))
	healthy := len(clients) > 0
	operational := healthy
	for _, c := range clients {
		s := c.status(time.Now())
		results = append(results, s)
		healthy = healthy && s.State == "healthy"
		operational = operational && (s.State == "healthy" || s.Reason == "incomplete_controller_coverage" || s.Reason == "partial_health_retention" || s.Reason == "partial_journal_coverage")
	}
	if e := json.NewEncoder(out).Encode(Data{"version": 1, "healthy": healthy, "operational": operational, "backends": results}); e != nil {
		return e
	}
	if !healthy {
		return &cliFailure{3, "one or more configured backends are unavailable or degraded"}
	}
	return nil
}
