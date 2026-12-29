package main

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
)

const localHistoryScope = "[--config PATH] --id ID"
const remoteHistoryScope = "--url RECORDER_URL --id ID --token-env ENV"

var historyCommandHelp = map[string]string{
	"init":            "zashboard history init [--config PATH] [--listen LOOPBACK:PORT] [--interval SECONDS] [--budget BYTES] [--public-base HTTPS_URL]\nCreate a new private configuration, never overwrite.",
	"add":             "zashboard history add [--config PATH] --id ID --url CONTROLLER_URL [--secret-env ENV] [--connections]\nAdd an explicit Controller binding.",
	"config":          "zashboard history config list|check [--config PATH]\nzashboard history config set [--config PATH] [--interval SECONDS] [--budget BYTES]\nzashboard history config set [--config PATH] --id ID [--connections=true|false] [--secret-env ENV]\nzashboard history config revoke [--config PATH] --id ID (--origin URL | --controller-alias URL)\nzashboard history config remove [--config PATH] --id ID\nSettings changes may require restarting the existing Recorder; retain history.",
	"serve":           "zashboard history serve [--config PATH]\nRun the existing Recorder in the foreground until stopped. Its journal locks prevent another writer.",
	"status":          "zashboard history status [--config PATH] [--id ID]\nzashboard history status " + remoteHistoryScope + "\nLocal status without ID checks all configured backends; degraded coverage is unknown, not success.",
	"doctor":          "zashboard history doctor [--config PATH] [--id ID]\nzashboard history doctor " + remoteHistoryScope,
	"capabilities":    "zashboard history capabilities " + localHistoryScope + "\nzashboard history capabilities " + remoteHistoryScope,
	"overview":        "zashboard history overview " + localHistoryScope + "\nzashboard history overview " + remoteHistoryScope,
	"diagnose":        "zashboard history diagnose (" + localHistoryScope + " | " + remoteHistoryScope + ") --provider NAME --target URL [--as-of RFC3339] [--fresh-seconds 300]",
	"query":           "zashboard history query (" + localHistoryScope + " | " + remoteHistoryScope + ") [--from RFC3339] [--to RFC3339] [--kind KIND] [--limit N] [--cursor TOKEN]\nOptional exact filters: --source --group --provider --node --target --host --connectionId --chain --providerChain --rule --rulePayload --destinationIP --process.\nUse --all for bounded pagination/JSONL, or --aggregate for observed connection deltas, not both.",
	"verify":          "zashboard history verify " + localHistoryScope + "\nOffline verified journal inspection; stop the existing collector first if it owns the lock.",
	"migration-check": "zashboard history migration-check " + localHistoryScope + "\nOffline compatibility check; stop the collector first.",
	"export-legacy":   "zashboard history export-legacy " + localHistoryScope + " --output NEW_FILE\nExport verified retained journal data, never overwrite.",
	"pair":            "zashboard [--json] history pair " + localHistoryScope + " --origin EXACT_ORIGIN [--dashboard URL] [--controller-alias URL] (--managed-link | --link)\nIssue a short-lived one-use browser link. Managed links are for the registered local Controller and Dashboard; the resulting requestId can be checked with pair-status. Do not log or forward the link unnecessarily.",
	"pair-status":     "zashboard history pair-status " + localHistoryScope + " --request-id ID [--wait SECONDS]\nBound means the browser acknowledged the authorization; pending/unknown is not success.",
	"pair-cancel":     "zashboard history pair-cancel " + localHistoryScope + " --request-id ID\nCancel only that unfinished managed request; no token, origin or existing binding is revoked. An exchanged request may already have issued credentials.",
	"version":         "zashboard [--json] history version\nRecorder protocol identity and exact unified product build.",
}

func hasTrueHistoryFlag(args []string, key string) bool {
	for _, arg := range args {
		if oneOf(arg, "--"+key, "-"+key, "--"+key+"=true", "-"+key+"=true") {
			return true
		}
	}
	return false
}

type recorderPairOutput struct {
	URL       string `json:"url"`
	RequestID string `json:"requestId,omitempty"`
}

func decodePairOutput(raw []byte, managed bool) (recorderPairOutput, bool) {
	out := recorderPairOutput{URL: string(raw)}
	u, e := url.Parse(out.URL)
	if e != nil || !oneOf(u.Scheme, "http", "https") || u.Host == "" || !strings.HasPrefix(u.Fragment, "recorderPair=") {
		return recorderPairOutput{}, false
	}
	payload, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(u.Fragment, "recorderPair="))
	var grant struct {
		RequestID string `json:"requestId"`
	}
	if e != nil || json.Unmarshal(payload, &grant) != nil {
		return recorderPairOutput{}, false
	}
	if managed && len(grant.RequestID) != 43 {
		return recorderPairOutput{}, false
	}
	out.RequestID = grant.RequestID
	return out, true
}
