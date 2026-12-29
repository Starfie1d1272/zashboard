package recorder

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type grant struct {
	Digest                       string
	Expires                      time.Time
	Origin                       string
	Controller                   string `json:",omitempty"`
	RequestID                    string `json:",omitempty"`
	State                        string `json:",omitempty"`
	AckDigest                    string `json:",omitempty"`
	CredentialsMayHaveBeenIssued bool   `json:",omitempty"`
}

func pairingData(c Config, b Backend) Data {
	base := c.PublicBase
	if base == "" {
		base = "http://" + c.Listen
	}
	return Data{"version": 1, "baseUrl": base, "backendId": b.ID, "readToken": b.Read, "receiptToken": b.Receipt, "controllerUrl": b.URL, "controllerAliases": append([]string{}, b.Aliases...)}
}
func grantPath(config, id string) string { return filepath.Join(filepath.Dir(config), ".pair-"+id) }
func configLock(config string) (*os.File, error) {
	return lockJournal(config + ".lock")
}
func managedGrantAvailable(config, id string) error {
	raw, e := os.ReadFile(grantPath(config, id))
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var old grant
	if json.Unmarshal(raw, &old) != nil || (time.Now().Before(old.Expires) && old.State != "bound" && old.State != "cancelled") {
		return errors.New("an authorization is already pending")
	}
	return nil
}
func fullDigest(code string) string {
	v := sha256.Sum256([]byte(code))
	return hex.EncodeToString(v[:])
}
func loopbackEndpoint(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1", "localhost":
		return true
	default:
		return false
	}
}
func validManagedPair(c Config, b Backend, origin, controller string) bool {
	return loopbackEndpoint("http://"+c.Listen) &&
		(c.PublicBase == "" || loopbackEndpoint(c.PublicBase)) &&
		loopbackEndpoint(origin) && loopbackEndpoint(b.URL) &&
		loopbackEndpoint(controller) && (controller == b.URL || slices.Contains(b.Aliases, controller))
}
func pairDashboard(origin, dashboard string) (string, error) {
	if dashboard == "" {
		dashboard = origin + "/"
	}
	u, e := url.Parse(dashboard)
	if e != nil || u.Scheme+"://"+u.Host != origin || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("dashboard must be on the exact allowed origin, without query or fragment")
	}
	return dashboard, nil
}
func pairLink(path string, c Config, b Backend, origin, dashboard, controller string) (string, error) {
	dashboard, e := pairDashboard(origin, dashboard)
	if e != nil {
		return "", e
	}
	code := token()
	if controller != "" && !validManagedPair(c, b, origin, controller) {
		return "", errors.New("managed authorization requires the exact registered loopback Controller, Dashboard and Recorder")
	}
	g := grant{Digest: fullDigest(code), Expires: time.Now().Add(5 * time.Minute), Origin: origin, Controller: controller}
	if controller != "" {
		// Never replace another unfinished managed or ordinary grant.
		if e := managedGrantAvailable(path, b.ID); e != nil {
			return "", e
		}
		g.RequestID, g.State = token(), "issued"
	}
	if e = replace(grantPath(path, b.ID), encoded(g)); e != nil {
		return "", e
	}
	base := c.PublicBase
	if base == "" {
		base = "http://" + c.Listen
	}
	payload := Data{"v": 1, "baseUrl": base, "backendId": b.ID, "code": code}
	if controller != "" {
		payload["managedController"] = controller
		payload["requestId"] = g.RequestID
	}
	data := encoded(payload)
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
		Code              string `json:"code"`
		ManagedController string `json:"managedController,omitempty"`
		RequestID         string `json:"requestId,omitempty"`
		Ack               string `json:"ack,omitempty"`
		AlreadyBound      bool   `json:"alreadyBound,omitempty"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if e := d.Decode(&payload); e != nil || d.Decode(&struct{}{}) != io.EOF {
		fail(w, 403, "invalid_grant")
		return
	}
	h := s.hist[b.ID]
	h.Lock()
	defer h.Unlock()
	// A concurrent status poll briefly holds the same lock. Give it a bounded
	// opportunity to finish before returning a recoverable busy response.
	lock, e := configLock(s.cfgPath)
	deadline := time.Now().Add(400 * time.Millisecond)
	for e != nil && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		lock, e = configLock(s.cfgPath)
	}
	if e != nil {
		fail(w, 503, "pairing_state_busy")
		return
	}
	defer lock.Close()
	if s.cfgPath != "" {
		disk, e := readConfig(s.cfgPath)
		if e != nil {
			fail(w, 503, "configuration_unavailable")
			return
		}
		current, e := backend(disk, b.ID)
		if e != nil || current.URL != b.URL || !slices.Contains(current.Origins, r.Header.Get("Origin")) {
			fail(w, 403, "origin_denied")
			return
		}
		b = current
	}
	path := grantPath(s.cfgPath, b.ID)
	raw, e := os.ReadFile(path)
	var g grant
	if e != nil || json.Unmarshal(raw, &g) != nil || time.Now().After(g.Expires) {
		fail(w, 410, "grant_expired_or_used")
		return
	}
	if g.Origin != r.Header.Get("Origin") || g.Controller != payload.ManagedController {
		fail(w, 403, "invalid_grant")
		return
	}
	matches := func(digest, value string) bool {
		return len(value) == 43 && subtle.ConstantTimeCompare([]byte(digest), []byte(fullDigest(value))) == 1
	}
	if g.Controller == "" {
		if payload.RequestID != "" || payload.Ack != "" || payload.AlreadyBound || !matches(g.Digest, payload.Code) {
			fail(w, 403, "invalid_grant")
			return
		}
		if os.Remove(path) != nil {
			fail(w, 410, "grant_expired_or_used")
			return
		}
		reply(w, 200, pairingData(s.c, b))
		return
	}
	if g.RequestID == "" || g.RequestID != payload.RequestID || !validManagedPair(s.c, b, g.Origin, g.Controller) {
		fail(w, 403, "invalid_grant")
		return
	}
	saveState := func() bool {
		if replace(path, encoded(g)) != nil {
			fail(w, 503, "pairing_state_unavailable")
			return false
		}
		return true
	}
	bound := func() { reply(w, 200, Data{"requestId": g.RequestID, "state": "bound"}) }
	if payload.Ack != "" {
		if payload.Code != "" || payload.AlreadyBound || (g.State != "exchanged" && g.State != "bound") || !matches(g.AckDigest, payload.Ack) {
			fail(w, 403, "invalid_grant")
			return
		}
		if g.State == "exchanged" {
			g.State = "bound"
			if !saveState() {
				return
			}
		}
		bound()
		return
	}
	if payload.AlreadyBound {
		// Prove an already restored authorization without reissuing credentials.
		if (g.State != "issued" && g.State != "bound") || g.AckDigest != "" || !matches(g.Digest, payload.Code) || !bearer(r, b.Read) {
			fail(w, 403, "invalid_grant")
			return
		}
		if g.State != "bound" {
			g.State = "bound"
			if !saveState() {
				return
			}
		}
		bound()
		return
	}
	if g.State != "issued" {
		fail(w, 410, "grant_expired_or_used")
		return
	}
	if !matches(g.Digest, payload.Code) {
		fail(w, 403, "invalid_grant")
		return
	}
	ack := token()
	g.State, g.Digest, g.AckDigest = "exchanged", "", fullDigest(ack)
	if !saveState() {
		return
	}
	data := pairingData(s.c, b)
	data["managedAck"] = ack
	reply(w, 200, data)
}

// Owner-only, local state inspection. It never prints codes, bearer tokens or
// acknowledgement secrets; pending/expired/unknown are not success.
func pairStatus(path, id, requestID string, wait int, out io.Writer) error {
	if !validID.MatchString(id) || len(requestID) != 43 || wait < 0 || wait > 120 {
		return errors.New("expected stable backend, request ID and wait between 0 and 120 seconds")
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		state := "unavailable"
		if lock, e := configLock(path); e == nil {
			// Read under the same lock as every config/grant write. Busy or
			// transient read errors keep waiting rather than reporting unknown.
			if c, e := readConfig(path); e == nil {
				if _, e := backend(c, id); e != nil {
					state = "unknown"
				} else {
					raw, e := os.ReadFile(grantPath(path, id))
					var g grant
					switch {
					case os.IsNotExist(e):
						state = "unknown"
					case e != nil || json.Unmarshal(raw, &g) != nil:
						// A corrupt or temporarily unreadable file is not proof of absence.
					case g.RequestID != requestID:
						state = "unknown"
					case time.Now().After(g.Expires):
						state = "expired"
						_ = os.Remove(grantPath(path, id))
					case g.State == "issued" || g.State == "exchanged" || g.State == "bound" || g.State == "cancelled":
						state = g.State
					}
				}
			}
			lock.Close()
		}
		if state == "bound" || state == "cancelled" || state == "expired" || state == "unknown" || !time.Now().Before(deadline) {
			if e := json.NewEncoder(out).Encode(Data{"requestId": requestID, "backendId": id, "state": state}); e != nil {
				return e
			}
			if state == "bound" {
				return nil
			}
			return fmt.Errorf("managed pairing not confirmed: %s", state)
		}
		time.Sleep(min(200*time.Millisecond, time.Until(deadline)))
	}
}
