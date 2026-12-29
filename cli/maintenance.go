package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const cacheHelp = `zashboard cache flush dns|fakeip

Flush the named Controller cache. Without an independent readback, a successful response is reported as accepted.`
const geoHelp = `zashboard geo update

Update the Controller's configured Geo databases. This does not change configuration or the CLI.`
const coreHelp = coreUpdateCheckHelp + "\n" + `zashboard --profile ID core restart --ownership standalone --scope controller
zashboard --profile ID --timeout 2m core upgrade --ownership standalone --scope controller --channel release|alpha [--force]

Use only for a standalone executable managed through this Controller. Use the original installer or supervisor for package-managed, containerized and embedded deployments.
These commands may interrupt traffic. Smart upgrades require --channel alpha. --force permits reinstalling the same version.
After one write, the CLI checks Controller version and health without replaying the request.`
const controllerUIHelp = `zashboard ui update

Update the external UI configured on the Controller. Does not update the zashboard executable or its embedded assets.`
const smartMaintenanceHelp = `zashboard smart cache flush (--all | --config NAME)
zashboard smart model update

Smart only. Scope cache flush explicitly. An accepted model update does not verify the model contents.`

func maintenanceAccepted(op, id, message string, data any, evidence ...readEvidence) result {
	return result{Operation: op, Profile: id, State: "accepted", Data: data, Evidence: evidence, human: message}
}

func maintenanceRouteMissing(e *commandError) bool {
	return e != nil && (e.HTTPStatus == http.StatusNotFound || e.HTTPStatus == http.StatusMethodNotAllowed)
}

func maintenanceError(op, id string, e *commandError) result {
	if maintenanceRouteMissing(e) {
		r := unsupported("This operation is not supported by the selected Controller or its deployment mode")
		r.HTTPStatus = e.HTTPStatus
		return failed(op, id, r)
	}
	return failed(op, id, e)
}

// A server or reverse proxy can fail after the mutation has taken effect.
func maintenanceWriteUncertain(e *commandError) bool {
	return e != nil && (e.state == "unknown" || e.HTTPStatus >= 500 && e.HTTPStatus <= 599)
}

func maintenanceMutationError(op, id string, e *commandError) result {
	if maintenanceWriteUncertain(e) {
		err := unknown(e.Code, "The Controller write could not be confirmed; it may have taken effect. Check the selected Controller before retrying.")
		err.HTTPStatus = e.HTTPStatus
		return failed(op, id, err)
	}
	return maintenanceError(op, id, e)
}

func maintenanceVersion(ctx context.Context, c *controllerClient) (controllerVersion, *commandError) {
	var v controllerVersion
	e := c.request(ctx, http.MethodGet, []string{"version"}, nil, nil, &v)
	if e == nil && (v.Version == "" || len(v.Version) > 128 || strings.IndexFunc(v.Version, unicode.IsControl) >= 0 || (c.token != "" && strings.Contains(v.Version, c.token))) {
		e = unknown("invalid_version", "Controller did not supply usable version evidence")
	}
	return v, e
}

func maintenanceSmart(v controllerVersion) bool {
	// Smart Alpha /version does not return a smart Boolean in the pinned upstream.
	ver := strings.ToLower(v.Version)
	return v.Smart || ver == "alpha-smart" || strings.HasPrefix(ver, "alpha-smart-")
}

func (a *application) cacheCommand(ctx context.Context, args []string) result {
	const op = "cache flush"
	if len(args) != 2 || args[0] != "flush" || !oneOf(args[1], "dns", "fakeip") {
		return invalid(op, cacheHelp)
	}
	return a.controllerMaintenancePost(ctx, op, []string{"cache", args[1], "flush"}, false, map[string]string{"cache": args[1]}, false)
}

func (a *application) geoCommand(ctx context.Context, args []string) result {
	const op = "geo update"
	if len(args) != 1 || args[0] != "update" {
		return invalid(op, geoHelp)
	}
	// /configs/geo is the shared alias used by the GUI and the pinned builds.
	return a.controllerMaintenancePost(ctx, op, []string{"configs", "geo"}, false, nil, false)
}

func (a *application) controllerUICommand(ctx context.Context, args []string) result {
	const op = "ui update"
	if len(args) != 1 || args[0] != "update" {
		return invalid(op, controllerUIHelp)
	}
	return a.controllerMaintenancePost(ctx, op, []string{"upgrade", "ui"}, true, map[string]string{"scope": "controller-external-ui"}, false)
}

