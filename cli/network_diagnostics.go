package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const networkHelp = nodeRequestHelp + "\n\n" + `zashboard network ip [ipip.net|ip.sb|ipwho.is|ipapi.is ...]
zashboard network latency [baidu|cloudflare|github|youtube ...]

IP defaults to the dashboard's two services (ipip.net and ip.sb); select at most two distinct services.
Latency defaults to the dashboard's four HTTP favicon targets. It measures actual HTTP response completion, not ICMP ping or node delay.
These explicit commands use the CLI host's network path and environment proxy configuration; transparent host routing applies. A remote Controller's route and desktop PAC are not inferred. No Controller profile is selected, no automatic requests are made.`

const hostNetworkScope = "cli-host"
const hostProxyPolicy = "environment-proxy-and-host-routing"

var ipDiagnosticURLs = map[string]string{
	"ipip.net": "https://myip.ipip.net/json",
	"ip.sb":    "https://api.ip.sb/geoip",
	"ipwho.is": "https://ipwho.is",
	"ipapi.is": "https://api.ipapi.is",
}
var latencyDiagnosticURLs = map[string]string{
	"baidu":      "https://apps.bdimg.com/favicon.ico",
	"cloudflare": "https://www.cloudflare.com/favicon.ico",
	"github":     "https://github.githubassets.com/favicon.ico",
	"youtube":    "https://yt3.ggpht.com/favicon.ico",
}

