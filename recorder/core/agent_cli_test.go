package recorder

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAgentCLIStatusUsesRealCoverage(t *testing.T) {
	instant := time.Now().UTC()
	storageError := false
	fresh := true
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/backends/fixture/capabilities", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-read" {
			t.Error("missing scoped token")
		}
		_ = json.NewEncoder(w).Encode(cliCapabilities{Version: 1, BackendID: "fixture", IntervalSeconds: 30})
	})
	mux.HandleFunc("/v1/backends/fixture/history", func(w http.ResponseWriter, r *http.Request) {
		when := instant
		if !fresh {
			when = when.Add(-time.Hour)
		}
		_ = json.NewEncoder(w).Encode(cliHistoryPage{Version: 1, Coverage: cliCoverage{LastPollAt: timestamp(when), StorageError: storageError, Streams: map[string]stream{"version": {State: "ok"}, "proxies": {State: "ok"}, "providers": {State: "ok"}, "connections": {State: "disabled"}}}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := recorderReadClient{server.URL, "fixture", "fixture-read", ""}
	s := c.status(instant)
	if s.State != "healthy" {
		t.Fatal(s)
	}
	storageError = true
	if s = c.status(instant); s.Reason != "storage_error" {
		t.Fatal(s)
	}
	storageError = false
	fresh = false
	if s = c.status(instant); s.Reason != "poll_not_fresh" {
		t.Fatal(s)
	}
}

func TestAgentCLIQueryAllPinsTimeAndChecksCursor(t *testing.T) {
	var pages int
	var pinned string
	bad := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		if pages == 1 {
			pinned = r.URL.Query().Get("to")
		}
		if pinned == "" || r.URL.Query().Get("to") != pinned {
			t.Error("missing fixed window")
		}
		next := ""
		observed := "2026-01-02T00:00:00.000000000Z"
		if pages > 1 && !bad {
			observed = "2026-01-01T00:00:00.000000000Z"
		}
		if pages == 1 || bad {
			next = observed + "~a"
		}
		event, _ := json.Marshal(Data{"id": "a", "backendId": "fixture", "observedAt": observed, "at": observed, "kind": "health", "source": "fixture", "data": map[string]uint64{"counter": 9223372036854775809}})
		_ = json.NewEncoder(w).Encode(cliHistoryPage{Version: 1, Events: []json.RawMessage{event}, NextCursor: next, Coverage: cliCoverage{Streams: map[string]stream{}}})
	}))
	defer server.Close()
	c := recorderReadClient{server.URL, "fixture", "fixture-read", ""}
	var out bytes.Buffer
	if e := c.queryAll(url.Values{}, &out); e != nil {
		t.Fatal(e)
	}
	if pages != 2 || strings.Count(out.String(), "9223372036854775809") != 2 {
		t.Fatal(pages, out.String())
	}
	pages = 0
	bad = true
	out.Reset()
	if e := c.queryAll(url.Values{}, &out); e == nil {
		t.Fatal("stalled cursor accepted")
	}
}

func TestAgentCLIRejectsMalformedOrForeignPage(t *testing.T) {
	for name, body := range map[string]string{
		"missing events":   `{"version":1,"nextCursor":"","coverage":{}}`,
		"empty coverage":   `{"version":1,"events":[],"nextCursor":"","coverage":{}}`,
		"missing coverage": `{"version":1,"events":[],"nextCursor":""}`,
		"foreign backend":  `{"version":1,"events":[{"id":"a","backendId":"other","kind":"health","observedAt":"2026-01-01T00:00:00.000000000Z","at":"2026-01-01T00:00:00.000000000Z","source":"controller","data":{}}],"nextCursor":"","coverage":{"lastPollAt":"","storageError":false,"detailDroppedThrough":"","summaryDroppedThrough":"","streams":{}}}`,
		"storage error":    `{"version":1,"events":[],"nextCursor":"","coverage":{"lastPollAt":"","storageError":true,"detailDroppedThrough":"","summaryDroppedThrough":"","streams":{}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
			defer server.Close()
			c := recorderReadClient{server.URL, "fixture", "fixture-read", ""}
			var out bytes.Buffer
			if e := c.queryAll(url.Values{}, &out); e == nil || out.Len() != 0 {
				t.Fatal("invalid page accepted", e, out.String())
			}
		})
	}
}