func (a *application) smartMaintenanceCommand(ctx context.Context, args []string) result {
	if len(args) >= 2 && args[0] == "cache" && args[1] == "flush" {
		const op = "smart cache flush"
		flags := commandFlags(op)
		all, name := flags.Bool("all", false, ""), flags.String("config", "", "")
		if flags.Parse(args[2:]) != nil || flags.NArg() != 0 || *all == (*name != "") || (visited(flags)["config"] && *name == "") {
			return invalid(op, smartMaintenanceHelp)
		}
		route := []string{"cache", "smart", "flush"}
		scope := "all"
		if *name != "" {
			if *name == "." || *name == ".." || len(*name) > 255 || !utf8.ValidString(*name) || strings.ContainsAny(*name, "/\\") ||
				strings.IndexFunc(*name, unicode.IsControl) >= 0 ||
				"/"+url.PathEscape(*name) != (&url.URL{Path: "/" + *name}).EscapedPath() {
				return invalid(op, "--config must be a filename that the Controller can route without ambiguity")
			}
			route = append(route, *name)
			scope = "config"
		}
		return a.controllerMaintenancePost(ctx, op, route, false, map[string]string{"scope": scope}, true)
	}
	if len(args) == 2 && args[0] == "model" && args[1] == "update" {
		return a.controllerMaintenancePost(ctx, "smart model update", []string{"upgrade", "lgbm"}, true, nil, true)
	}
	return invalid("smart", smartMaintenanceHelp)
}

type maintenanceAck struct {
	Status string `json:"status"`
}

func (a *application) controllerMaintenancePost(ctx context.Context, op string, route []string, expectAck bool, data any, smart bool) result {
	p, c, e := a.target()
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	ev := []readEvidence{}
	if smart {
		if len(route) > 3 && c.token != "" && strings.Contains(route[3], c.token) {
			return invalid(op, "--config cannot contain the Controller credential")
		}
		v, e := maintenanceVersion(ctx, c)
		if e != nil {
			return maintenanceError(op, p.ID, e)
		}
		if !maintenanceSmart(v) {
			return failed(op, p.ID, unsupported("The selected Controller does not identify itself as Mihomo Smart"))
		}
		ev = append(ev, readEvidence{"GET", "/version", "verified"})
	}
	var dst any
	var ack maintenanceAck
	if expectAck {
		dst = &ack
	}
	if e = c.request(ctx, http.MethodPost, route, nil, nil, dst); e != nil {
		return maintenanceMutationError(op, p.ID, e)
	}
	if expectAck && ack.Status != "ok" {
		return maintenanceMutationError(op, p.ID, unknown("unexpected_acknowledgement", "Controller did not supply the expected acknowledgement"))
	}
	label := "/" + strings.Join(route, "/")
	if len(route) == 4 {
		label = "/cache/smart/flush/{config}"
	}
	ev = append(ev, readEvidence{"POST", label, "accepted"})
	return maintenanceAccepted(op, p.ID, "Controller accepted the operation; no independent readback is available.", data, ev...)
}

var releaseCoreVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)
var alphaCoreVersion = regexp.MustCompile(`^alpha-[a-z0-9][a-z0-9.-]*$`)

func coreVersionChannel(v controllerVersion) string {
	switch {
	case maintenanceSmart(v):
		if alphaCoreVersion.MatchString(strings.ToLower(v.Version)) {
			return "alpha"
		}
		return ""
	case !v.Meta:
		return ""
	case releaseCoreVersion.MatchString(v.Version):
		return "release"
	case alphaCoreVersion.MatchString(v.Version):
		return "alpha"
	default:
		return ""
	}
}

func (a *application) coreCommand(ctx context.Context, args []string) result {
	if len(args) > 0 && args[0] == "check-update" {
		return a.coreCheckUpdate(ctx, args[1:])
	}
	if len(args) < 1 || !oneOf(args[0], "restart", "upgrade") {
		return invalid("core", coreHelp)
	}
	op := "core " + args[0]
	upgrade := args[0] == "upgrade"
	flags := commandFlags(op)
	owner := flags.String("ownership", "", "")
	scope := flags.String("scope", "", "")
	var channel string
	var force bool
	if upgrade {
		flags.StringVar(&channel, "channel", "", "")
		flags.BoolVar(&force, "force", false, "")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		return invalid(op, coreHelp)
	}
	if a.profileID == "" || *owner != "standalone" || *scope != "controller" {
		return invalid(op, "Specify --profile ID, --ownership standalone and --scope controller; use the original manager for other deployments")
	}
	if upgrade && !oneOf(channel, "release", "alpha") {
		return invalid(op, "Specify --channel release or --channel alpha")
	}
	p, c, e := a.target()
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	before, e := maintenanceVersion(ctx, c)
	if e != nil {
		return maintenanceError(op, p.ID, e)
	}
	if coreVersionChannel(before) == "" {
		return failed(op, p.ID, unsupported("Cannot identify this Controller as an official Release, Alpha, or Smart Alpha build; use its original manager"))
	}
	if upgrade && maintenanceSmart(before) && channel != "alpha" {
		return failed(op, p.ID, unsupported("Mihomo Smart can only be upgraded through its alpha channel; release would replace Smart with the official build"))
	}
	path := "restart"
	query := url.Values{}
	if upgrade {
		path = "upgrade"
		query.Set("channel", channel)
		if force {
			query.Set("force", "true")
		}
	}
	var ack maintenanceAck
	e = c.request(ctx, http.MethodPost, []string{path}, query, nil, &ack)
	if e != nil && !maintenanceWriteUncertain(e) {
		return maintenanceError(op, p.ID, e)
	}
	acknowledged := e == nil && ack.Status == "ok"
	return coreReadback(ctx, c, p.ID, op, path, channel, before, acknowledged, e)
}

