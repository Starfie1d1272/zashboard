package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	routeSchema        = 1
	routeMaxSlots      = 32
	routeMaxLeases     = 512
	routeMaxRequest    = 4096
	routeMaxTTL        = 365 * 24 * time.Hour
	routeManifestLimit = 128 << 10
	routeStateLimit    = 512 << 10
	routeReceiptLimit  = 32 << 10
)

var routeHex32 = regexp.MustCompile("^[0-9a-f]{32}$")
var routeHex64 = regexp.MustCompile("^[0-9a-f]{64}$")
var routeStaticID = regexp.MustCompile("^static-([1-9][0-9]?)$")
var routeProviderID = regexp.MustCompile("^p-([0-9a-f]{16})-([1-9][0-9]?)$")
var routeDNSLabel = regexp.MustCompile("^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$")

type routeTarget struct {
	Provider *string `json:"provider"`
	Node     string  `json:"node"`
}

type routeSlot struct {
	ID           string   `json:"id"`
	Provider     *string  `json:"provider"`
	Group        string   `json:"group"`
	RuleProvider string   `json:"ruleProvider"`
	File         string   `json:"file"`
	StaticNodes  []string `json:"staticNodes,omitempty"`
}

type routeManifest struct {
	SchemaVersion        int         `json:"schemaVersion"`
	Device               string      `json:"device"`
	Controller           string      `json:"controller"`
	Slots                []routeSlot `json:"slots"`
	RenderedConfigSHA256 string      `json:"renderedConfigSha256"`
	Owner                string      `json:"owner,omitempty"`
}

type routeRequest struct {
	SchemaVersion      int          `json:"schemaVersion"`
	RequestID          string       `json:"requestId"`
	Device             string       `json:"device"`
	Operation          string       `json:"operation"`
	Domain             string       `json:"domain"`
	Match              string       `json:"match"`
	Target             *routeTarget `json:"target,omitempty"`
	ExpiresAt          *time.Time   `json:"expiresAt"`
	Replace            bool         `json:"replace,omitempty"`
	ExpectedGeneration *uint64      `json:"expectedGeneration,omitempty"`
}

type routeLease struct {
	Domain    string      `json:"domain"`
	Match     string      `json:"match"`
	Target    routeTarget `json:"target"`
	ExpiresAt *time.Time  `json:"expiresAt"`
	Slot      string      `json:"slot"`
}

// Observed state is not a traffic probe or proof that an existing connection
// changed routes. A known desired generation is persisted before any writes.
type routeObservation struct {
	State             string     `json:"state"`
	Generation        uint64     `json:"generation"`
	Phase             string     `json:"phase,omitempty"`
	GroupNow          string     `json:"groupNow,omitempty"`
	RuleCount         *int       `json:"ruleCount,omitempty"`
	FileSHA256        string     `json:"fileSha256,omitempty"`
	ProviderUpdatedAt *time.Time `json:"providerUpdatedAt,omitempty"`
	// Before a provider write the observed timestamp is persisted so recovery
	// can distinguish a verified reload from a matching rule count alone.
	BeforeUpdate    *time.Time `json:"beforeUpdate,omitempty"`
	TrafficVerified bool       `json:"trafficVerified"`
	ObservedAt      time.Time  `json:"observedAt"`
}

type routePending struct {
	RequestID    string `json:"requestId"`
	Operation    string `json:"operation"`
	Domain       string `json:"domain"`
	Match        string `json:"match"`
	Slot         string `json:"slot,omitempty"`
	PreviousSlot string `json:"previousSlot,omitempty"`
}

type routeState struct {
	SchemaVersion int                         `json:"schemaVersion"`
	Device        string                      `json:"device"`
	Generation    uint64                      `json:"generation"`
	Leases        []routeLease                `json:"leases"`
	Observed      map[string]routeObservation `json:"observed"`
	Pending       *routePending               `json:"pending,omitempty"`
}

type routeReceiptData struct {
	Lease           *routeLease `json:"lease,omitempty"`
	Slot            string      `json:"slot,omitempty"`
	RuleCount       *int        `json:"ruleCount,omitempty"`
	GroupNow        string      `json:"groupNow,omitempty"`
	FileSHA256      string      `json:"fileSha256,omitempty"`
	TrafficVerified bool        `json:"trafficVerified"`
}

type routeReceipt struct {
	SchemaVersion int              `json:"schemaVersion"`
	RequestID     string           `json:"requestId"`
	Device        string           `json:"device"`
	Generation    uint64           `json:"generation"`
	Operation     string           `json:"operation"`
	State         string           `json:"state"`
	Data          routeReceiptData `json:"data"`
	Error         *commandError    `json:"error,omitempty"`
	ObservedAt    time.Time        `json:"observedAt"`
}

