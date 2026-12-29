package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const uiSettingsHelp = `zashboard [--profile ID] ui settings get
zashboard [--profile ID] ui settings put < settings.json
zashboard [--profile ID] ui settings import FILE
zashboard [--profile ID] ui settings export NEW_FILE
zashboard [--profile ID] ui settings delete

Manage only the Controller's shared Zashboard panel settings, not its runtime configuration or browser local settings. put/import merge recognized portable preferences into the existing shared settings; refuse an unsafe or unknown setting rather than discard or resend it. get/export disclose only recognized portable preferences; export creates a new GUI-compatible JSON file. delete explicitly removes the entire shared Zashboard settings value (including any unsupported entries) and verifies absence. No remote URL fetch, automatic sync, browser storage access, or other KV key is provided.`

const dashboardSettingsLimit = 1 << 20

// These are the portable, value-constrained settings of src/store/settings.ts,
// src/store/connections.ts, src/store/logs.ts and src/constant/index.ts.
// Deliberately omit URL-bearing, arbitrary text/CSS, custom identities, raw
// regexes and runtime/cache/setup fields; config/ alone is not a safety boundary.
var dashboardBoolKeys = strings.Fields(`
auto-connection-check auto-disconnect-idle-udp auto-ip-check auto-sync-settings
auto-theme auto-upgrade auto-upgrade-core automatic-disconnection check-upgrade-core
disable-proxies-page-text-select disable-pull-to-refresh disconnect-on-rule-disable
display-global-by-mode display-latency-in-rule display-now-node-in-rule
group-proxies-by-provider hide-unavailable-proxies independent-latency-test ipv6-test
is-sidebar-collapsed manage-hidden-group-mode resolve-client-hostname
scroll-animation-effect search-hidden-columns show-full-proxy-chain
show-selected-for-now-node show-statistics-when-sidebar-collapsed split-overview-page
swipe-in-pages swipe-in-tabs topology-apply-connection-filter truncate-proxy-name
two-columns use-smart-group-sort connection-show-closed-only log-filter-enabled quick-filter-enabled
`)

var dashboardNumberKeys = map[string][2]int64{
	"blur-intensity": {0, 100}, "dashboard-transparent": {0, 100},
	"auto-disconnect-idle-udp-time": {1, 86400}, "low-latency": {0, 120000},
	"medium-latency": {0, 120000}, "min-proxy-card-width": {1, 5000},
	"number-of-charts-in-sidebar": {1, 3}, "proxy-group-icon-margin": {0, 1000},
	"proxy-group-icon-size": {0, 1000}, "speedtest-timeout": {1, 120000},
	"log-retention-limit": {1, 1000000},
}

var dashboardEnums = map[string]string{
	"default-theme": "light dark light-neutral dark-neutral light-monet dark-monet halloween forest dracula night dim nord sunset abyss cupcake dark-daisyui5",
	"dark-theme":    "light dark light-neutral dark-neutral light-monet dark-monet halloween forest dracula night dim nord sunset abyss cupcake dark-daisyui5",
	"language":      "en-US zh-CN zh-TW ru-RU", "font": "MiSans SarasaUi PingFang FiraSans SystemUI",
	"emoji": "twemoji noto-color-emoji", "geoip-info-api": "ipip.net ip.sb ipwho.is ipapi.is",
	"ip-check-primary-api":   "ipip.net ip.sb ipwho.is ipapi.is",
	"ip-check-secondary-api": "ipip.net ip.sb ipwho.is ipapi.is",
	"earth-ip-info-api":      "ipip.net ip.sb ipwho.is ipapi.is", "earth-visual-mode": "flat space",
	"earth-projection": "3d 2d", "proxy-folder-mode-setting": "auto on off",
	"speedtest-mode": "core dashboard", "proxy-search-mode": "global group",
	"proxy-provider-search-mode": "global group", "proxy-sort-type": "defaultsort nameasc namedesc latencyasc latencydesc",
	"proxy-preview-type": "auto dots bar", "proxy-card-size": "small large",
	"connection-display-style": "auto card table", "proxy-chain-direction": "normal reverse",
	"connection-table-size": "small large", "table-width-mode": "auto manual",
	"rule-display-style": "card table", "log-display-style": "card table",
	"connection-sort-direction":                "asc desc",
	"connection-sort-type":                     "host chains rule type connectTime download downloadSpeed upload uploadSpeed sourceIP inboundUser",
	"connection-history-auto-cleanup-interval": "never week month quarter",
	"log-level": "trace debug info warning error fatal panic",
}

const dashboardColumns = "close type process host rule chains outbound dlSpeed ulSpeed dl ul connectTime sourceIP sourcePort sniffHost destination destinationType geoip remoteAddress inboundUser"
const dashboardCards = "ChartsCard NetworkCard ProviderTrafficOverview TopologyCharts EarthGlobeCard ConnectionHistory RuleHitCountCard"
const dashboardMenu = "generalSettings backendSettings proxySettings connectionSettings overviewSettings"

