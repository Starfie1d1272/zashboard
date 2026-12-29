package main

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestUIServeAndExport(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, data := range map[string]string{"index.html": "<html>fixture</html>", "assets/app.js": "console.log('fixture')"} {
		f, e := w.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.Write([]byte(data)); e != nil {
			t.Fatal(e)
		}
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	z, e := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if e != nil {
		t.Fatal(e)
	}
	h := uiHandler(z, "127.0.0.1:1234")
	for _, tc := range []struct {
		method, path, host string
		status             int
	}{{"GET", "/", "127.0.0.1:1234", 200}, {"HEAD", "/assets/app.js", "127.0.0.1:1234", 200}, {"GET", "/", "bad.example", 403}, {"POST", "/", "127.0.0.1:1234", 405}, {"GET", "/missing", "127.0.0.1:1234", 404}} {
		req := httptest.NewRequest(tc.method, "http://"+tc.host+tc.path, nil)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%+v: status %d", tc, res.Code)
		}
	}
	dst := filepath.Join(t.TempDir(), "export")
	if e = exportUI(z, dst); e != nil {
		t.Fatal(e)
	}
	if got, e := os.ReadFile(filepath.Join(dst, "assets", "app.js")); e != nil || string(got) != "console.log('fixture')" {
		t.Fatalf("export mismatch: %v", e)
	}
	if e = exportUI(z, dst); e == nil {
		t.Fatal("overwrote existing directory")
	}
	if _, e = fs.Stat(z, "index.html"); e != nil {
		t.Fatal(e)
	}
}
