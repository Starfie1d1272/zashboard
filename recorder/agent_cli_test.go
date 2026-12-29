package main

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
		if pages == 1 || bad {
			next = "2026-01-02T00:00:00.000000000Z~a"
		}
		_ = json.NewEncoder(w).Encode(cliHistoryPage{Version: 1, Events: []json.RawMessage{json.RawMessage(`{"id":"x","data":{"counter":9223372036854775809}}`)}, NextCursor: next})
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
