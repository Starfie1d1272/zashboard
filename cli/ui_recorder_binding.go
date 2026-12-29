package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

type browserRecorderBinding struct {
	Version           int      `json:"version"`
	BaseURL           string   `json:"baseUrl"`
	BackendID         string   `json:"backendId"`
	ControllerURL     string   `json:"controllerUrl"`
	ControllerAliases []string `json:"controllerAliases,omitempty"`
	ReadToken         string   `json:"readToken"`
	ReceiptToken      string   `json:"receiptToken"`
	Authority         string   `json:"authority"`
}

var recorderBindingID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$")

func uuidString(raw []byte) string {
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

func canonicalBindingURL(input string, recorder bool) (string, bool) {
	if len(input) == 0 || len(input) > 4096 || strings.ContainsAny(input, "\r\n\t\x00") {
		return "", false
	}
	u, e := url.Parse(input)
	if e != nil || !oneOf(u.Scheme, "http", "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if recorder && u.Scheme == "http" && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return "", false
	}
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	return strings.TrimRight(u.String(), "/"), true
}

func validBindingToken(s string) bool {
	return len(s) >= 12 && len(s) <= 512 && !strings.Contains(s, ",") && strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' }) < 0
}

func validateBrowserRecorder(raw json.RawMessage, controllerURL string) (*browserRecorderBinding, bool) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true
	}
	if len(raw) == 0 {
		return nil, false
	}
	var b browserRecorderBinding
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&b) != nil || b.Version != 1 || !recorderBindingID.MatchString(b.BackendID) || !recorderBindingID.MatchString(b.Authority) || !validBindingToken(b.ReadToken) || !validBindingToken(b.ReceiptToken) || len(b.ControllerAliases) > 16 {
		return nil, false
	}
	base, ok := canonicalBindingURL(b.BaseURL, true)
	if !ok {
		return nil, false
	}
	b.BaseURL = base
	canonical, ok := canonicalBindingURL(controllerURL, false)
	if !ok {
		return nil, false
	}
	primary, ok := canonicalBindingURL(b.ControllerURL, false)
	if !ok {
		return nil, false
	}
	b.ControllerURL = primary
	matches := canonical == primary
	for i, alias := range b.ControllerAliases {
		value, ok := canonicalBindingURL(alias, false)
		if !ok {
			return nil, false
		}
		b.ControllerAliases[i] = value
		matches = matches || canonical == value
	}
	if !matches {
		return nil, false
	}
	return &b, true
}
