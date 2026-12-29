package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSingleUseBrowserBootstrap(t *testing.T) {
	const origin = "http://127.0.0.1:12345"
	const secret = "fixture-token-not-url"
	b, e := newUIBootstrap(profile{ID: "fixture", Endpoint: "http://127.0.0.1:9090"}, secret)
	if e != nil {
		t.Fatal(e)
	}
	h := b.handler(origin, http.NotFoundHandler())
	post := func(path, from, nonce string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(`{"nonce":"`+nonce+`"}`))
		r.Header.Set("Origin", from)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		path, from, nonce string
		code              int
	}{
		{"/.zashboard/bootstrap", "http://foreign.example", b.nonce, 403},
		{"/.zashboard/bootstrap", origin, "bad", 403},
		{"/.zashboard/bootstrap/ack", origin, b.nonce, 409},
	} {
		if w := post(tc.path, tc.from, tc.nonce); w.Code != tc.code || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("invalid bootstrap gate: %d", w.Code)
		}
	}
	w := post("/.zashboard/bootstrap", origin, b.nonce)
	var p browserProfile
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.Secret != secret || p.ID != "fixture" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("bootstrap failed")
	}
	if w = post("/.zashboard/bootstrap", origin, b.nonce); w.Code != 409 || strings.Contains(w.Body.String(), secret) {
		t.Fatal("replayed bootstrap")
	}
	if w = post("/.zashboard/bootstrap/ack", origin, b.nonce); w.Code != 204 {
		t.Fatal("ack failed")
	}
	select {
	case <-b.ack:
	default:
		t.Fatal("ack event missing")
	}
	if w = post("/.zashboard/bootstrap/ack", origin, b.nonce); w.Code != 409 {
		t.Fatal("replayed ack")
	}
	b, e = newUIBootstrap(profile{ID: "fixture", Endpoint: "http://127.0.0.1:9090"}, secret)
	if e != nil {
		t.Fatal(e)
	}
	b.expiry = time.Now().Add(-time.Second)
	h = b.handler(origin, http.NotFoundHandler())
	if w = post("/.zashboard/bootstrap", origin, b.nonce); w.Code != 403 || strings.Contains(w.Body.String(), secret) {
		t.Fatal("expired nonce accepted")
	}
}
