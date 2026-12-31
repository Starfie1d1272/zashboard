package recorder

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type service struct {
	c       Config
	cfgPath string
	hist    map[string]*history
}

func reply(w http.ResponseWriter, n int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(n)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, n int, s string) { reply(w, n, Data{"error": s}) }
func bearer(r *http.Request, t string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+t)) == 1
}
func (s service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(p) != 4 || p[0] != "v1" || p[1] != "backends" {
		fail(w, 404, "not_found")
		return
	}
	b, e := backend(s.c, p[2])
	h := s.hist[p[2]]
	if e != nil || h == nil {
		fail(w, 404, "not_found")
		return
	}
	origin := r.Header.Get("Origin")
	if origin != "" { // pairing can be granted/revoked without making an HTTP management interface.
		if s.cfgPath != "" {
			disk, e := readConfig(s.cfgPath)
			if e != nil {
				fail(w, 503, "configuration_unavailable")
				return
			}
			current, e := backend(disk, b.ID)
			if e != nil || current.URL != b.URL {
				fail(w, 403, "unpaired")
				return
			}
			b = current
		}
		if !slices.Contains(b.Origins, origin) {
			fail(w, 403, "origin_denied")
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
		if r.Method == "OPTIONS" {
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
			w.WriteHeader(204)
			return
		}
	}
	switch p[3] {
	case "pair":
		s.exchange(w, r, b)
	case "operations":
		if r.Method != "POST" {
			fail(w, 405, "method_not_allowed")
			return
		}
		if !bearer(r, b.Receipt) {
			fail(w, 401, "receipt_token_required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		defer r.Body.Close()
		var op operation
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if e := d.Decode(&op); e != nil || d.Decode(&struct{}{}) != io.EOF {
			fail(w, 400, "invalid_operation")
			return
		}
		if op.Source == cliReceiptSource && origin != "" {
			fail(w, 403, "invalid_receipt_source")
			return
		}
		status, e := h.receipt(op)
		if e != nil {
			fail(w, status, e.Error())
			return
		}
		reply(w, 200, Data{"id": op.ID, "stored": true})
	case "history", "capabilities", "diagnostics", "aggregate", "overview":
		if r.Method != "GET" {
			fail(w, 405, "method_not_allowed")
			return
		}
		if !bearer(r, b.Read) {
			fail(w, 401, "read_token_required")
			return
		}
		if p[3] == "capabilities" {
			reply(w, 200, Data{"version": 1, "backendId": b.ID, "controllerUrl": b.URL, "controllerAliases": append([]string{}, b.Aliases...), "collector": s.c.Collector, "intervalSeconds": s.c.Interval, "connections": b.Connections, "receipt": true, "receiptSources": receiptSources, "overview": true, "build": buildMetadata()})
			return
		}
		q := r.URL.Query()
		if p[3] == "overview" {
			if len(q) != 0 {
				fail(w, 400, "unsupported_filter")
				return
			}
			v, e := h.overview(r.Context(), time.Now().UTC(), s.c.Interval)
			if e != nil {
				if r.Context().Err() == nil {
					fail(w, 503, "overview_busy")
				}
				return
			}
			reply(w, 200, v)
			return
		}
		if p[3] == "diagnostics" {
			provider, target := q.Get("provider"), q.Get("target")
			fresh := 300
			asOf := now()
			if q.Has("asOf") {
				asOf, e = date(q.Get("asOf"))
			}
			if e == nil && q.Has("freshSeconds") {
				fresh, e = strconv.Atoi(q.Get("freshSeconds"))
			}
			if e != nil || provider == "" || target == "" || fresh < 1 || fresh > 86400 {
				fail(w, 400, "provider_target_and_valid_window_required")
				return
			}
			reply(w, 200, h.diagnoseContext(r.Context(), provider, target, asOf, fresh))
			return
		}
		from, to := q.Get("from"), q.Get("to")
		if from != "" {
			from, e = date(from)
		}
		if e == nil && to != "" {
			to, e = date(to)
		}
		limit := 100
		if q.Has("limit") && e == nil {
			limit, e = strconv.Atoi(q.Get("limit"))
		}
		if !slices.Contains([]string{"", "operation", "group", "health", "connection", "provider", "controller", "coverage", "summary"}, q.Get("kind")) || e != nil || limit < 1 || limit > 1000 || (from != "" && to != "" && from > to) {
			fail(w, 400, "invalid_query")
			return
		}
		filters := map[string]string{}
		for k := range q {
			switch k {
			case "source", "group", "provider", "node", "target", "host", "connectionId", "chain", "providerChain", "rule", "rulePayload", "destinationIP", "process":
				filters[k] = q.Get(k)
			case "kind", "from", "to", "limit", "cursor":
			default:
				fail(w, 400, "unsupported_filter")
				return
			}
		}
		if p[3] == "aggregate" {
			start, se := time.Parse(time.RFC3339Nano, from)
			end, ee := time.Parse(time.RFC3339Nano, to)
			if se != nil || ee != nil || end.Sub(start) > 24*time.Hour || q.Has("cursor") || q.Has("kind") {
				fail(w, 400, "explicit_aggregate_window_up_to_24h_required")
				return
			}
			v, err := h.aggregateContext(r.Context(), from, to, filters, s.c.Interval)
			if err != nil {
				if r.Context().Err() == nil {
					fail(w, 503, "aggregate_unavailable")
				}
				return
			}
			reply(w, 200, v)
			return
		}
		res, e := h.pageContext(r.Context(), from, to, q.Get("kind"), q.Get("cursor"), limit, filters)
		if e != nil {
			if errors.Is(e, errInvalidCursor) {
				fail(w, 400, "invalid_cursor")
			} else {
				fail(w, 503, "journal_unavailable")
			}
			return
		}
		res["coverage"].(Data)["intervalSeconds"] = s.c.Interval
		reply(w, 200, res)
	default:
		fail(w, 404, "not_found")
	}
}

type selection struct {
	Now   *string `json:"now,omitempty"`
	Fixed *string `json:"fixed,omitempty"`
}
type operation struct {
	Action     string     `json:"action,omitempty"`
	ID         string     `json:"id"`
	At         string     `json:"at"`
	Group      string     `json:"group"`
	Requested  string     `json:"requested"`
	Outcome    string     `json:"outcome"`
	Before     *selection `json:"before,omitempty"`
	Observed   *selection `json:"observed,omitempty"`
	ObservedAt string     `json:"observedAt,omitempty"`
	Source     string     `json:"source,omitempty"`
}

func (h *history) receipt(o operation) (int, error) {
	at, e := date(o.At)
	if o.Source == "" {
		o.Source = dashboardReceiptSource
	}
	if !slices.Contains(receiptSources, o.Source) {
		return 400, errors.New("invalid_receipt_source")
	}
	if o.Action == "" {
		o.Action = "select"
	}
	if !slices.Contains([]string{"select", "unpin"}, o.Action) || !validID.MatchString(o.ID) || e != nil || o.Group == "" || (o.Requested == "" && o.Action != "unpin") || len(o.Group) > 1024 || len(o.Requested) > 1024 || !slices.Contains([]string{"accepted", "rejected", "unknown"}, o.Outcome) {
		return 400, errors.New("invalid_operation")
	}
	obs := ""
	if o.ObservedAt != "" {
		obs, e = date(o.ObservedAt)
		if e != nil || obs < at || o.Observed == nil {
			return 400, errors.New("invalid_observation")
		}
	}
	d := Data{"action": o.Action, "group": o.Group, "requested": o.Requested, "outcome": o.Outcome}
	if o.Before != nil {
		d["before"] = o.Before
	}
	if o.Observed != nil {
		d["observed"] = o.Observed
	}
	put(d, "observedAt", obs)
	d = redact(d, h.secrets).(Data)
	ts := now()
	h.Lock()
	defer h.Unlock()
	id := "op:" + o.ID
	old, ok, e := h.latest(id)
	if e != nil {
		return 503, errors.New("journal_unavailable")
	}
	if ok {
		if old.Source != o.Source || old.Data["action"] != o.Action || old.At != at || old.Data["group"] != d["group"] || old.Data["requested"] != d["requested"] {
			return 409, errors.New("operation_conflict")
		}
		for _, key := range []string{"before", "observed", "observedAt"} {
			if v, ok := old.Data[key]; ok {
				if vv, yes := d[key]; yes && string(encoded(v)) != string(encoded(vv)) {
					return 409, errors.New("operation_conflict")
				}
				d[key] = v
			}
		}
		prev := old.Data["outcome"]
		if prev != "unknown" && o.Outcome != "unknown" && prev != o.Outcome {
			return 409, errors.New("operation_conflict")
		}
		if o.Outcome == "unknown" {
			d["outcome"] = prev
		}
	}
	t, _ := time.Parse(time.RFC3339Nano, at)
	if t.After(time.Now().Add(10*time.Minute)) || t.Before(time.Now().Add(-90*24*time.Hour)) {
		return 400, errors.New("operation_time_outside_window")
	}
	d["operationId"] = o.ID
	v := h.event("operation", at, ts, "", d)
	v.Source = o.Source
	v.ID = id
	if int64(len(encoded(v))) > h.budget/3 {
		return 413, errors.New("receipt_exceeds_record_budget")
	}
	if e = h.commit([]row{v}, ts); e != nil {
		h.storageError = true
		return 503, errors.New("journal_unavailable")
	}
	return 200, nil
}
