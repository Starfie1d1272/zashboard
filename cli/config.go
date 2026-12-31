package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const configHelp = `zashboard config get [FIELD]
zashboard config set FIELD VALUE
zashboard config reload (--current | --path CONTROLLER_PATH | --payload-stdin) [--force] [--expect FIELD=VALUE]

Read and change runtime configuration only. Reload applies a config without writing its source.
--path is absolute on the Controller host. --payload-stdin sends UTF-8 config through stdin without echoing it.
--force also applies listener changes. --expect checks one explicit runtime postcondition after reload.
Fields: port, socks-port, redir-port, tproxy-port, mixed-port, allow-lan, bind-address,
mode, log-level, ipv6, sniffing, tcp-concurrent, find-process-mode, interface-name,
tun.enable, tun.stack, tun.auto-route, tun.auto-detect-interface, tuic-server.enable, tuic-server.listen.
Passwords, authentication settings and private keys are intentionally not exposed.`

type configValueType struct {
	kind  string
	enums []string
}

var configFields = map[string]configValueType{
	"port":                      {kind: "port"},
	"socks-port":                {kind: "port"},
	"redir-port":                {kind: "port"},
	"tproxy-port":               {kind: "port"},
	"mixed-port":                {kind: "port"},
	"allow-lan":                 {kind: "bool"},
	"bind-address":              {kind: "ip-or-star"},
	"mode":                      {kind: "enum", enums: []string{"rule", "global", "direct"}},
	"log-level":                 {kind: "enum", enums: []string{"silent", "error", "warning", "info", "debug"}},
	"ipv6":                      {kind: "bool"},
	"sniffing":                  {kind: "bool"},
	"tcp-concurrent":            {kind: "bool"},
	"find-process-mode":         {kind: "enum", enums: []string{"always", "strict", "off"}},
	"interface-name":            {kind: "text"},
	"tun.enable":                {kind: "bool"},
	"tun.stack":                 {kind: "enum", enums: []string{"system", "gvisor", "mixed", "mips"}},
	"tun.auto-route":            {kind: "bool"},
	"tun.auto-detect-interface": {kind: "bool"},
	"tuic-server.enable":        {kind: "bool"},
	"tuic-server.listen":        {kind: "listen"},
}

func (t configValueType) parse(input string) (any, bool) {
	switch t.kind {
	case "bool":
		if oneOf(input, "true", "false") {
			return input == "true", true
		}
	case "port":
		if n, err := strconv.ParseUint(input, 10, 16); err == nil {
			return int(n), true
		}
	case "enum":
		s := strings.ToLower(input)
		if slices.Contains(t.enums, s) {
			return s, true
		}
	case "ip-or-star":
		if input == "*" {
			return input, true
		}
		if addr, err := netip.ParseAddr(input); err == nil {
			return addr.String(), true
		}
	case "listen":
		if host, port, err := net.SplitHostPort(input); err == nil {
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || n == 0 {
				return nil, false
			}
			if host != "" {
				addr, err := netip.ParseAddr(host)
				if err != nil {
					return nil, false
				}
				host = addr.String()
			}
			return net.JoinHostPort(host, strconv.FormatUint(n, 10)), true
		}
	case "text":
		if len(input) <= 128 && utf8.ValidString(input) && strings.IndexFunc(input, unicode.IsControl) < 0 {
			return input, true
		}
	}
	return nil, false
}

func configInput(field, value string) (any, *commandError) {
	t, ok := configFields[field]
	if !ok {
		return nil, usage("Unknown or protected configuration field; see zashboard config --help")
	}
	v, ok := t.parse(value)
	if !ok {
		var acceptable string
		switch t.kind {
		case "bool":
			acceptable = "true or false"
		case "port":
			acceptable = "a port number from 0 (disabled) to 65535"
		case "enum":
			acceptable = strings.Join(t.enums, ", ")
		case "ip-or-star":
			acceptable = "an IP address or *"
		case "listen":
			acceptable = "an IP address and nonzero port, or :PORT"
		default:
			acceptable = "text up to 128 bytes without control characters"
		}
		return nil, usage(fmt.Sprintf("Invalid value for %s; use %s", field, acceptable))
	}
	return v, nil
}

type runtimeConfig map[string]json.RawMessage

func getRuntimeConfig(ctx context.Context, c *controllerClient) (runtimeConfig, *commandError) {
	var doc runtimeConfig
	e := c.request(ctx, http.MethodGet, []string{"configs"}, nil, nil, &doc)
	if e == nil && len(doc) == 0 {
		e = unknown("invalid_config_response", "Controller returned no usable runtime configuration")
	}
	return doc, e
}

