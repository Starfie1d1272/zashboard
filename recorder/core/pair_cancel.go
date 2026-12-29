package recorder

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

// Owner-only cancellation shares the exchange/config lock. A tombstone makes
// repeated cancellation of the same current request verifiable, without
// modifying the backend's credentials, origins or aliases.
func pairCancelCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("pair-cancel", flag.ContinueOnError)
	f.SetOutput(out)
	path := f.String("config", defaultPath(), "private Recorder configuration")
	id := f.String("id", "", "stable backend ID")
	requestID := f.String("request-id", "", "managed pairing request ID")
	if e := f.Parse(args); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil
		}
		return e
	}
	decoded, e := base64.RawURLEncoding.DecodeString(*requestID)
	if f.NArg() != 0 || !validID.MatchString(*id) || e != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != *requestID {
		return errors.New("expected stable backend and exact managed request ID")
	}
	data := Data{"requestId": *requestID, "backendId": *id, "state": "unavailable"}
	finish := func(state string, issued bool) error {
		data["state"] = state
		if state == "cancelled" {
			data["credentialsMayHaveBeenIssued"] = issued
		}
		if e := json.NewEncoder(out).Encode(data); e != nil {
			return e
		}
		if state != "cancelled" {
			return fmt.Errorf("managed pairing cancellation not confirmed: %s", state)
		}
		return nil
	}
	lock, e := configLock(*path)
	if e != nil {
		return finish("unavailable", false)
	}
	defer lock.Close()
	c, e := readConfig(*path)
	if e != nil {
		return finish("unavailable", false)
	}
	if _, e := backend(c, *id); e != nil {
		return finish("unknown", false)
	}
	grantFile := grantPath(*path, *id)
	raw, e := os.ReadFile(grantFile)
	var g grant
	switch {
	case os.IsNotExist(e):
		return finish("unknown", false)
	case e != nil || json.Unmarshal(raw, &g) != nil:
		return finish("unavailable", false)
	case g.RequestID != *requestID || g.Controller == "":
		return finish("unknown", false)
	case g.State == "bound":
		return finish("bound", false)
	case time.Now().After(g.Expires):
		return finish("expired", false)
	case g.State == "cancelled":
		return finish("cancelled", g.CredentialsMayHaveBeenIssued)
	case g.State != "issued" && g.State != "exchanged":
		return finish("unavailable", false)
	}
	g.CredentialsMayHaveBeenIssued = g.State == "exchanged"
	g.State, g.Digest, g.AckDigest = "cancelled", "", ""
	if e := replace(grantFile, encoded(g)); e != nil {
		return finish("unavailable", false)
	}
	return finish("cancelled", g.CredentialsMayHaveBeenIssued)
}
