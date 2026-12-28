package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type grant struct {
	Digest  string
	Expires time.Time
	Origin  string
}

func pairingData(c Config, b Backend) Data {
	base := c.PublicBase
	if base == "" {
		base = "http://" + c.Listen
	}
	return Data{"version": 1, "baseUrl": base, "backendId": b.ID, "readToken": b.Read, "receiptToken": b.Receipt, "controllerUrl": b.URL, "controllerAliases": append([]string{}, b.Aliases...)}
}
func grantPath(config, id string) string { return filepath.Join(filepath.Dir(config), ".pair-"+id) }
func fullDigest(code string) string {
	v := sha256.Sum256([]byte(code))
	return hex.EncodeToString(v[:])
}
func pairLink(path string, c Config, b Backend, origin, dashboard string) (string, error) {
	if dashboard == "" {
		dashboard = origin + "/"
	}
	u, e := url.Parse(dashboard)
	if e != nil || u.Scheme+"://"+u.Host != origin || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("dashboard must be on the exact allowed origin, without query or fragment")
	}
	code := token()
	g := grant{fullDigest(code), time.Now().Add(5 * time.Minute), origin}
	if e = replace(grantPath(path, b.ID), encoded(g)); e != nil {
		return "", e
	}
	base := c.PublicBase
	if base == "" {
		base = "http://" + c.Listen
	}
	data := encoded(Data{"v": 1, "baseUrl": base, "backendId": b.ID, "code": code})
	return strings.TrimSuffix(dashboard, "#") + "#recorderPair=" + base64.RawURLEncoding.EncodeToString(data), nil
}
func (s service) exchange(w http.ResponseWriter, r *http.Request, b Backend) {
	if r.Method != "POST" {
		fail(w, 405, "method_not_allowed")
		return
	}
	if r.Header.Get("Origin") == "" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		fail(w, 403, "origin_and_json_required")
		return
	}
	var payload struct {
		Code string `json:"code"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if e := d.Decode(&payload); e != nil || d.Decode(&struct{}{}) != io.EOF || len(payload.Code) != 43 {
		fail(w, 403, "invalid_grant")
		return
	}
	h := s.hist[b.ID]
	h.Lock()
	defer h.Unlock()
	path := grantPath(s.cfgPath, b.ID)
	raw, e := os.ReadFile(path)
	var g grant
	if e != nil || json.Unmarshal(raw, &g) != nil || time.Now().After(g.Expires) {
		fail(w, 410, "grant_expired_or_used")
		return
	}
	if subtle.ConstantTimeCompare([]byte(g.Digest), []byte(fullDigest(payload.Code))) != 1 || g.Origin != r.Header.Get("Origin") {
		fail(w, 403, "invalid_grant")
		return
	}
	if os.Remove(path) != nil {
		fail(w, 410, "grant_expired_or_used")
		return
	}
	reply(w, 200, pairingData(s.c, b))
}