func coreReadback(ctx context.Context, c *controllerClient, id, op, path, channel string, before controllerVersion, acknowledged bool, writeError *commandError) result {
	ackState := "unknown"
	if acknowledged {
		ackState = "accepted"
	}
	ev := []readEvidence{{"GET", "/version", "before"}, {"POST", "/" + path, ackState}}
	data := map[string]any{"scope": "controller", "beforeVersion": before.Version, "acknowledged": acknowledged}
	if channel != "" {
		data["channel"] = channel
	}
	if writeError != nil && writeError.HTTPStatus != 0 {
		data["writeHTTPStatus"] = writeError.HTTPStatus
	}
	var last controllerVersion
	var ready, interrupted, versionReadable bool
	var lastHealthCheck time.Time
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		// Each probe uses a fresh connection, not the write's keep-alive stream.
		c.http.CloseIdleConnections()
		probe, cancel := context.WithTimeout(ctx, time.Second)
		v, e := maintenanceVersion(probe, c)
		cancel()
		if e == nil {
			if v != last {
				ready = false
				lastHealthCheck = time.Time{}
			}
			last, versionReadable = v, true
			sameFamily := maintenanceSmart(before) == maintenanceSmart(v) && coreVersionChannel(v) != ""
			expected := sameFamily && ((path == "restart" && v.Version == before.Version) || (path == "upgrade" && coreVersionChannel(v) == channel))
			changed := v.Version != before.Version
			confirm := expected && ((path == "restart" && acknowledged && interrupted) || (path == "upgrade" && changed))
			if confirm || time.Since(lastHealthCheck) >= time.Second {
				probe, cancel := context.WithTimeout(ctx, 2*time.Second)
				_, e = getRuntimeConfig(probe, c)
				cancel()
				ready = e == nil
				lastHealthCheck = time.Now()
			}
			if ready && confirm {
				data["afterVersion"], data["controllerHealthy"], data["interruptionObserved"] = v.Version, true, interrupted
				r := verified(op, id, data, fmt.Sprintf("Controller reconnected and runtime config is readable: %s", v.Version))
				r.Evidence = append(ev, readEvidence{"GET", "/version", "verified"}, readEvidence{"GET", "/configs", "verified"})
				return r
			}
		} else {
			ready, versionReadable = false, false
			lastHealthCheck = time.Time{}
			if ctx.Err() == nil && oneOf(e.Code, "timeout", "transport") {
				interrupted = true
			}
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	data["controllerHealthy"], data["interruptionObserved"] = ready, interrupted
	if last.Version != "" {
		data["lastObservedVersion"] = last.Version
	}
	versionState, healthState := "unknown", "unknown"
	if versionReadable {
		versionState = "verified"
	}
	if ready {
		healthState = "verified"
	}
	ev = append(ev, readEvidence{"GET", "/version", versionState}, readEvidence{"GET", "/configs", healthState})
	if acknowledged && ready && last.Version == before.Version && maintenanceSmart(before) == maintenanceSmart(last) {
		msg := "Controller accepted the restart and is healthy, but the restart itself was not observable."
		if path == "upgrade" {
			msg = "Controller accepted the upgrade and is healthy, but no version change was observed."
		}
		return maintenanceAccepted(op, id, msg, data, ev...)
	}
	err := unknown("core_outcome_unknown", "Could not verify the requested core change and a healthy Controller. The write was not replayed; check status before retrying.")
	if writeError != nil {
		err.HTTPStatus = writeError.HTTPStatus
	}
	r := failed(op, id, err)
	r.Data, r.Evidence = data, ev
	return r
}
