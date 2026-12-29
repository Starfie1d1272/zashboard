package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sync"
	"time"
)

type browserProfile struct {
	ID        string                  `json:"id"`
	URL       string                  `json:"url"`
	Secret    string                  `json:"secret"`
	Session   string                  `json:"session"`
	BindingID string                  `json:"bindingId"`
	Recorder  *browserRecorderBinding `json:"recorder,omitempty"`
}
type uiBootstrap struct {
	mu                     sync.Mutex
	nonce                  string
	expiry                 time.Time
	sessionExpiry          time.Time
	profile                browserProfile
	consumed, acknowledged bool
	ack                    chan struct{}
}

func newUIBootstrap(p profile, secret string) (*uiBootstrap, error) {
	var random [80]byte
	if _, e := rand.Read(random[:]); e != nil {
		return nil, e
	}
	return &uiBootstrap{nonce: hex.EncodeToString(random[:32]), expiry: time.Now().Add(2 * time.Minute), sessionExpiry: time.Now().Add(8 * time.Hour), profile: browserProfile{ID: p.ID, URL: p.Endpoint, Secret: secret, Session: hex.EncodeToString(random[32:64]), BindingID: uuidString(random[64:])}, ack: make(chan struct{})}, nil
}

func (b *uiBootstrap) handler(origin string, static http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.zashboard/bootstrap" && r.URL.Path != "/.zashboard/bootstrap/ack" && r.URL.Path != "/.zashboard/bootstrap/resume" && r.URL.Path != "/.zashboard/bootstrap/recorder" {
			static.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodPost || r.Header.Get("Origin") != origin || "http://"+r.Host != origin {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if e != nil || media != "application/json" {
			http.Error(w, "Invalid bootstrap request", 400)
			return
		}
		var input struct {
			Nonce    string          `json:"nonce"`
			Session  string          `json:"session"`
			Recorder json.RawMessage `json:"recorder"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if e = dec.Decode(&input); e != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "Invalid bootstrap request", 400)
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if r.URL.Path == "/.zashboard/bootstrap/resume" || r.URL.Path == "/.zashboard/bootstrap/recorder" {
			if time.Now().After(b.sessionExpiry) {
				b.profile.Secret = ""
				b.profile.Recorder = nil
				http.Error(w, "Bootstrap session expired", 403)
				return
			}
			if input.Nonce != "" || !b.acknowledged || subtle.ConstantTimeCompare([]byte(input.Session), []byte(b.profile.Session)) != 1 {
				http.Error(w, "Bootstrap session invalid", 403)
				return
			}
			if r.URL.Path == "/.zashboard/bootstrap/recorder" {
				binding, ok := validateBrowserRecorder(input.Recorder, b.profile.URL)
				if !ok {
					http.Error(w, "Invalid Recorder binding", 400)
					return
				}
				b.profile.Recorder = binding
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if input.Recorder != nil {
				http.Error(w, "Invalid bootstrap request", 400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(b.profile)
			return
		}
		if input.Recorder != nil || input.Session != "" || time.Now().After(b.expiry) || subtle.ConstantTimeCompare([]byte(input.Nonce), []byte(b.nonce)) != 1 {
			http.Error(w, "Bootstrap expired or invalid", 403)
			return
		}
		if r.URL.Path == "/.zashboard/bootstrap" {
			if b.consumed {
				http.Error(w, "Bootstrap already used", 409)
				return
			}
			b.consumed = true
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(b.profile)
			return
		}
		if !b.consumed || b.acknowledged {
			http.Error(w, "Invalid bootstrap state", 409)
			return
		}
		b.acknowledged = true
		close(b.ack)
		w.WriteHeader(http.StatusNoContent)
	})
}