func routeID() (string, error) {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return hex.EncodeToString(b), nil
}

func routeDomain(s string) (string, error) {
	if s == "" || len(s) > 254 || strings.TrimSpace(s) != s {
		return "", errors.New("invalid domain")
	}
	d := strings.ToLower(strings.TrimSuffix(s, "."))
	if len(d) > 253 || net.ParseIP(d) != nil || !strings.Contains(d, ".") {
		return "", errors.New("invalid DNS hostname")
	}
	for _, protected := range []string{"localhost", "local", "localdomain", "lan", "internal", "home.arpa", "in-addr.arpa", "ip6.arpa"} {
		if d == protected || strings.HasSuffix(d, "."+protected) {
			return "", errors.New("local DNS name is protected")
		}
	}
	for _, label := range strings.Split(d, ".") {
		if !routeDNSLabel.MatchString(label) {
			return "", errors.New("invalid DNS hostname")
		}
	}
	return d, nil
}

func routeName(v string) bool {
	return len(v) > 0 && len(v) <= 256 && strings.TrimSpace(v) == v && strings.IndexFunc(v, unicode.IsControl) == -1
}
func routeProviderEqual(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
func (t routeTarget) equal(other routeTarget) bool {
	return routeProviderEqual(t.Provider, other.Provider) && t.Node == other.Node
}
func (t routeTarget) valid() bool {
	return routeName(t.Node) && !strings.HasPrefix(t.Node, "zashboard-route-") && (t.Provider == nil || routeName(*t.Provider))
}

func routeLocalController(value string) bool {
	u, e := url.Parse(value)
	if e != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	port, e := strconv.Atoi(u.Port())
	return ip != nil && ip.IsLoopback() && e == nil && port > 0 && port <= 65535
}

func (m routeManifest) validate(installed bool) error {
	if m.SchemaVersion != routeSchema || !profileID.MatchString(m.Device) || !routeLocalController(m.Controller) || !routeHex64.MatchString(m.RenderedConfigSHA256) || len(m.Slots) == 0 || len(m.Slots) > routeMaxSlots {
		return errors.New("invalid route manifest")
	}
	if installed != (m.Owner != "") {
		return errors.New("invalid route owner binding")
	}
	ids := map[string]bool{}
	for _, s := range m.Slots {
		if ids[s.ID] || s.Group != "zashboard-route-"+s.ID || s.RuleProvider != s.Group || s.File != "slots/"+s.ID+".yaml" {
			return errors.New("invalid route slot identity")
		}
		ids[s.ID] = true
		if s.Provider == nil {
			match := routeStaticID.FindStringSubmatch(s.ID)
			if len(match) != 2 || len(s.StaticNodes) == 0 || len(s.StaticNodes) > 256 || !slices.Contains(s.StaticNodes, "DIRECT") {
				return errors.New("invalid static slot")
			}
			n, _ := strconv.Atoi(match[1])
			if n > routeMaxSlots {
				return errors.New("invalid static slot index")
			}
			seen := map[string]bool{}
			for _, node := range s.StaticNodes {
				if !routeName(node) || seen[node] || strings.HasPrefix(node, "zashboard-route-") {
					return errors.New("invalid static node")
				}
				seen[node] = true
			}
		} else {
			match := routeProviderID.FindStringSubmatch(s.ID)
			if len(match) != 3 || !routeName(*s.Provider) || len(s.StaticNodes) != 0 || fmt.Sprintf("%x", sha256.Sum256([]byte(*s.Provider)))[:16] != match[1] {
				return errors.New("invalid provider slot")
			}
			n, _ := strconv.Atoi(match[2])
			if n > routeMaxSlots {
				return errors.New("invalid provider slot index")
			}
		}
	}
	return nil
}

func (m routeManifest) slot(id string) (routeSlot, bool) {
	for _, s := range m.Slots {
		if s.ID == id {
			return s, true
		}
	}
	return routeSlot{}, false
}
func (s routeSlot) supports(t routeTarget) bool {
	return routeProviderEqual(s.Provider, t.Provider) && (s.Provider != nil || slices.Contains(s.StaticNodes, t.Node))
}

func strictRouteJSON(data []byte, dst any) error {
	// encoding/json alone accepts duplicate keys. The privileged reader rejects
	// them, unknown fields, excessive nesting, and trailing JSON values.
	d := json.NewDecoder(bytes.NewReader(data))
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 16 {
			return errors.New("JSON nesting limit")
		}
		t, e := d.Token()
		if e != nil {
			return e
		}
		switch t {
		case json.Delim('{'):
			keys := map[string]bool{}
			for d.More() {
				key, e := d.Token()
				if e != nil {
					return e
				}
				s, ok := key.(string)
				if !ok || keys[s] {
					return errors.New("duplicate JSON key")
				}
				keys[s] = true
				if e = walk(depth + 1); e != nil {
					return e
				}
			}
			t, e = d.Token()
			if e != nil || t != json.Delim('}') {
				return errors.New("invalid JSON object")
			}
		case json.Delim('['):
			for d.More() {
				if e = walk(depth + 1); e != nil {
					return e
				}
			}
			t, e = d.Token()
			if e != nil || t != json.Delim(']') {
				return errors.New("invalid JSON array")
			}
		}
		return nil
	}
	if e := walk(0); e != nil {
		return e
	}
	if _, e := d.Token(); e != io.EOF {
		return errors.New("trailing JSON")
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

func parseRouteRequest(data []byte, device, id string, now time.Time) (routeRequest, error) {
	var r routeRequest
	if len(data) > routeMaxRequest || strictRouteJSON(data, &r) != nil {
		return r, errors.New("invalid request schema")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields["expiresAt"] == nil || fields["domain"] == nil || fields["match"] == nil {
		return r, errors.New("missing request fields")
	}
	if r.SchemaVersion != routeSchema || r.Device != device || r.RequestID != id || !routeHex32.MatchString(id) || !oneOf(r.Operation, "add", "remove") || !oneOf(r.Match, "exact", "suffix") {
		return r, errors.New("invalid request identity")
	}
	d, e := routeDomain(r.Domain)
	if e != nil || d != r.Domain {
		return r, errors.New("noncanonical domain")
	}
	if r.Operation == "add" {
		if r.Target == nil || !r.Target.valid() {
			return r, errors.New("invalid route target")
		}
		var targetFields map[string]json.RawMessage
		if json.Unmarshal(fields["target"], &targetFields) != nil || targetFields["provider"] == nil {
			return r, errors.New("missing explicit provider")
		}
		if r.ExpiresAt != nil {
			var raw string
			if json.Unmarshal(fields["expiresAt"], &raw) != nil || !strings.HasSuffix(raw, "Z") || !r.ExpiresAt.After(now) || r.ExpiresAt.Sub(now) > routeMaxTTL {
				return r, errors.New("invalid route expiration")
			}
		}
	} else if r.Target != nil || r.ExpiresAt != nil || r.Replace {
		return r, errors.New("remove cannot specify target, TTL or replace")
	}
	return r, nil
}

func routeCovers(a routeLease, domain string) bool {
	return a.Domain == domain || (a.Match == "suffix" && strings.HasSuffix(domain, "."+a.Domain))
}
func routeOverlaps(a, b routeLease) bool { return routeCovers(a, b.Domain) || routeCovers(b, a.Domain) }

func newRouteState(device string) routeState {
	return routeState{SchemaVersion: routeSchema, Device: device, Leases: []routeLease{}, Observed: map[string]routeObservation{}}
}

func (s *routeState) validate(m routeManifest) error {
	if s.SchemaVersion != routeSchema || s.Device != m.Device || s.Leases == nil || len(s.Leases) > routeMaxLeases || s.Observed == nil || len(s.Observed) > routeMaxSlots {
		return errors.New("invalid route state")
	}
	keys := map[string]bool{}
	assigned := map[string]routeTarget{}
	for i, l := range s.Leases {
		d, e := routeDomain(l.Domain)
		slot, ok := m.slot(l.Slot)
		key := l.Match + ":" + l.Domain
		if e != nil || d != l.Domain || !oneOf(l.Match, "exact", "suffix") || keys[key] || !l.Target.valid() || !ok || !slot.supports(l.Target) {
			return errors.New("invalid route lease")
		}
		keys[key] = true
		if previous, ok := assigned[l.Slot]; ok && !previous.equal(l.Target) {
			return errors.New("conflicting slot targets")
		}
		assigned[l.Slot] = l.Target
		for _, other := range s.Leases[:i] {
			if routeOverlaps(l, other) && !l.Target.equal(other.Target) {
				return errors.New("overlapping route targets")
			}
		}
	}
	for id, o := range s.Observed {
		if _, ok := m.slot(id); !ok || o.TrafficVerified || o.Generation > s.Generation || !oneOf(o.State, "verified", "pending", "unknown", "empty") || !oneOf(o.Phase, "", "clear", "select", "publish", "reload") || (o.FileSHA256 != "" && !routeHex64.MatchString(o.FileSHA256)) || (o.RuleCount != nil && (*o.RuleCount < 0 || *o.RuleCount > routeMaxLeases)) {
			return errors.New("invalid route observation")
		}
	}
	if p := s.Pending; p != nil {
		d, e := routeDomain(p.Domain)
		if !routeHex32.MatchString(p.RequestID) || !oneOf(p.Operation, "add", "remove") || !oneOf(p.Match, "exact", "suffix") || e != nil || d != p.Domain {
			return errors.New("invalid pending request")
		}
		if p.PreviousSlot != "" {
			if _, ok := m.slot(p.PreviousSlot); !ok {
				return errors.New("invalid previous pending slot")
			}
		}
		if p.Slot != "" {
			if _, ok := m.slot(p.Slot); !ok {
				return errors.New("invalid pending slot")
			}
		}
	}
	return nil
}

func (s *routeState) expire(now time.Time) bool {
	n := len(s.Leases)
	s.Leases = slices.DeleteFunc(s.Leases, func(l routeLease) bool { return l.ExpiresAt != nil && !l.ExpiresAt.After(now) })
	if len(s.Leases) == n {
		return false
	}
	s.Generation++
	return true
}

func (s *routeState) plan(m routeManifest, r routeRequest) (*routeLease, *commandError) {
	if r.ExpectedGeneration != nil && *r.ExpectedGeneration != s.Generation {
		return nil, failure("route_generation_changed", "Route generation changed; list current leases before submitting again")
	}
	if s.Pending != nil {
		return nil, unknown("route_pending", "A prior route operation still needs reconciliation")
	}
	idx := -1
	for i, l := range s.Leases {
		if l.Domain == r.Domain && l.Match == r.Match {
			idx = i
			break
		}
	}
	if r.Operation == "remove" {
		var old *routeLease
		if idx >= 0 {
			v := s.Leases[idx]
			old = &v
			s.Leases = slices.Delete(s.Leases, idx, idx+1)
			s.Generation++
		}
		p := &routePending{RequestID: r.RequestID, Operation: r.Operation, Domain: r.Domain, Match: r.Match}
		if old != nil {
			p.Slot = old.Slot
		}
		s.Pending = p
		return old, nil
	}
	if idx >= 0 && !s.Leases[idx].Target.equal(*r.Target) && !r.Replace {
		return nil, failure("route_exists", "A different target is already assigned; use --replace explicitly")
	}
	if idx < 0 && len(s.Leases) >= routeMaxLeases {
		return nil, failure("route_limit", "Managed route lease limit reached")
	}
	candidate := routeLease{Domain: r.Domain, Match: r.Match, Target: *r.Target, ExpiresAt: r.ExpiresAt}
	occupied := map[string]routeTarget{}
	for i, l := range s.Leases {
		if i == idx {
			continue
		}
		if routeOverlaps(l, candidate) && !l.Target.equal(candidate.Target) {
			return nil, failure("route_overlap", "An overlapping lease has a different target; remove it explicitly first")
		}
		occupied[l.Slot] = l.Target
		if candidate.Slot == "" && l.Target.equal(candidate.Target) {
			candidate.Slot = l.Slot
		}
	}
	if candidate.Slot == "" && idx >= 0 {
		old := s.Leases[idx]
		if slot, ok := m.slot(old.Slot); ok && slot.supports(candidate.Target) {
			if t, busy := occupied[old.Slot]; !busy || t.equal(candidate.Target) {
				candidate.Slot = old.Slot
			}
		}
	}
	if candidate.Slot == "" {
		for _, slot := range m.Slots {
			if _, busy := occupied[slot.ID]; !busy && slot.supports(candidate.Target) {
				candidate.Slot = slot.ID
				break
			}
		}
	}
	if candidate.Slot == "" {
		return nil, failure("route_slots_full", "No compatible free slot; remove a lease or provision more slots")
	}
	previousSlot := ""
	if idx >= 0 && s.Leases[idx].Slot != candidate.Slot {
		previousSlot = s.Leases[idx].Slot
	}
	if idx >= 0 {
		s.Leases[idx] = candidate
	} else {
		s.Leases = append(s.Leases, candidate)
	}
	s.Generation++
	slices.SortFunc(s.Leases, func(a, b routeLease) int { return strings.Compare(a.Match+":"+a.Domain, b.Match+":"+b.Domain) })
	s.Pending = &routePending{RequestID: r.RequestID, Operation: r.Operation, Domain: r.Domain, Match: r.Match, Slot: candidate.Slot, PreviousSlot: previousSlot}
	return &candidate, nil
}

func routePayload(leases []routeLease) []byte {
	if len(leases) == 0 {
		return []byte("payload: []\n")
	}
	var lines []string
	for _, l := range leases {
		kind := "DOMAIN"
		if l.Match == "suffix" {
			kind = "DOMAIN-SUFFIX"
		}
		// Canonical DNS names cannot contain quotes, commas or newlines.
		lines = append(lines, "  - '"+kind+","+l.Domain+"'\n")
	}
	slices.Sort(lines)
	return []byte("payload:\n" + strings.Join(lines, ""))
}

func routeDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
