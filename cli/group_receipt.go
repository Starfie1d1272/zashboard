package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"time"

	recorder "github.com/Starfie1d1272/zashboard/recorder/core"
)

type groupOperationAttempt struct {
	attempted bool
	operation recorder.CLIOperation
}

func selectionForReceipt(group proxyResource) *recorder.CLISelection {
	return &recorder.CLISelection{Now: group.Now, Fixed: group.Fixed}
}

func (a *groupOperationAttempt) begin(ctx context.Context, args []string, before proxyResource) {
	if a == nil || ctx.Err() != nil {
		return
	}
	a.attempted = true
	a.operation = recorder.CLIOperation{
		Action: args[0], At: time.Now().UTC().Format(time.RFC3339Nano), Group: before.Name,
		Outcome: "unknown", Before: selectionForReceipt(before),
	}
	if args[0] == "select" {
		a.operation.Requested = args[2]
	}
}
func (a *groupOperationAttempt) rejected(e *commandError) {
	if a == nil || !a.attempted {
		return
	}
	if e.Code == "usage" || e.Code == "invalid_request" {
		a.attempted = false
		return
	}
	if e.HTTPStatus >= 400 && e.HTTPStatus < 500 {
		a.operation.Outcome = "rejected"
	}
}
func (a *groupOperationAttempt) accepted() {
	if a != nil && a.attempted {
		a.operation.Outcome = "accepted"
	}
}
func (a *groupOperationAttempt) observe(group proxyResource) {
	if a == nil || !a.attempted || a.operation.Outcome != "accepted" {
		return
	}
	a.operation.Observed = selectionForReceipt(group)
	start, _ := time.Parse(time.RFC3339Nano, a.operation.At)
	now := time.Now().UTC()
	if !now.Before(start) {
		a.operation.ObservedAt = now.Format(time.RFC3339Nano)
	}
}

func privateRecorderConfigFile(dir string) (string, error) {
	path := filepath.Join(dir, "config.json")
	info, e := os.Lstat(path)
	if e != nil {
		return "", e
	}
	if !info.Mode().IsRegular() || info.Size() > stateLimit || !privateStateFile(path, info) {
		return "", errors.New("recorder config not private or invalid")
	}
	return path, nil
}

func redactReceiptSelection(s *recorder.CLISelection, token string) *recorder.CLISelection {
	if s == nil {
		return nil
	}
	out := &recorder.CLISelection{}
	if s.Now != nil {
		v := redactRuntimeString(*s.Now, token)
		out.Now = &v
	}
	if s.Fixed != nil {
		v := redactRuntimeString(*s.Fixed, token)
		out.Fixed = &v
	}
	return out
}

func (a *application) finishGroupReceipt(ctx context.Context, p profile, c *controllerClient, attempt *groupOperationAttempt, disabled bool, r result) result {
	receipt := recorder.CLIReceiptResult{State: "skipped", Reason: "operation_not_attempted"}
	if disabled {
		receipt.Reason = "disabled_by_option"
	} else if attempt != nil && attempt.attempted {
		if p.Transport != "http" {
			receipt.Reason = "controller_transport_unsupported"
		} else {
			resolve := a.receiptConfigPath
			if resolve == nil {
				resolve = canonicalRecorderReceiptConfig
			}
			path, e := resolve()
			switch {
			case os.IsNotExist(e):
				receipt.Reason = "recorder_not_configured"
			case e != nil:
				receipt.State, receipt.Reason = "unavailable", "recorder_configuration_unavailable"
			case ctx.Err() != nil:
				receipt.State, receipt.Reason = "unavailable", "receipt_cancelled"
			default:
				var random [16]byte
				if _, err := rand.Read(random[:]); err != nil {
					receipt.State, receipt.Reason = "unavailable", "receipt_identity_unavailable"
				} else {
					op := attempt.operation
					op.ID = uuidString(random[:])
					op.Group = redactRuntimeString(op.Group, c.token)
					op.Requested = redactRuntimeString(op.Requested, c.token)
					op.Before = redactReceiptSelection(op.Before, c.token)
					op.Observed = redactReceiptSelection(op.Observed, c.token)
					receipt = recorder.RecordCLIOperation(ctx, path, p.Endpoint, op)
				}
			}
		}
	}
	data, ok := r.Data.(map[string]any)
	if !ok {
		data = map[string]any{}
	}
	data["operationReceipt"] = receipt
	r.Data = data
	// A receipt is an ancillary local observation. It never changes the
	// mutation's state, exit code or earlier cleanup decisions.
	if r.Error == nil {
		if receipt.State == "stored" {
			r.human += "; Recorder operation receipt stored."
		} else if receipt.State != "skipped" {
			r.human += "; Recorder receipt not confirmed."
		}
	}
	return r
}
