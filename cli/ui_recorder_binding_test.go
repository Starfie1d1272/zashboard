package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTransientRecorderBindingResumesAndRevokes(t *testing.T) {
	const origin = "http://127.0.0.1:12345"
	p, e := newUIBootstrap(profile{ID: "fixture", Endpoint: "http://127.0.0.1:9090"}, "controller-fixture")
	if e != nil {
		t.Fatal(e)
	}
	h := p.handler(origin, http.NotFoundHandler())
	post := func(path, from string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", origin+path, strings.NewReader(string(raw)))
		r.Header.Set("Origin", from)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := post("/.zashboard/bootstrap", origin, map[string]string{"nonce": p.nonce})
	var grant browserProfile
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &grant) != nil || len(grant.BindingID) != 36 || grant.Recorder != nil {
		t.Fatalf("initial grant invalid: %d", w.Code)
	}
	binding := browserRecorderBinding{Version: 1, BaseURL: "http://127.0.0.1:3001", BackendID: "fixture", ControllerURL: "http://127.0.0.1:9090", ReadToken: "fixture-read-token", ReceiptToken: "fixture-receipt-token", Authority: "fixture-authority"}
	body := map[string]any{"session": grant.Session, "recorder": binding}
	if w = post("/.zashboard/bootstrap/recorder", origin, body); w.Code != 403 {
		t.Fatal("Recorder accepted before initial acknowledgement")
	}
	if w = post("/.zashboard/bootstrap/ack", origin, map[string]string{"nonce": p.nonce}); w.Code != 204 {
		t.Fatal("ack failed")
	}
	if w = post("/.zashboard/bootstrap/recorder", "http://foreign.invalid", body); w.Code != 403 {
		t.Fatal("cross-origin Recorder binding accepted")
	}
	bad := binding
	bad.ControllerURL = "http://127.0.0.1:9999"
	if w = post("/.zashboard/bootstrap/recorder", origin, map[string]any{"session": grant.Session, "recorder": bad}); w.Code != 400 {
		t.Fatal("wrong Controller Recorder binding accepted")
	}
	if w = post("/.zashboard/bootstrap/recorder", origin, body); w.Code != 204 {
		t.Fatalf("valid Recorder binding failed: %d", w.Code)
	}
	w = post("/.zashboard/bootstrap/resume", origin, map[string]string{"session": grant.Session})
	var resumed browserProfile
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resumed) != nil || resumed.BindingID != grant.BindingID || resumed.Recorder == nil || resumed.Recorder.ReadToken != binding.ReadToken {
		t.Fatal("same-session Recorder resume failed")
	}
	if w = post("/.zashboard/bootstrap/recorder", origin, map[string]any{"session": grant.Session, "recorder": nil}); w.Code != 204 {
		t.Fatal("Recorder revoke failed")
	}
	w = post("/.zashboard/bootstrap/resume", origin, map[string]string{"session": grant.Session})
	if w.Code != 200 || strings.Contains(w.Body.String(), binding.ReadToken) || strings.Contains(w.Body.String(), binding.ReceiptToken) {
		t.Fatal("revoked Recorder leaked")
	}
	if w = post("/.zashboard/bootstrap/recorder", origin, body); w.Code != 204 {
		t.Fatal("rebinding failed")
	}
	p.sessionExpiry = time.Now().Add(-time.Second)
	if w = post("/.zashboard/bootstrap/resume", origin, map[string]string{"session": grant.Session}); w.Code != 403 || p.profile.Recorder != nil {
		t.Fatal("expired Recorder session survived")
	}
	replacement, e := newUIBootstrap(profile{ID: "fixture", Endpoint: "http://127.0.0.1:9090"}, "controller-fixture")
	if e != nil || replacement.profile.BindingID == grant.BindingID || replacement.profile.Session == grant.Session {
		t.Fatal("restarted runtime reused an identity")
	}
}
