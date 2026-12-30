package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const nodeRequestHelp = `zashboard network request --node NAME --url URL [--method GET|HEAD] [--output NEW_FILE] [--provider NAME]
zashboard network download --node NAME --url URL --output NEW_FILE [--provider NAME]
Both: [--config LOCAL_PATH] [--mihomo LOCAL_BINARY] [--request-timeout 2m] [--max-bytes N] [--follow]

Use an authorized local Mihomo Native configuration and its existing cached nodes. For provider nodes, use the exact effective name returned by zashboard providers proxies show PROVIDER on the local Controller, including any configured name prefix/suffix or rename. A raw cache name may differ. A temporary loopback-only core with one pinned outlet handles this request; no active Controller, default route, group selection, or service is changed. Remote profiles cannot supply node credentials. No subscription refresh, alternate node retry, or background service. Existing output files are never overwritten. GET/HEAD only; redirects require --follow and use the same isolated node. The result distinguishes an observed matching connection chain from a verified exclusive config pin.`

type requestResponse struct {
	Node           string            `json:"node"`
	Provider       string            `json:"provider,omitempty"`
	Scope          string            `json:"scope"`
	Target         string            `json:"target"`
	Method         string            `json:"method"`
	CoreVersion    string            `json:"coreVersion,omitempty"`
	RouteEvidence  string            `json:"routeEvidence"`
	ObservedRoutes int               `json:"observedRoutes"`
	Requests       int               `json:"requests"`
	Status         int               `json:"httpStatus,omitempty"`
	FailureKind    string            `json:"failureKind,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Bytes          int64             `json:"bytes"`
	SHA256         string            `json:"sha256,omitempty"`
	Output         string            `json:"output,omitempty"`
	Body           string            `json:"body,omitempty"`
	BodyBase64     string            `json:"bodyBase64,omitempty"`
}

type localRequestCore struct {
	cmd     *exec.Cmd
	done    chan error
	control *controllerClient
	proxy   *url.URL
	version string
	node    string
	release func()
}

func requestRandom() (string, error) {
	var b [24]byte
	_, e := rand.Read(b[:])
	return hex.EncodeToString(b[:]), e
}

func nodeRequestDirectory() (string, *commandError) {
	s, e := localStore()
	if e != nil {
		return "", e
	}
	if err := stateDirectory(s.dir, true); err != nil {
		return "", failure("state_unavailable", statePathMessage(err, "Cannot prepare a private directory for the isolated core"))
	}
	d, err := os.MkdirTemp(s.dir, "node-request-")
	if err != nil {
		return "", failure("state_unavailable", "Cannot create the private isolated core directory")
	}
	if err = stateDirectory(d, false); err != nil {
		_ = os.Remove(d)
		return "", failure("state_unavailable", "Cannot verify private permissions of the isolated core directory")
	}
	return d, nil
}
func privateRequestFile(path string, data []byte) error {
	if e := os.WriteFile(path, data, 0600); e != nil {
		return e
	}
	info, e := os.Lstat(path)
	if e != nil || !privateStateFile(path, info) {
		return errors.New("private source file permissions not established")
	}
	return nil
}
func reserveRequestPorts() (net.Listener, net.Listener, error) {
	a, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return nil, nil, e
	}
	b, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		a.Close()
		return nil, nil, e
	}
	return a, b, nil
}
func (c *localRequestCore) close() error {
	if c.control != nil {
		c.control.http.CloseIdleConnections()
	}
	if c.release != nil {
		// Closing the private Windows Job Object already terminates the child.
		// Do not race an additional TerminateProcess against that termination.
		c.release()
		c.release = nil
		select {
		case <-c.done:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("isolated job did not exit")
		}
	}
	select {
	case <-c.done:
		return nil
	default:
	}
	if e := c.cmd.Process.Kill(); e != nil && !errors.Is(e, os.ErrProcessDone) {
		return e
	}
	select {
	case <-c.done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("isolated core did not exit")
	}
}
func startLocalRequestCore(ctx context.Context, dir, binary string, source selectedNodeSource) (*localRequestCore, *commandError) {
	a, b, e := reserveRequestPorts()
	if e != nil {
		return nil, failure("port_unavailable", "Cannot allocate temporary loopback ports")
	}
	defer a.Close()
	defer b.Close()
	proxyPort := a.Addr().(*net.TCPAddr).Port
	controllerPort := b.Addr().(*net.TCPAddr).Port
	secret, e := requestRandom()
	if e != nil {
		return nil, failure("random_unavailable", "Cannot create temporary Controller credential")
	}
	password, e := requestRandom()
	if e != nil {
		return nil, failure("random_unavailable", "Cannot create temporary proxy credential")
	}
	if source.ProviderCache != nil {
		if e = privateRequestFile(filepath.Join(dir, "provider-cache"), source.ProviderCache); e != nil {
			return nil, failure("state_unavailable", "Could not stage the selected provider's private cached file")
		}
	}
	cfg, e := yaml.Marshal(isolatedNodeConfig(source, proxyPort, controllerPort, secret, "zashboard-request:"+password))
	if e != nil {
		return nil, failure("config_invalid", "Cannot build isolated node configuration")
	}
	path := filepath.Join(dir, "config.yaml")
	if e = privateRequestFile(path, cfg); e != nil {
		return nil, failure("state_unavailable", "Cannot stage private isolated configuration")
	}
	cmd := exec.CommandContext(ctx, binary, "-d", dir, "-f", path)
	cmd.Dir = dir
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	protectedCoreChild(cmd)
	// The core binds its own ports. Verify the actual mixed-port readback before
	// making the request, so a failed bind cannot send it to an unrelated proxy.
	a.Close()
	b.Close()
	if e = cmd.Start(); e != nil {
		return nil, failure("core_start_failed", "Could not launch the isolated local Mihomo executable")
	}
	c := &localRequestCore{cmd: cmd, done: make(chan error, 1), proxy: &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort)), User: url.UserPassword("zashboard-request", password)}, node: source.Node}
	go func() { c.done <- cmd.Wait(); close(c.done) }()
	c.release, e = attachRequestCore(cmd)
	if e != nil {
		return c, failure("core_start_failed", "Could not establish isolated process lifetime protection")
	}
	client, ce := newController(profile{ID: "isolated-request", Endpoint: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(controllerPort)), Transport: "http"}, time.Second)
	if ce != nil {
		return c, ce
	}
	c.control = client
	client.token = secret
	readyCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for readyCtx.Err() == nil {
		select {
		case <-c.done:
			return c, failure("core_start_failed", "The isolated local Mihomo process exited before readiness")
		default:
		}
		v, err := maintenanceVersion(readyCtx, client)
		if err == nil {
			family, _, _ := coreUpdateSource(v)
			if family == "unknown" || coreVersionChannel(v) == "" {
				return c, unsupported("The isolated executable did not report a recognized Mihomo version")
			}
			var actual struct {
				MixedPort int    `json:"mixed-port"`
				Mode      string `json:"mode"`
				AllowLAN  bool   `json:"allow-lan"`
			}
			if client.request(readyCtx, http.MethodGet, []string{"configs"}, nil, nil, &actual) == nil && actual.MixedPort == proxyPort && actual.Mode == "rule" && !actual.AllowLAN {
				group, ge := readPolicyGroup(readyCtx, client, requestGroupName)
				if ge == nil && group.Type == "Selector" && group.All != nil && len(*group.All) == 1 && (*group.All)[0] == source.Node && group.Now != nil && *group.Now == source.Node && group.EmptyFallback != nil && *group.EmptyFallback == "REJECT" {
					// The parser may apply a dialer from the selected cached node itself.
					// Verify the isolated adapter, not merely its selector membership.
					path := []string{"proxies", source.Node}
					if source.Provider != "" {
						path = []string{"providers", "proxies", "request-provider", source.Node}
					}
					var adapter struct {
						Name        string  `json:"name"`
						DialerProxy *string `json:"dialer-proxy"`
					}
					if er := client.request(readyCtx, http.MethodGet, path, nil, nil, &adapter); er != nil || adapter.Name != source.Node || adapter.DialerProxy == nil {
						return c, unknown("node_not_pinned", "Could not verify the selected adapter's dialer dependency; no target request was made")
					}
					if *adapter.DialerProxy != "" {
						return c, unsupported("The selected cached node depends on another dialer-proxy; no target request was made")
					}
					c.version = v.Version
					return c, nil
				}
				if ge == nil && group.All != nil && len(*group.All) > 0 && ((*group.All)[0] == "REJECT" || len(*group.All) > 1) {
					return c, unknown("node_not_pinned", "The isolated selector did not resolve exactly the requested cached node. For a provider, verify the effective node name (including any rename) with zashboard providers proxies show PROVIDER on the local Controller; no target request was made")
				}
			}
		}
		select {
		case <-readyCtx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return c, unknown("core_not_ready", "Could not verify the exclusive node and loopback listener in the isolated core; no target request was made")
}

type observedRequestConnection struct {
	Chains   []string `json:"chains"`
	Metadata struct {
		SourceIP        string `json:"sourceIP"`
		SourcePort      string `json:"sourcePort"`
		Host            string `json:"host"`
		DestinationIP   string `json:"destinationIP"`
		DestinationPort string `json:"destinationPort"`
		InboundName     string `json:"inboundName"`
	} `json:"metadata"`
}

func requestDestinationPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
func matchesRequestConnection(entry observedRequestConnection, sourcePort string, target *url.URL) bool {
	m := entry.Metadata
	ip := net.ParseIP(m.SourceIP)
	if ip == nil || !ip.IsLoopback() || m.SourcePort != sourcePort || m.InboundName != "DEFAULT-MIXED" || m.DestinationPort != requestDestinationPort(target) {
		return false
	}
	targetHost := target.Hostname()
	if targetIP := net.ParseIP(targetHost); targetIP != nil {
		dest := net.ParseIP(m.DestinationIP)
		return (dest != nil && dest.Equal(targetIP)) || strings.EqualFold(m.Host, targetHost)
	}
	return strings.EqualFold(strings.TrimSuffix(m.Host, "."), strings.TrimSuffix(targetHost, "."))
}
func observeRequestRoute(ctx context.Context, c *localRequestCore, target *url.URL, source *atomic.Int64, cancel context.CancelFunc, done chan<- string) {
	state := "configured_pin_verified"
	defer func() { done <- state }()
	for ctx.Err() == nil {
		if port := source.Load(); port > 0 {
			var snap struct {
				Connections []observedRequestConnection `json:"connections"`
			}
			if c.control.request(ctx, http.MethodGet, []string{"connections"}, nil, nil, &snap) == nil {
				for _, conn := range snap.Connections {
					if !matchesRequestConnection(conn, strconv.FormatInt(port, 10), target) {
						continue
					}
					if len(conn.Chains) < 1 || conn.Chains[0] != c.node {
						state = "mismatch"
						cancel()
						return
					}
					state = "observed"
					return
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Millisecond):
		}
	}
}
func nodeRequestURL(raw string) (*url.URL, bool) {
	if len(raw) > 8192 || strings.ContainsAny(raw, "\r\n\x00") {
		return nil, false
	}
	u, e := url.Parse(raw)
	return u, e == nil && u.Hostname() != "" && oneOf(u.Scheme, "http", "https") && u.User == nil && u.Fragment == "" && u.Opaque == ""
}
func requestResponseHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for _, key := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified", "Content-Disposition", "Accept-Ranges"} {
		if value := h.Get(key); value != "" {
			out[key] = boundedNetworkText(value)
		}
	}
	if location := h.Get("Location"); location != "" {
		if u, ok := nodeRequestURL(location); ok {
			out["Location"] = u.Scheme + "://" + u.Host
		} else {
			out["Location"] = "[not included]"
		}
	}
	return out
}

// Categorize only typed pre-response errors. Never serialize the error chain:
// url.Error, proxy addresses and TLS details may contain private request data.
func requestFailureKind(err error) string {
	var dns *net.DNSError
	var timer net.Error
	var cert *tls.CertificateVerificationError
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var op *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &timer) && timer.Timeout():
		return "timeout"
	case errors.As(err, &cert), errors.As(err, &unknownCA), errors.As(err, &hostname), errors.As(err, &invalidCert):
		return "tls_certificate"
	case errors.As(err, &record), errors.As(err, &alert):
		return "tls"
	case errors.As(err, &op) && op.Op == "dial":
		// This reflects the observed transport dial, not an inferred remote
		// proxy-server or target failure.
		return "connect"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	default:
		return "unknown"
	}
}

func executePinnedHTTP(ctx context.Context, c *localRequestCore, method string, u *url.URL, follow bool, maxBytes int64, w io.Writer) (requestResponse, *commandError) {
	r := requestResponse{Node: c.node, Scope: "isolated-local-mihomo", Target: u.Scheme + "://" + u.Host, Method: method, CoreVersion: c.version, RouteEvidence: "configured_pin_verified"}
	for hop := 0; hop < 6; hop++ {
		var source atomic.Int64
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyURL(c.proxy)
		transport.DisableKeepAlives = true
		transport.DisableCompression = true
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != c.proxy.Host {
				return nil, errors.New("refusing a non-pinned transport destination")
			}
			conn, e := (&net.Dialer{}).DialContext(ctx, network, addr)
			if e == nil {
				if local, ok := conn.LocalAddr().(*net.TCPAddr); ok {
					source.Store(int64(local.Port))
				}
			}
			return conn, e
		}
		client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		obsCtx, stop := context.WithCancel(ctx)
		req, e := http.NewRequestWithContext(obsCtx, method, u.String(), nil)
		if e != nil {
			stop()
			transport.CloseIdleConnections()
			return r, usage("Invalid HTTP request URL")
		}
		req.Header.Set("User-Agent", "Zashboard-CLI")
		observed := make(chan string, 1)
		go observeRequestRoute(obsCtx, c, u, &source, stop, observed)
		resp, e := client.Do(req)
		r.Requests++
		if e != nil {
			stop()
			evidence := <-observed
			transport.CloseIdleConnections()
			if evidence == "mismatch" {
				r.RouteEvidence = "mismatch"
				return r, failure("route_mismatch", "Observed a connection using a different node; no output published")
			}
			r.FailureKind = requestFailureKind(e)
			return r, unknown("request_failed", "The selected node's HTTP request did not complete ("+r.FailureKind+"); no alternate node was attempted")
		}
		r.Status = resp.StatusCode
		r.Headers = requestResponseHeaders(resp.Header)
		next := false
		if follow && resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc, err := resp.Location()
			if err != nil {
				resp.Body.Close()
				stop()
				evidence := <-observed
				transport.CloseIdleConnections()
				if evidence == "mismatch" {
					r.RouteEvidence = "mismatch"
					return r, failure("route_mismatch", "Observed a connection using a different node; no output published")
				}
				return r, unknown("invalid_redirect", "Redirect target was not valid")
			}
			if _, ok := nodeRequestURL(loc.String()); !ok || (u.Scheme == "https" && loc.Scheme != "https") {
				resp.Body.Close()
				stop()
				evidence := <-observed
				transport.CloseIdleConnections()
				if evidence == "mismatch" {
					r.RouteEvidence = "mismatch"
					return r, failure("route_mismatch", "Observed a connection using a different node; no output published")
				}
				return r, failure("redirect_blocked", "Redirect was not a safe HTTP(S) URL")
			}
			u = loc
			next = true
		}
		if !next && resp.StatusCode >= 200 && resp.StatusCode < 300 && method != "HEAD" {
			if resp.ContentLength > maxBytes {
				resp.Body.Close()
				stop()
				evidence := <-observed
				transport.CloseIdleConnections()
				if evidence == "mismatch" {
					r.RouteEvidence = "mismatch"
					return r, failure("route_mismatch", "Observed a connection using a different node; no output published")
				}
				return r, failure("response_limit", "Response exceeds the byte budget; no output published")
			}
			hash := sha256.New()
			n, readErr := io.Copy(io.MultiWriter(w, hash), io.LimitReader(resp.Body, maxBytes+1))
			r.Bytes = n
			r.SHA256 = hex.EncodeToString(hash.Sum(nil))
			if readErr != nil || n > maxBytes || resp.ContentLength >= 0 && n != resp.ContentLength {
				resp.Body.Close()
				stop()
				evidence := <-observed
				transport.CloseIdleConnections()
				if evidence == "mismatch" {
					r.RouteEvidence = "mismatch"
					return r, failure("route_mismatch", "Observed a connection using a different node; no output published")
				}
				return r, unknown("response_incomplete", "Response was incomplete or exceeded the byte budget; no output published")
			}
		}
		resp.Body.Close()
		stop()
		evidence := <-observed
		transport.CloseIdleConnections()
		if evidence == "mismatch" {
			r.RouteEvidence = "mismatch"
			return r, failure("route_mismatch", "Observed a connection using a different node; no output published")
		}
		if evidence == "observed" {
			r.ObservedRoutes++
		}
		if next {
			continue
		}
		if r.ObservedRoutes == r.Requests {
			r.RouteEvidence = "observed"
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return r, failure("http_status", fmt.Sprintf("The selected node returned HTTP %d; no output published", resp.StatusCode))
		}
		return r, nil
	}
	return r, failure("redirect_limit", "Redirect limit exceeded; no output published")
}
func (a *application) nodeRequest(ctx context.Context, args []string, download bool) result {
	op := "network request"
	if download {
		op = "network download"
	}
	fs := commandFlags(op)
	node := fs.String("node", "", "")
	rawURL := fs.String("url", "", "")
	provider := fs.String("provider", "", "")
	output := fs.String("output", "", "")
	method := fs.String("method", "GET", "")
	config := fs.String("config", "", "")
	binary := fs.String("mihomo", "", "")
	timeout := fs.Duration("request-timeout", 2*time.Minute, "")
	limit := fs.Int64("max-bytes", 0, "")
	follow := fs.Bool("follow", false, "")
	if fs.Parse(args) != nil || fs.NArg() != 0 || a.profileID != "" || *node == "" || len(*node) > 1024 || strings.ContainsAny(*node, "\r\n\x00") || oneOf(*node, "DIRECT", "REJECT", requestGroupName) || !oneOf(*method, "GET", "HEAD") || (*output != "" && *method != "GET") || (download && *output == "") || *timeout <= 0 || *timeout > 30*time.Minute {
		return invalid(op, nodeRequestHelp)
	}
	u, ok := nodeRequestURL(*rawURL)
	if !ok {
		return invalid(op, "Provide a valid HTTP(S) URL without embedded credentials")
	}
	if !visited(fs)["max-bytes"] {
		if *output != "" {
			*limit = 512 << 20
		} else {
			*limit = 1 << 20
		}
	}
	if *limit <= 0 || *limit > 8<<30 || (*output == "" && *limit > 4<<20) {
		return invalid(op, "Set a positive byte limit (file: at most 8 GiB; in-memory response: at most 4 MiB)")
	}
	var temp *os.File
	var target string
	var buffer bytes.Buffer
	var writer io.Writer = &buffer
	if *output != "" {
		var err error
		target, err = filepath.Abs(*output)
		if err != nil {
			return invalid(op, "Invalid output path")
		}
		if _, err = os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			return failed(op, "", failure("output_exists", "Output path already exists or is inaccessible; choose a new file"))
		}
		temp, err = os.CreateTemp(filepath.Dir(target), ".zashboard-download-")
		if err != nil {
			return failed(op, "", failure("output_unavailable", "Cannot create a temporary file beside the requested output"))
		}
		defer func() { temp.Close(); os.Remove(temp.Name()) }()
		writer = temp
	}
	configPath, mihomo, e := nativeRequestPaths(*config, *binary)
	if e != nil {
		return failed(op, "", e)
	}
	ctx, signalStop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer signalStop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	source, e := selectLocalNode(ctx, configPath, *node, *provider)
	if e != nil {
		return failed(op, "", e)
	}
	dir, e := nodeRequestDirectory()
	if e != nil {
		return failed(op, "", e)
	}
	core, e := startLocalRequestCore(ctx, dir, mihomo, source)
	retired := false
	cleanup := func() error {
		if retired {
			return nil
		}
		if core != nil {
			if err := core.close(); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		retired = true
		return nil
	}
	defer func() { _ = cleanup() }()
	if e != nil {
		if cleanup() != nil {
			return failed(op, "", unknown("cleanup_failed", "Could not retire the isolated core and private staging directory; no output published"))
		}
		return failed(op, "", e)
	}
	r, err := executePinnedHTTP(ctx, core, *method, u, *follow, *limit, writer)
	r.Provider = source.Provider
	// Confirm the child exited before publishing any file.
	if closeErr := cleanup(); closeErr != nil {
		return failed(op, "", unknown("cleanup_failed", "Could not retire the isolated core and private staging directory; no output published"))
	}
	if err != nil {
		return result{Operation: op, State: err.state, Data: r, Error: err}
	}
	if temp != nil {
		if temp.Sync() != nil || temp.Close() != nil {
			return failed(op, "", failure("output_unavailable", "Could not finish writing the temporary file"))
		}
		// Hard-link publication is atomic and refuses to overwrite, including
		// a file created concurrently after the initial existence check.
		if os.Link(temp.Name(), target) != nil {
			return failed(op, "", failure("output_unavailable", "Could not publish a new file without overwrite; choose a writable filesystem supporting atomic file publication"))
		}
		r.Output = target
	} else if utf8.Valid(buffer.Bytes()) {
		r.Body = buffer.String()
	} else {
		r.BodyBase64 = base64.StdEncoding.EncodeToString(buffer.Bytes())
	}
	human := fmt.Sprintf("%s: HTTP %d, %d bytes via %q (%s)", op, r.Status, r.Bytes, r.Node, r.RouteEvidence)
	if r.Output != "" {
		human += "; saved " + r.Output
	} else if r.Body != "" {
		human += "\n" + strconv.Quote(r.Body)
	} else if r.BodyBase64 != "" {
		human += "\nBase64: " + r.BodyBase64
	}
	return verified(op, "", r, human)
}