// Unlike a Controller's own connection (which deliberately uses its configured
// transport), public diagnostics use the default outbound transport, including
// ProxyFromEnvironment, normal TLS verification and the host's route.
func newDiagnosticClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     http.DefaultTransport.(*http.Transport).Clone(),
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type externalReading struct {
	Source     string   `json:"source"`
	State      string   `json:"state"`
	HTTPStatus int      `json:"httpStatus,omitempty"`
	ElapsedMS  *float64 `json:"elapsedMs,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func externalGET(ctx context.Context, c *http.Client, source, requestURL string, limit int64, accept string) (externalReading, []byte) {
	r := externalReading{Source: source, State: "unknown"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		r.Error = "invalid_request"
		return r, nil
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "Zashboard-CLI")
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		var ne net.Error
		switch {
		case errors.Is(err, context.Canceled):
			r.Error = "cancelled"
		case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
			r.Error = "timeout"
		default:
			r.Error = "transport"
		}
		return r, nil
	}
	defer resp.Body.Close()
	r.HTTPStatus = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		r.State = "failed"
		r.Error = "http_status"
		elapsed := float64(time.Since(start).Microseconds()) / 1000
		r.ElapsedMS = &elapsed
		return r, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.Canceled) {
			r.Error = "cancelled"
		} else if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			r.Error = "timeout"
		} else {
			r.Error = "response_read"
		}
		return r, nil
	}
	if int64(len(body)) > limit {
		r.Error = "response_limit"
		return r, nil
	}
	elapsed := float64(time.Since(start).Microseconds()) / 1000
	r.ElapsedMS = &elapsed
	r.State = "verified"
	return r, body
}

type publicIP struct {
	IP           string   `json:"ip"`
	Country      string   `json:"country,omitempty"`
	Region       string   `json:"region,omitempty"`
	City         string   `json:"city,omitempty"`
	ASN          *int64   `json:"asn,omitempty"`
	Organization string   `json:"organization,omitempty"`
	Latitude     *float64 `json:"latitude,omitempty"`
	Longitude    *float64 `json:"longitude,omitempty"`
}

type networkReading struct {
	Name string `json:"name"`
	externalReading
	IP    *publicIP `json:"ipInfo,omitempty"`
	Bytes *int      `json:"bytes,omitempty"`
}

func boundedNetworkText(s string) string {
	if len(s) > 1024 {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func parsePublicIP(service string, body []byte) (*publicIP, bool) {
	var info publicIP
	switch service {
	case "ipip.net":
		var x struct {
			Ret  string `json:"ret"`
			Data struct {
				IP       string   `json:"ip"`
				Location []string `json:"location"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &x) != nil || x.Ret != "ok" {
			return nil, false
		}
		info.IP = x.Data.IP
		if len(x.Data.Location) > 0 {
			info.Country = x.Data.Location[0]
		}
		if len(x.Data.Location) > 1 {
			info.Region = x.Data.Location[1]
		}
		if len(x.Data.Location) > 2 {
			info.City = x.Data.Location[2]
		}
		if len(x.Data.Location) > 3 {
			info.Organization = strings.Join(x.Data.Location[3:], " ")
		}
	case "ip.sb":
		var x struct {
			publicIP
			ASNOrganization string `json:"asn_organization"`
		}
		if json.Unmarshal(body, &x) != nil {
			return nil, false
		}
		info = x.publicIP
		if info.Organization == "" {
			info.Organization = x.ASNOrganization
		}
	case "ipwho.is":
		var x struct {
			publicIP
			Success    bool `json:"success"`
			Connection struct {
				ASN *int64 `json:"asn"`
				Org string `json:"org"`
			} `json:"connection"`
		}
		if json.Unmarshal(body, &x) != nil || !x.Success {
			return nil, false
		}
		info = x.publicIP
		info.ASN = x.Connection.ASN
		info.Organization = x.Connection.Org
	case "ipapi.is":
		var x struct {
			IP          string   `json:"ip"`
			Error       string   `json:"error"`
			CompanyName string   `json:"company_name"`
			ASNNum      *int64   `json:"asn_num"`
			ASNOrg      string   `json:"asn_org"`
			CC          string   `json:"cc"`
			Lat         *float64 `json:"lat"`
			Lon         *float64 `json:"lon"`
			Company     struct {
				Name string `json:"name"`
			} `json:"company"`
			ASN struct {
				ASN *int64 `json:"asn"`
				Org string `json:"org"`
			} `json:"asn"`
			Location struct {
				Country     string   `json:"country"`
				CountryCode string   `json:"country_code"`
				State       string   `json:"state"`
				City        string   `json:"city"`
				Latitude    *float64 `json:"latitude"`
				Longitude   *float64 `json:"longitude"`
			} `json:"location"`
		}
		if json.Unmarshal(body, &x) != nil || x.Error != "" {
			return nil, false
		}
		info = publicIP{IP: x.IP, Country: x.CC, ASN: x.ASNNum, Organization: x.ASNOrg, Latitude: x.Lat, Longitude: x.Lon, Region: x.Location.State, City: x.Location.City}
		if info.Country == "" {
			info.Country = x.Location.Country
			if info.Country == "" {
				info.Country = x.Location.CountryCode
			}
		}
		if info.ASN == nil {
			info.ASN = x.ASN.ASN
		}
		if info.Organization == "" {
			info.Organization = x.ASN.Org
		}
		if info.Organization == "" {
			info.Organization = x.CompanyName
		}
		if info.Organization == "" {
			info.Organization = x.Company.Name
		}
		if info.Latitude == nil {
			info.Latitude = x.Location.Latitude
		}
		if info.Longitude == nil {
			info.Longitude = x.Location.Longitude
		}
	default:
		return nil, false
	}
	ip, err := netip.ParseAddr(info.IP)
	if err != nil || ip.Zone() != "" {
		return nil, false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return nil, false
	}
	info.IP = ip.String()
	info.Country = boundedNetworkText(info.Country)
	info.Region = boundedNetworkText(info.Region)
	info.City = boundedNetworkText(info.City)
	info.Organization = boundedNetworkText(info.Organization)
	if info.ASN != nil && *info.ASN < 0 {
		info.ASN = nil
	}
	if info.Latitude != nil && (*info.Latitude < -90 || *info.Latitude > 90) {
		info.Latitude = nil
	}
	if info.Longitude != nil && (*info.Longitude < -180 || *info.Longitude > 180) {
		info.Longitude = nil
	}
	return &info, true
}