func configObserved(doc runtimeConfig, name, token string) (any, bool) {
	group, field, nested := strings.Cut(name, ".")
	if nested {
		var child runtimeConfig
		if json.Unmarshal(doc[group], &child) != nil {
			return nil, false
		}
		doc = child
	} else {
		field = group
	}
	raw := doc[field]
	t := configFields[name]
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	switch t.kind {
	case "bool":
		var v bool
		err := json.Unmarshal(raw, &v)
		return v, err == nil
	case "port":
		var v int
		if json.Unmarshal(raw, &v) == nil && v >= 0 && v <= 65535 {
			return v, true
		}
	default:
		var v string
		if json.Unmarshal(raw, &v) == nil && (token == "" || !strings.Contains(v, token)) {
			return t.parse(v)
		}
	}
	return nil, false
}

func (a *application) configCommand(ctx context.Context, args []string) result {
	if len(args) == 0 {
		return invalid("config", configHelp)
	}
	switch args[0] {
	case "get", "set":
		return a.configFieldCommand(ctx, args)
	case "reload":
		return a.configReload(ctx, args[1:])
	default:
		return invalid("config", configHelp)
	}
}

func (a *application) configFieldCommand(ctx context.Context, args []string) result {
	isSet := args[0] == "set"
	op := "config " + args[0]
	if (isSet && len(args) != 3) || (!isSet && len(args) > 2) {
		return invalid(op, configHelp)
	}
	var field string
	var want any
	if len(args) > 1 {
		field = args[1]
		if _, ok := configFields[field]; !ok {
			return invalid(op, "Unknown or protected configuration field; see zashboard config --help")
		}
	}
	if isSet {
		var e *commandError
		if want, e = configInput(field, args[2]); e != nil {
			return failed(op, "", e)
		}
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if !isSet {
		return configGet(ctx, c, p.ID, field)
	}
	if v, ok := want.(string); ok && c.token != "" && strings.Contains(v, c.token) {
		return invalid(op, "A runtime configuration value cannot contain the Controller credential")
	}
	return configSet(ctx, c, p.ID, field, want)
}

func configGet(ctx context.Context, c *controllerClient, id, field string) result {
	const op = "config get"
	doc, e := getRuntimeConfig(ctx, c)
	if e != nil {
		return maintenanceError(op, id, e)
	}
	ev := []readEvidence{{"GET", "/configs", "verified"}}
	if field != "" {
		value, ok := configObserved(doc, field, c.token)
		if !ok {
			return failed(op, id, unknown("config_field_unavailable", "The Controller did not expose this field in a supported, safe form"))
		}
		r := verified(op, id, map[string]any{"field": field, "value": value}, fmt.Sprintf("%s: %v", field, value))
		r.Evidence = ev
		return r
	}
	fields := map[string]any{}
	for name := range configFields {
		if v, ok := configObserved(doc, name, c.token); ok {
			fields[name] = v
		}
	}
	if len(fields) == 0 {
		return failed(op, id, unknown("invalid_config_response", "Controller did not expose any supported runtime fields"))
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	lines := make([]string, 0, len(names))
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("%s: %v", name, fields[name]))
	}
	r := verified(op, id, map[string]any{"fields": fields}, strings.Join(lines, "\n"))
	r.Evidence = ev
	return r
}

func configSet(ctx context.Context, c *controllerClient, id, field string, want any) result {
	const op = "config set"
	ev := []readEvidence{}
	body := map[string]any{field: want}
	group, nestedField, nested := strings.Cut(field, ".")
	var preserve any
	if nested {
		patch := map[string]any{nestedField: want}
		// Mihomo treats nested enable as false when omitted, unlike pointer fields.
		if nestedField != "enable" {
			doc, e := getRuntimeConfig(ctx, c)
			if e != nil {
				return maintenanceError(op, id, e)
			}
			var ok bool
			preserve, ok = configObserved(doc, group+".enable", c.token)
			if !ok {
				return failed(op, id, unknown("cannot_preserve_config", "Cannot read the current nested enable value; no change was sent"))
			}
			patch["enable"] = preserve
			ev = append(ev, readEvidence{"GET", "/configs", "before"})
		}
		body = map[string]any{group: patch}
	}
	if e := c.request(ctx, http.MethodPatch, []string{"configs"}, nil, body, nil); e != nil {
		return maintenanceMutationError(op, id, e)
	}
	ev = append(ev, readEvidence{"PATCH", "/configs", "accepted"})
	doc, e := getRuntimeConfig(ctx, c)
	var r result
	if e != nil {
		r = failed(op, id, unknown("config_readback_unavailable", "Controller accepted the change, but its runtime value could not be read back; do not assume it was not applied"))
	} else {
		got, ok := configObserved(doc, field, c.token)
		preserved := true
		if preserve != nil {
			enabled, exposed := configObserved(doc, group+".enable", c.token)
			preserved = exposed && enabled == preserve
		}
		switch {
		case !ok || !preserved:
			r = failed(op, id, unknown("config_readback_unverified", "Controller accepted the change, but the requested field or preserved enable state could not be verified"))
		case got != want:
			r = failed(op, id, failure("config_mismatch", "The observed runtime value does not match the request; check zashboard config get"))
		default:
			r = verified(op, id, nil, fmt.Sprintf("%s = %v (runtime only; verified)", field, got))
		}
		r.Data = map[string]any{"field": field, "requested": want, "observed": got, "persistent": false}
		state := r.State
		ev = append(ev, readEvidence{"GET", "/configs", state})
	}
	r.Evidence = ev
	return r
}

