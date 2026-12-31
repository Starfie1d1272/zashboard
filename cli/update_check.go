package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const coreUpdateCheckHelp = `zashboard --profile ID core check-update

Read the selected Controller version and the official release metadata for its Stable, Alpha or Smart Alpha family. No upgrade/restart is triggered; an Alpha hash difference does not establish chronological ordering.`
const uiUpdateCheckHelp = `zashboard ui check-update [--current VERSION]

Compare the local Zashboard build's version, or an explicitly supplied external UI version, with the official latest Zashboard release. External Controller UI version is not inferred from the CLI. No download, install or update is triggered.`

const stableCoreReleaseURL = "https://api.github.com/repos/MetaCubeX/mihomo/releases/latest"
const alphaCoreReleaseURL = "https://api.github.com/repos/MetaCubeX/mihomo/releases/tags/Prerelease-Alpha"
const smartCoreReleaseURL = "https://api.github.com/repos/vernesong/mihomo/releases/tags/Prerelease-Alpha"
const dashboardReleaseURL = "https://api.github.com/repos/Starfie1d1272/zashboard/releases/latest"

type publicRelease struct {
	Tag        string `json:"tag_name"`
	Draft      *bool  `json:"draft"`
	Prerelease *bool  `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
	} `json:"assets"`
}
type updateReading struct {
	Subject    string          `json:"subject"`
	Current    string          `json:"current"`
	Family     string          `json:"family,omitempty"`
	Channel    string          `json:"channel,omitempty"`
	Latest     string          `json:"latest,omitempty"`
	Comparison string          `json:"comparison"`
	Available  *bool           `json:"updateAvailable,omitempty"`
	Edition    string          `json:"edition,omitempty"`
	Release    externalReading `json:"release"`
}

var stableUpdateVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var alphaUpdateVersion = regexp.MustCompile(`^alpha-([0-9a-f]{7,40})$`)
var smartUpdateVersion = regexp.MustCompile(`^alpha-smart-([0-9a-f]{7,40})$`)

// Official MetaCubeX/mihomo and vernesong/mihomo build.yml construct
// VERSION from the branch name and git rev-parse --short HEAD, then include
// it in every versioned binary asset; Smart adds the "-smart-" marker.
var alphaAssetVersion = regexp.MustCompile(`(?:^|[-_])alpha-([0-9a-f]{7,40})(?:[-_.]|$)`)
var smartAssetVersion = regexp.MustCompile(`(?:^|[-_])alpha-smart-([0-9a-f]{7,40})(?:[-_.]|$)`)

func stableVersionParts(v string) ([3]uint64, bool) {
	var parts [3]uint64
	match := stableUpdateVersion.FindStringSubmatch(v)
	if match == nil {
		return parts, false
	}
	for i := range parts {
		n, err := strconv.ParseUint(match[i+1], 10, 64)
		if err != nil {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}
func stableVersionComparison(current, latest string) (string, *bool) {
	a, ok := stableVersionParts(current)
	if !ok {
		return "unknown", nil
	}
	b, ok := stableVersionParts(latest)
	if !ok {
		return "unknown", nil
	}
	available := false
	for i := range a {
		if a[i] < b[i] {
			available = true
			return "update-available", &available
		}
		if a[i] > b[i] {
			return "ahead-of-release", &available
		}
	}
	return "same-version", &available
}

func coreUpdateSource(v controllerVersion) (family, channel, source string) {
	normalized := strings.ToLower(v.Version)
	if maintenanceSmart(v) {
		if smartUpdateVersion.MatchString(normalized) {
			return "mihomo-smart", "smart-alpha", smartCoreReleaseURL
		}
		return "mihomo-smart", "", ""
	}
	if !v.Meta {
		return "unknown", "", ""
	}
	if _, ok := stableVersionParts(v.Version); ok {
		return "mihomo", "stable", stableCoreReleaseURL
	}
	if alphaUpdateVersion.MatchString(normalized) {
		return "mihomo", "alpha", alphaCoreReleaseURL
	}
	return "mihomo", "", ""
}
func compatibleHash(a, b string) bool { return strings.HasPrefix(a, b) || strings.HasPrefix(b, a) }

// Asset names contain the actual pinned Alpha build hash, while the release tag
// is a persistent branch label and not a version. Reject conflicting assets.
func alphaPublishedHash(release publicRelease, channel string) (string, bool) {
	pattern := alphaAssetVersion
	if channel == "smart-alpha" {
		pattern = smartAssetVersion
	}
	best := ""
	for _, asset := range release.Assets {
		m := pattern.FindStringSubmatch(strings.ToLower(asset.Name))
		if m == nil {
			continue
		}
		hash := m[1]
		if best != "" && !compatibleHash(best, hash) {
			return "", false
		}
		if len(hash) > len(best) {
			best = hash
		}
	}
	return best, best != ""
}
func compareRelease(r *updateReading, release publicRelease) {
	if release.Draft == nil || release.Prerelease == nil || *release.Draft {
		return
	}
	if oneOf(r.Channel, "stable", "") {
		if *release.Prerelease {
			return
		}
		if _, ok := stableVersionParts(release.Tag); !ok {
			return
		}
		r.Latest = release.Tag
		r.Comparison, r.Available = stableVersionComparison(r.Current, r.Latest)
		return
	}
	if release.Tag != "Prerelease-Alpha" || !*release.Prerelease {
		return
	}
	hash, ok := alphaPublishedHash(release, r.Channel)
	if !ok {
		return
	}
	versionPattern, prefix := alphaUpdateVersion, "alpha-"
	if r.Channel == "smart-alpha" {
		versionPattern, prefix = smartUpdateVersion, "alpha-smart-"
	}
	match := versionPattern.FindStringSubmatch(strings.ToLower(r.Current))
	if match == nil {
		return
	}
	r.Latest = prefix + hash
	if compatibleHash(match[1], hash) {
		available := false
		r.Available = &available
		r.Comparison = "same-build"
		return
	}
	// Hash mismatch proves only that the official published branch build differs.
	// Never infer ordering or mark an upgrade performed/necessary from a hash.
	r.Comparison = "different-build"
}

func checkPublishedRelease(ctx context.Context, c *http.Client, source string, r updateReading) updateReading {
	r.Comparison = "unknown"
	reading, body := externalGET(ctx, c, source, source, 4<<20, "application/vnd.github+json")
	r.Release = reading
	if reading.State != "verified" {
		return r
	}
	var release publicRelease
	if json.Unmarshal(body, &release) != nil {
		r.Release.State = "unknown"
		r.Release.Error = "invalid_release_response"
		return r
	}
	compareRelease(&r, release)
	if r.Comparison == "unknown" {
		r.Release.State = "unknown"
		r.Release.Error = "unrecognized_release_version"
	}
	return r
}
func updateResult(op, profile string, r updateReading, evidence any) result {
	if r.Comparison == "unknown" {
		return result{Operation: op, Profile: profile, State: "unknown", Data: r, Evidence: evidence, Error: unknown("update_unknown", "Could not establish an official version comparison; inspect the reported source and state. No update was performed.")}
	}
	return result{Operation: op, Profile: profile, State: "verified", Data: r, Evidence: evidence, human: fmt.Sprintf("%s: %s → %s (%s). No update was performed.", r.Subject, r.Current, r.Latest, r.Comparison)}
}
func (a *application) coreCheckUpdate(ctx context.Context, args []string) result {
	const op = "core check-update"
	if len(args) != 0 {
		return invalid(op, coreUpdateCheckHelp)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	v, e := maintenanceVersion(ctx, c)
	if e != nil {
		return failed(op, p.ID, e)
	}
	family, channel, source := coreUpdateSource(v)
	r := updateReading{Subject: "selected-controller-core", Current: v.Version, Family: family, Channel: channel, Comparison: "unknown", Release: externalReading{Source: source, State: "unknown"}}
	ev := []readEvidence{{"GET", "/version", "verified"}}
	if source == "" {
		r.Release.Error = "unrecognized_controller_version"
		return updateResult(op, p.ID, r, ev)
	}
	client := newDiagnosticClient(a.timeout)
	defer client.CloseIdleConnections()
	r = checkPublishedRelease(ctx, client, source, r)
	return updateResult(op, p.ID, r, ev)
}
func (a *application) uiCheckUpdate(ctx context.Context, args []string) result {
	const op = "ui check-update"
	fs := commandFlags(op)
	current := fs.String("current", "", "")
	if fs.Parse(args) != nil || fs.NArg() != 0 || a.profileID != "" {
		return invalid(op, uiUpdateCheckHelp)
	}
	r := updateReading{Subject: "local-zashboard-build", Current: buildVersion, Edition: localEdition(), Channel: "stable", Comparison: "unknown"}
	if visited(fs)["current"] {
		r.Current = *current
		r.Subject = "explicit-external-ui-version"
		r.Edition = ""
	}
	if _, valid := stableVersionParts(r.Current); !valid || r.Current == "0.0.0" || r.Current == "v0.0.0" {
		return invalid(op, "Provide a known version in X.Y.Z form using --current, or use a versioned Zashboard build")
	}
	client := newDiagnosticClient(a.timeout)
	defer client.CloseIdleConnections()
	r = checkPublishedRelease(ctx, client, dashboardReleaseURL, r)
	return updateResult(op, "", r, nil)
}
