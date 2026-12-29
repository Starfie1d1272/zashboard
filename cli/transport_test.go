package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestLocalTransport(t *testing.T) {
	l, p := fixtureListener(t)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/version" {
			http.Error(w, "unexpected route", 500)
			return
		}
		fmt.Fprint(w, `{"version":"fixture","meta":true}`)
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	if e := p.validate(); e != nil {
		t.Fatal(e.Message)
	}
	c, e := newController(p, time.Second)
	if e != nil {
		t.Fatal(e.Message)
	}
	t.Cleanup(c.http.CloseIdleConnections)
	var observed json.RawMessage
	if e = c.request(context.Background(), http.MethodGet, []string{"version"}, nil, nil, &observed); e != nil {
		t.Fatal(e.Message)
	}
	var v controllerVersion
	if json.Unmarshal(observed, &v) != nil || v.Version != "fixture" {
		t.Fatalf("invalid local Controller response: %s", observed)
	}
}