func selectedNetworkNames(action string, names []string) ([]string, bool) {
	urls := latencyDiagnosticURLs
	maximum := 4
	defaults := []string{"baidu", "cloudflare", "github", "youtube"}
	if action == "ip" {
		urls = ipDiagnosticURLs
		maximum = 2
		defaults = []string{"ipip.net", "ip.sb"}
	}
	if len(names) == 0 {
		return defaults, true
	}
	if len(names) > maximum {
		return nil, false
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] || urls[n] == "" {
			return nil, false
		}
		seen[n] = true
	}
	return names, true
}

func runNetworkDiagnostics(ctx context.Context, c *http.Client, action string, names []string) result {
	readings := make([]networkReading, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			var r networkReading
			r.Name = name
			if action == "ip" {
				source := ipDiagnosticURLs[name]
				e, body := externalGET(ctx, c, source, source, 1<<20, "application/json")
				r.externalReading = e
				if e.State == "verified" {
					if info, ok := parsePublicIP(name, body); ok {
						r.IP = info
					} else {
						r.State = "unknown"
						r.Error = "invalid_ip_response"
					}
				}
			} else {
				source := latencyDiagnosticURLs[name]
				e, body := externalGET(ctx, c, source, source+"?_="+strconv.FormatInt(time.Now().UnixMilli(), 10), 1<<20, "image/*,*/*;q=0.1")
				r.externalReading = e
				if e.State == "verified" {
					bytes := len(body)
					r.Bytes = &bytes
					if bytes == 0 {
						r.State = "unknown"
						r.Error = "empty_response"
					}
				}
			}
			readings[i] = r
		})
	}
	wg.Wait()
	success, definiteFailures := 0, 0
	lines := []string{"CLI host network path (environment proxy and host routing):"}
	ips := map[string]bool{}
	for _, r := range readings {
		if r.State == "verified" {
			success++
		} else if r.State == "failed" {
			definiteFailures++
		}
		line := fmt.Sprintf("%s: %s", r.Name, r.State)
		if r.IP != nil {
			line += " " + r.IP.IP + " " + strings.TrimSpace(r.IP.Country+" "+r.IP.Organization)
			ips[r.IP.IP] = true
		}
		if r.ElapsedMS != nil && action == "latency" {
			line += fmt.Sprintf(" %.1f ms HTTP %d", *r.ElapsedMS, r.HTTPStatus)
		}
		if r.Error != "" {
			line += " (" + r.Error + ")"
		}
		lines = append(lines, line)
	}
	data := map[string]any{"scope": hostNetworkScope, "proxyPolicy": hostProxyPolicy, "results": readings, "successful": success}
	if action == "ip" {
		comparison := "unknown"
		if len(ips) > 1 {
			comparison = "different"
		} else if success == len(names) && len(names) > 1 {
			comparison = "same"
		}
		data["comparison"] = comparison
	}
	message := strings.Join(lines, "\n")
	op := "network " + action
	if success == len(names) {
		return verified(op, "", data, message)
	}
	state, exit := "unknown", 4
	if success > 0 {
		state = "partial"
	} else if definiteFailures == len(names) {
		state = "failed"
		exit = 1
	}
	return result{Operation: op, State: state, Data: data, Error: &commandError{Code: "network_diagnostic_incomplete", Message: message, state: state, exit: exit}}
}
func (a *application) networkCommand(ctx context.Context, args []string) result {
	if len(args) > 0 && oneOf(args[0], "request", "download") {
		return a.nodeRequest(ctx, args[1:], args[0] == "download")
	}
	if len(args) == 0 || !oneOf(args[0], "ip", "latency") || a.profileID != "" {
		return invalid("network", networkHelp)
	}
	names, ok := selectedNetworkNames(args[0], args[1:])
	if !ok {
		return invalid("network "+args[0], networkHelp)
	}
	c := newDiagnosticClient(a.timeout)
	defer c.CloseIdleConnections()
	return runNetworkDiagnostics(ctx, c, args[0], names)
}
