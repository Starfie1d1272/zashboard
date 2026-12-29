package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"time"
)

const cliReceiptSource = "cli-receipt"
const dashboardReceiptSource = "dashboard-receipt"

var receiptSources = []string{dashboardReceiptSource, cliReceiptSource}

// The native CLI uses the same operation contract as the existing Recorder.
// RecordCLIOperation always supplies the CLI source; callers cannot relabel it.
type CLISelection = selection
type CLIOperation = operation

type CLIReceiptResult struct {
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	BackendID   string `json:"backendId,omitempty"`
	OperationID string `json:"operationId,omitempty"`
	HTTPStatus  int    `json:"httpStatus,omitempty"`
}

// RecordCLIOperation connects only to the already configured loopback Recorder.
// The caller is responsible for checking ownership of the canonical private
// configuration file before supplying it. Never return credentials or response
// bodies. An old service that cannot identify CLI sources receives no receipt.
func RecordCLIOperation(ctx context.Context, configPath, controllerURL string, op CLIOperation) CLIReceiptResult {
	result := CLIReceiptResult{State: "skipped", Reason: "controller_not_registered"}
	canonical, e := safeURL(controllerURL)
	if e != nil {
		return result
	}
	c, e := readConfig(configPath)
	if os.IsNotExist(e) {
		result.Reason = "recorder_not_configured"
		return result
	}
	if e != nil {
		return CLIReceiptResult{State: "unavailable", Reason: "recorder_configuration_unavailable"}
	}
	var selected *Backend
	for i := range c.Backends {
		b := &c.Backends[i]
		if b.URL == canonical || slices.Contains(b.Aliases, canonical) {
			if selected != nil {
				return CLIReceiptResult{State: "unavailable", Reason: "recorder_binding_ambiguous"}
			}
			selected = b
		}
	}
	if selected == nil {
		return result
	}
	result.BackendID = selected.ID
	if ctx.Err() != nil {
		result.State, result.Reason = "unavailable", "receipt_cancelled"
		return result
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	base := "http://" + c.Listen + "/v1/backends/" + selected.ID + "/"
	get := func(method, route, key string, body []byte, dst any) (int, bool) {
		req, e := http.NewRequestWithContext(ctx, method, base+route, bytes.NewReader(body))
		if e != nil {
			return 0, false
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, e := client.Do(req)
		if e != nil {
			return 0, false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, false
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
		return resp.StatusCode, e == nil && len(raw) <= 65536 && json.Unmarshal(raw, dst) == nil
	}
	var caps struct {
		Version           int      `json:"version"`
		BackendID         string   `json:"backendId"`
		ControllerURL     string   `json:"controllerUrl"`
		ControllerAliases []string `json:"controllerAliases"`
		Receipt           bool     `json:"receipt"`
		ReceiptSources    []string `json:"receiptSources"`
	}
	status, ok := get(http.MethodGet, "capabilities", selected.Read, nil, &caps)
	if !ok {
		result.State, result.Reason, result.HTTPStatus = "unavailable", "recorder_capabilities_unavailable", status
		return result
	}
	if caps.Version != 1 || caps.BackendID != selected.ID || caps.ControllerURL != selected.URL ||
		(canonical != caps.ControllerURL && !slices.Contains(caps.ControllerAliases, canonical)) {
		result.State, result.Reason = "unavailable", "recorder_binding_mismatch"
		return result
	}
	if !caps.Receipt || !slices.Contains(caps.ReceiptSources, cliReceiptSource) {
		result.Reason = "recorder_cli_receipt_unsupported"
		return result
	}
	if ctx.Err() != nil {
		result.State, result.Reason = "unavailable", "receipt_cancelled"
		return result
	}
	op.Source = cliReceiptSource
	// The selected Recorder filters its own credentials at persistence too;
	// redact them before transmission as a second boundary.
	secrets := []string{selected.Read, selected.Receipt, selected.Secret}
	op.Group = redactString(op.Group, secrets)
	op.Requested = redactString(op.Requested, secrets)
	if op.Before != nil {
		op.Before = redact(op.Before, secrets).(*selection)
	}
	if op.Observed != nil {
		op.Observed = redact(op.Observed, secrets).(*selection)
	}
	body, e := json.Marshal(op)
	if e != nil || len(body) > 16384 {
		result.State, result.Reason = "rejected", "receipt_exceeds_request_limit"
		return result
	}
	result.OperationID = op.ID
	var ack struct {
		ID     string `json:"id"`
		Stored bool   `json:"stored"`
	}
	status, ok = get(http.MethodPost, "operations", selected.Receipt, body, &ack)
	result.HTTPStatus = status
	if ok && ack.ID == op.ID && ack.Stored {
		result.State, result.Reason = "stored", ""
		return result
	}
	if status >= 400 && status < 500 {
		result.State, result.Reason = "rejected", "recorder_rejected_receipt"
	} else {
		result.State, result.Reason = "unknown", "receipt_storage_unconfirmed"
	}
	return result
}