var windowsConfigPath = regexp.MustCompile(`(?i)^[a-z]:[\\/]`)

func (a *application) configReload(ctx context.Context, args []string) result {
	const op = "config reload"
	flags := commandFlags(op)
	current := flags.Bool("current", false, "")
	path := flags.String("path", "", "")
	payload := flags.Bool("payload-stdin", false, "")
	force := flags.Bool("force", false, "")
	expect := flags.String("expect", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return invalid(op, configHelp)
	}
	seen := visited(flags)
	sources := 0
	for _, source := range []bool{*current, *path != "", *payload} {
		if source {
			sources++
		}
	}
	if sources != 1 || (seen["path"] && *path == "") {
		return invalid(op, "Choose exactly one config source: --current, --path CONTROLLER_PATH, or --payload-stdin")
	}
	if *path != "" && ((!strings.HasPrefix(*path, "/") && !strings.HasPrefix(*path, `\\`) && !windowsConfigPath.MatchString(*path)) || strings.IndexFunc(*path, unicode.IsControl) >= 0) {
		return invalid(op, "--path must be an absolute path on the Controller host")
	}
	var field string
	var want any
	if seen["expect"] {
		var value string
		var ok bool
		field, value, ok = strings.Cut(*expect, "=")
		if !ok {
			return invalid(op, "--expect uses FIELD=VALUE")
		}
		var e *commandError
		want, e = configInput(field, value)
		if e != nil {
			return failed(op, "", e)
		}
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	var source string
	body := map[string]string{}
	switch {
	case *current:
		source = "current"
	case *payload:
		source = "stdin"
		if a.in == nil {
			return invalid(op, "Supply a configuration on stdin")
		}
		const limit = 4 << 20
		raw, err := io.ReadAll(io.LimitReader(a.in, limit+1))
		configText := string(raw)
		if err != nil || len(raw) > limit || !utf8.Valid(raw) || strings.TrimSpace(configText) == "" || strings.ContainsRune(configText, 0) {
			return invalid(op, "Supply a non-empty UTF-8 configuration on stdin (at most 4 MiB)")
		}
		body["payload"] = configText
	default:
		source = "controller-path"
		body["path"] = *path
	}
	query := url.Values{}
	if *force {
		query.Set("force", "true")
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	if e = c.request(ctx, http.MethodPut, []string{"configs"}, query, body, nil); e != nil {
		return maintenanceMutationError(op, p.ID, e)
	}
	return configReloadReadback(ctx, c, p.ID, source, *force, field, want)
}

func configReloadReadback(ctx context.Context, c *controllerClient, id, source string, force bool, field string, want any) result {
	const op = "config reload"
	ev := []readEvidence{{"PUT", "/configs", "accepted"}}
	doc, err := getRuntimeConfig(ctx, c)
	configState := "verified"
	if err != nil {
		configState = "unknown"
	}
	ev = append(ev, readEvidence{"GET", "/configs", configState})
	checks := []struct {
		route, field string
		valid        func(string) bool
	}{
		{"rules", "rules", func(s string) bool { return strings.HasPrefix(s, "[") }},
		{"proxies", "proxies", func(s string) bool { return strings.HasPrefix(s, "{") }},
	}
	healthy := err == nil
	for _, check := range checks {
		var response map[string]json.RawMessage
		err := c.request(ctx, http.MethodGet, []string{check.route}, nil, nil, &response)
		state := "verified"
		if err != nil || !check.valid(string(response[check.field])) {
			state = "unknown"
			healthy = false
		}
		ev = append(ev, readEvidence{"GET", "/" + check.route, state})
	}
	if _, err := maintenanceVersion(ctx, c); err != nil {
		healthy = false
		ev = append(ev, readEvidence{"GET", "/version", "unknown"})
	} else {
		ev = append(ev, readEvidence{"GET", "/version", "verified"})
	}
	data := map[string]any{"source": source, "persistent": false, "force": force}
	r := maintenanceAccepted(op, id, "Controller accepted the reload; configuration, rules, proxies and version are readable. No expected field was specified.", data, ev...)
	if !healthy {
		r = failed(op, id, unknown("reload_readback_incomplete", "Controller accepted the reload, but its configuration, rules, proxies or version could not be verified"))
	} else if field != "" {
		got, ok := configObserved(doc, field, c.token)
		data["expectField"], data["expectMatched"] = field, ok && got == want
		switch {
		case !ok:
			r = failed(op, id, unknown("reload_expected_field_unavailable", "Controller accepted the reload, but did not expose the expected field in a supported, safe form"))
		case got != want:
			r = failed(op, id, failure("reload_expected_field_mismatch", "Controller accepted the reload, but the observed field does not match --expect"))
		default:
			r = verified(op, id, data, "Controller accepted the reload; expected runtime value and configuration, rules, proxies and version reads verified")
		}
	}
	r.Data, r.Evidence = data, ev
	return r
}