func enumArray(value, allowed string) bool {
	var items []string
	if json.Unmarshal([]byte(value), &items) != nil || items == nil || len(items) > 32 {
		return false
	}
	for _, item := range items {
		if !oneOf(item, strings.Fields(allowed)...) {
			return false
		}
	}
	return true
}

// Enforce exact members even inside a string-encoded structured preference.
func dashboardCardRow(raw []byte) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || fields[key] != nil || !oneOf(key, "card", "visible") {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	end, err := d.Token()
	return fields, err == nil && end == json.Delim('}') && len(fields) == 2
}

func dashboardValueOK(key, value string) bool {
	name, ok := strings.CutPrefix(key, "config/")
	if !ok || len(value) > 16384 {
		return false
	}
	if oneOf(name, dashboardBoolKeys...) {
		return oneOf(value, "true", "false")
	}
	if bounds, ok := dashboardNumberKeys[name]; ok {
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && strconv.FormatInt(n, 10) == value && n >= bounds[0] && n <= bounds[1]
	}
	if choices, ok := dashboardEnums[name]; ok {
		return oneOf(value, strings.Fields(choices)...)
	}
	switch name {
	case "connection-table-columns":
		return enumArray(value, dashboardColumns)
	case "settings-menu-order":
		return enumArray(value, dashboardMenu)
	case "connection-card-lines":
		var rows []json.RawMessage
		if json.Unmarshal([]byte(value), &rows) != nil || rows == nil || len(rows) > 32 {
			return false
		}
		for _, row := range rows {
			if !enumArray(string(row), dashboardColumns) {
				return false
			}
		}
		return true
	case "overview-card-order":
		var rows []json.RawMessage
		if json.Unmarshal([]byte(value), &rows) != nil || rows == nil || len(rows) > 32 {
			return false
		}
		for _, rawRow := range rows {
			row, ok := dashboardCardRow(rawRow)
			if !ok {
				return false
			}
			var card string
			if len(row) != 2 || json.Unmarshal(row["card"], &card) != nil ||
				!oneOf(card, strings.Fields(dashboardCards)...) ||
				!oneOf(string(row["visible"]), "true", "false") {
				return false
			}
		}
		return true
	}
	return false
}

type dashboardSettingsView struct {
	Settings map[string]string `json:"settings"`
	Present  bool              `json:"present"`
	Omitted  int               `json:"omitted"`
}

// Parse the exact JSON shape, including duplicate-key rejection. The GUI
// serializes even structured preferences as strings in localStorage; primitive
// booleans and numbers are normalized to the same representation as String().
func parseDashboardSettings(raw []byte, token string) (dashboardSettingsView, error) {
	view := dashboardSettingsView{Settings: map[string]string{}}
	if len(raw) > dashboardSettingsLimit || !utf8.Valid(raw) {
		return view, fmt.Errorf("settings size or encoding is invalid")
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return view, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return view, fmt.Errorf("settings must be a JSON object")
	}
	view.Present = true
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || seen[key] {
			return view, fmt.Errorf("invalid or repeated settings key")
		}
		seen[key] = true
		var val any
		if err := d.Decode(&val); err != nil {
			return view, fmt.Errorf("invalid settings value")
		}
		var value string
		switch v := val.(type) {
		case string:
			value = v
		case bool:
			value = strconv.FormatBool(v)
		case json.Number:
			value = v.String()
		default:
			view.Omitted++
			continue
		}
		if !dashboardValueOK(key, value) || (token != "" && (strings.Contains(value, token) || strings.Contains(key, token))) {
			view.Omitted++
			continue
		}
		view.Settings[key] = value
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return view, fmt.Errorf("invalid settings object")
	}
	if _, err := d.Token(); err != io.EOF {
		return view, fmt.Errorf("unexpected trailing data")
	}
	return view, nil
}

func readDashboardSettings(c *controllerClient, ctx context.Context) (dashboardSettingsView, *commandError) {
	var raw json.RawMessage
	if e := c.request(ctx, http.MethodGet, []string{"storage", "zashboard"}, nil, nil, &raw); e != nil {
		return dashboardSettingsView{}, e
	}
	view, err := parseDashboardSettings(raw, c.token)
	if err != nil {
		return view, unknown("invalid_settings_response", "Controller shared settings are not a valid bounded UTF-8 JSON object or null")
	}
	return view, nil
}

func dashboardInput(reader io.Reader) ([]byte, *commandError) {
	if reader == nil {
		return nil, usage("Provide a settings JSON object on standard input")
	}
	raw, err := io.ReadAll(io.LimitReader(reader, dashboardSettingsLimit+1))
	if err != nil || len(raw) > dashboardSettingsLimit || !utf8.Valid(raw) {
		return nil, failure("invalid_settings_input", "Settings input must be readable UTF-8 JSON and at most 1 MiB")
	}
	return raw, nil
}

