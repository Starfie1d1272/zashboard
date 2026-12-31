package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var profileID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
var envName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,127}$")

const profileFile = "profiles.json"

type profile struct {
	ID        string `json:"id"`
	Transport string `json:"transport"`
	Endpoint  string `json:"endpoint"`
	TokenEnv  string `json:"tokenEnv,omitempty"`
}

type profiles struct {
	Version  int                `json:"version"`
	Active   string             `json:"active,omitempty"`
	Profiles map[string]profile `json:"profiles"`
}

func newProfiles() profiles { return profiles{Version: 1, Profiles: map[string]profile{}} }

func (p profiles) validate() *commandError {
	if p.Version != 1 || p.Profiles == nil || len(p.Profiles) > 128 ||
		(p.Active != "" && p.Profiles[p.Active].ID != p.Active) {
		return stateReadError()
	}
	for id, profile := range p.Profiles {
		if id != profile.ID || profile.validate() != nil {
			return stateReadError()
		}
	}
	return nil
}

func (p profile) validate() *commandError {
	if !profileID.MatchString(p.ID) {
		return usage("Profile ID must use 1–64 ASCII letters, digits, dots, underscores or hyphens")
	}
	if p.TokenEnv != "" && !envName.MatchString(p.TokenEnv) {
		return usage("--token-env must name an environment variable, not contain a credential")
	}
	if len(p.Endpoint) > 2048 || p.Endpoint == "" || strings.ContainsAny(p.Endpoint, "\r\n\x00") {
		return usage("Provide a valid Controller endpoint")
	}
	switch p.Transport {
	case "http":
		u, err := url.Parse(p.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
			u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
			u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(p.Endpoint, "#") {
			return usage("--url needs an HTTP(S) Controller URL without credentials, query, or fragment")
		}
		if p.TokenEnv != "" && u.Scheme == "http" && !net.ParseIP(u.Hostname()).IsLoopback() {
			return usage("Authenticated HTTP requires a literal loopback address; use HTTPS for remote Controllers")
		}
	case "unix":
		if !strings.HasPrefix(p.Endpoint, "/") || strings.HasPrefix(p.Endpoint, "//") {
			return usage("--socket requires an absolute Unix socket path")
		}
	case "pipe":
		prefix := "\\\\.\\pipe\\"
		if !strings.HasPrefix(strings.ToLower(p.Endpoint), prefix) ||
			len(p.Endpoint) <= len(prefix) || strings.ContainsAny(p.Endpoint[len(prefix):], "\\/") {
			return usage("--pipe requires a local Windows named pipe path (\\\\.\\pipe\\name)")
		}
	default:
		return usage("Choose one transport: --url, --socket or --pipe")
	}
	return nil
}

func (a *application) target(ctx context.Context) (profile, *controllerClient, *commandError) {
	s, err := localStore()
	if err != nil {
		return profile{}, nil, err
	}
	data := newProfiles()
	if err := s.read(profileFile, &data); err != nil {
		return profile{}, nil, stateReadError(err)
	}
	if err := data.validate(); err != nil {
		return profile{}, nil, err
	}
	id := a.profileID
	if id == "" {
		id = data.Active
	}
	if id == "" {
		if len(data.Profiles) == 0 {
			return discoverLocalController(ctx, a.timeout)
		}
		return profile{}, nil, failure("profile_required", "Choose a Controller with --profile ID or zashboard profile use ID")
	}
	p, ok := data.Profiles[id]
	if !ok {
		return profile{}, nil, failure("profile_not_found", "Profile not found; use zashboard profile list")
	}
	client, err := newController(p, a.timeout)
	if err == nil {
		a.controllerToken = client.token
	}
	return p, client, err
}

const localControllerURL = "http://127.0.0.1:9090"

func discoverLocalController(ctx context.Context, timeout time.Duration) (profile, *controllerClient, *commandError) {
	p := profile{ID: "local", Transport: "http", Endpoint: localControllerURL}
	client, err := newController(p, timeout)
	if err != nil {
		return p, nil, err
	}
	version, err := client.readVersion(ctx)
	if err == nil && version.family() == "unknown" {
		err = failure("controller_not_identified", "The default loopback endpoint did not identify itself as Mihomo")
	}
	if err != nil {
		client.http.CloseIdleConnections()
		if err.Code == "unauthorized" {
			err.Message = "The default local Controller requires authentication; use profile add local --url http://127.0.0.1:9090 --token-env MIHOMO_TOKEN, set MIHOMO_TOKEN securely, then use --profile local"
		} else {
			err.Message += "; automatic local discovery only checks http://127.0.0.1:9090; use profile add and --profile for a different address or transport"
		}
		return p, nil, err
	}
	client.discoveredVersion = &version
	return p, client, nil
}

func (a *application) profileCommand(args []string) result {
	if len(args) == 0 {
		return invalid("profile", "Choose list, show, add, edit, remove or use")
	}
	sub := args[0]
	op := "profile " + sub
	if !oneOf(sub, "list", "show", "add", "edit", "remove", "use") {
		return invalid("profile", "Unknown profile command; run zashboard profile --help")
	}
	args = args[1:]
	s, err := localStore()
	if err != nil {
		return failed(op, "", err)
	}
	data := newProfiles()

	if sub == "list" || sub == "show" {
		if err := s.read(profileFile, &data); err != nil {
			return failed(op, "", stateReadError(err))
		}
		if err := data.validate(); err != nil {
			return failed(op, "", err)
		}
		if sub == "list" {
			if len(args) != 0 || a.profileID != "" {
				return invalid(op, "Usage: zashboard profile list")
			}
			list := make([]profile, 0, len(data.Profiles))
			for _, p := range data.Profiles {
				list = append(list, p)
			}
			sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
			return verified(op, "", struct {
				Active   string    `json:"active,omitempty"`
				Profiles []profile `json:"profiles"`
			}{data.Active, list}, fmt.Sprintf("%d profiles; active: %s", len(list), orDash(data.Active)))
		}
		if len(args) > 1 || (len(args) == 1 && a.profileID != "") {
			return invalid(op, "Usage: zashboard profile show [ID]")
		}
		id := a.profileID
		if len(args) == 1 {
			id = args[0]
		}
		if id == "" {
			id = data.Active
		}
		p, ok := data.Profiles[id]
		if !ok {
			return failed(op, "", failure("profile_not_found", "Select an existing profile with its ID; use profile list"))
		}
		return verified(op, p.ID, p, fmt.Sprintf("%s: %s %s", p.ID, p.Transport, p.Endpoint))
	}

	if len(args) == 0 || !profileID.MatchString(args[0]) || a.profileID != "" {
		return invalid(op, "Specify a valid profile ID as the first argument, without --profile")
	}
	id := args[0]
	fs := commandFlags(op)
	var endpoint, socket, pipe, token *string
	var noAuth *bool
	if sub == "add" || sub == "edit" {
		endpoint = fs.String("url", "", "HTTP(S) Controller URL")
		socket = fs.String("socket", "", "Unix Controller socket")
		pipe = fs.String("pipe", "", "Windows Controller named pipe")
		token = fs.String("token-env", "", "environment variable containing the Controller secret")
		noAuth = fs.Bool("no-auth", false, "remove the credential reference")
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
		return invalid(op, "Invalid profile arguments; run zashboard profile --help")
	}
	var out any
	err = s.mutate(profileFile, &data, func() *commandError {
		if err := data.validate(); err != nil {
			return err
		}
		p, exists := data.Profiles[id]
		if sub == "add" && exists {
			return failure("profile_exists", "Profile already exists; use profile edit")
		}
		if sub != "add" && !exists {
			return failure("profile_not_found", "Profile not found; use profile list")
		}
		switch sub {
		case "use":
			data.Active = id
			out = p
		case "remove":
			delete(data.Profiles, id)
			if data.Active == id {
				data.Active = ""
			}
			out = map[string]string{"removed": id}
		default:
			if sub == "add" {
				if len(data.Profiles) >= 128 {
					return failure("profile_limit", "At most 128 profiles are supported")
				}
				p.ID = id
			}
			fields := []struct{ key, transport, value string }{
				{"url", "http", *endpoint}, {"socket", "unix", *socket}, {"pipe", "pipe", *pipe},
			}
			provided := visited(fs)
			count := 0
			for _, f := range fields {
				if !provided[f.key] {
					continue
				}
				count++
				if p.TokenEnv != "" && (p.Transport != f.transport || p.Endpoint != f.value) && !provided["token-env"] && !*noAuth {
					return usage("Changing a Controller endpoint requires explicitly reselecting --token-env or --no-auth")
				}
				p.Transport, p.Endpoint = f.transport, f.value
				if p.Transport == "unix" && strings.HasPrefix(p.Endpoint, "/") {
					p.Endpoint = filepath.ToSlash(p.Endpoint)
				}
			}
			if count > 1 || (*noAuth && provided["token-env"]) || (provided["token-env"] && *token == "") {
				return usage("Choose one Controller transport and one authentication option")
			}
			if provided["token-env"] {
				p.TokenEnv = *token
			}
			if *noAuth {
				p.TokenEnv = ""
			}
			if err := p.validate(); err != nil {
				return err
			}
			data.Profiles[id] = p
			out = p
		}
		return nil
	})
	if err != nil {
		return failed(op, id, err)
	}
	return verified(op, id, out, fmt.Sprintf("%s: %s", op, id))
}