func (a *application) uiSettingsCommand(ctx context.Context, args []string) result {
	if len(args) == 0 || !oneOf(args[0], "get", "put", "import", "export", "delete") {
		return invalid("ui settings", uiSettingsHelp)
	}
	sub := args[0]
	op := "ui settings " + sub
	fileOp := oneOf(sub, "import", "export")
	if (!fileOp && len(args) != 1) || (fileOp && (len(args) != 2 || args[1] == "" || strings.HasPrefix(args[1], "--"))) {
		return invalid(op, uiSettingsHelp)
	}
	var input dashboardSettingsView
	if oneOf(sub, "put", "import") {
		reader := a.in
		if sub == "import" && args[1] != "-" {
			f, err := os.Open(args[1])
			if err != nil {
				return failed(op, "", failure("settings_import", "Cannot open settings file"))
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil || !info.Mode().IsRegular() {
				return failed(op, "", failure("settings_import", "Settings import requires a regular file"))
			}
			reader = f
		}
		raw, e := dashboardInput(reader)
		if e != nil {
			return failed(op, "", e)
		}
		var err error
		input, err = parseDashboardSettings(raw, "")
		if err != nil || !input.Present || len(input.Settings) == 0 || input.Omitted != 0 {
			return failed(op, "", failure("invalid_settings_input", "Provide a nonempty object containing only recognized, constrained portable dashboard preferences; no unknown or unsafe fields are written"))
		}
	}

	p, c, e := a.target()
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	before, e := readDashboardSettings(c, ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	switch sub {
	case "get":
		data, _ := json.MarshalIndent(before.Settings, "", "  ")
		return verified(op, p.ID, before, fmt.Sprintf("Shared dashboard settings: %d portable preferences, %d omitted\n%s", len(before.Settings), before.Omitted, data))
	case "export":
		raw, err := json.MarshalIndent(before.Settings, "", "  ")
		if err != nil || len(raw)+1 > dashboardSettingsLimit {
			return failed(op, p.ID, failure("settings_export", "Could not encode bounded settings file"))
		}
		f, err := os.OpenFile(args[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return failed(op, p.ID, failure("settings_export", "Use a new writable settings file; existing files are never overwritten"))
		}
		_, err = f.Write(append(raw, '\n'))
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return failed(op, p.ID, failure("settings_export", "Settings file write failed; inspect the new output file before retrying"))
		}
		return verified(op, p.ID, map[string]any{"present": before.Present, "exported": len(before.Settings), "omitted": before.Omitted}, fmt.Sprintf("Exported %d portable dashboard preferences; %d omitted", len(before.Settings), before.Omitted))
	case "delete":
		if !before.Present {
			return verified(op, p.ID, map[string]any{"present": false, "changed": false}, "No shared dashboard settings to delete")
		}
		if e := c.request(ctx, http.MethodDelete, []string{"storage", "zashboard"}, nil, nil, nil); e != nil {
			return failed(op, p.ID, e)
		}
		after, e := readDashboardSettings(c, ctx)
		if e != nil || after.Present {
			return failed(op, p.ID, unknown("settings_delete_unconfirmed", "Shared settings deletion was not confirmed by readback; inspect state before retrying"))
		}
		return verified(op, p.ID, map[string]any{"present": false, "changed": true}, "Shared dashboard settings deleted and verified absent")
	default:
		if before.Omitted != 0 {
			return failed(op, p.ID, failure("settings_merge_blocked", "Existing shared settings contain unsupported or unsafe values; merge would require resending or dropping them, so nothing was written"))
		}
		merged := maps.Clone(before.Settings)
		for key, value := range input.Settings {
			if c.token != "" && (strings.Contains(value, c.token) || strings.Contains(key, c.token)) {
				return failed(op, p.ID, failure("invalid_settings_input", "A supplied setting is unsafe; nothing was written"))
			}
			merged[key] = value
		}
		raw, err := json.Marshal(merged)
		if err != nil || len(raw) > dashboardSettingsLimit {
			return failed(op, p.ID, failure("settings_size", "Merged settings exceed the 1 MiB Controller limit; nothing was written"))
		}
		if before.Present && maps.Equal(before.Settings, merged) {
			return verified(op, p.ID, map[string]any{"present": true, "changed": false, "count": len(merged)}, "Shared dashboard preferences already match")
		}
		if e := c.request(ctx, http.MethodPut, []string{"storage", "zashboard"}, nil, merged, nil); e != nil {
			return failed(op, p.ID, e)
		}
		after, e := readDashboardSettings(c, ctx)
		if e != nil || !after.Present || after.Omitted != 0 || !maps.Equal(after.Settings, merged) {
			return failed(op, p.ID, unknown("settings_write_unconfirmed", "Shared settings write did not match the complete readback; inspect state before retrying"))
		}
		return verified(op, p.ID, map[string]any{"present": true, "changed": true, "count": len(merged)}, "Shared dashboard preferences applied and verified")
	}
}
