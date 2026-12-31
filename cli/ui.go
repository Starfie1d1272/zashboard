package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const uiHelp = uiUpdateCheckHelp + "\n" + controllerUIHelp + "\n" + uiSettingsHelp + "\n" + `zashboard [--profile ID] ui serve [--port 0]
zashboard ui export NEW_DIRECTORY

Serve the embedded same-version dashboard on loopback until stopped, or export it to a new directory. These commands do not update/restart the Controller. With an explicit HTTP(S) profile, the URL includes a short-lived, one-use bootstrap nonce; the Controller credential stays in memory and never appears in a URL. Browser reload can resume the same running server session for up to 8h.
Machine events (--json): ready = local UI listening; bootstrap_ack = browser activated the explicit profile; neither proves the Controller is online (use status). summary = server stopped.`

func embeddedUI() (*zip.Reader, *commandError) {
	if len(fullUIArchive) == 0 {
		return nil, unsupported("This executable lacks embedded GUI assets; install the Full build")
	}
	z, err := zip.NewReader(bytes.NewReader(fullUIArchive), int64(len(fullUIArchive)))
	if err != nil {
		return nil, failure("invalid_ui", "Embedded dashboard archive is invalid")
	}
	if f, err := z.Open("index.html"); err != nil {
		return nil, failure("invalid_ui", "Embedded dashboard index is missing")
	} else {
		f.Close()
	}
	return z, nil
}

func (a *application) uiCommand(ctx context.Context, args []string) result {
	if len(args) == 0 {
		return invalid("ui", uiHelp)
	}
	if args[0] == "check-update" {
		return a.uiCheckUpdate(ctx, args[1:])
	}
	if args[0] == "settings" {
		return a.uiSettingsCommand(ctx, args[1:])
	}
	if args[0] == "update" {
		return a.controllerUICommand(ctx, args)
	}
	op := "ui " + args[0]
	if !oneOf(args[0], "serve", "export") {
		return invalid("ui", uiHelp)
	}
	if a.profileID != "" && args[0] == "export" {
		return invalid(op, "UI export does not select a Controller profile")
	}
	if args[0] == "export" {
		if len(args) != 2 {
			return invalid(op, "Usage: zashboard ui export NEW_DIRECTORY")
		}
		z, e := embeddedUI()
		if e != nil {
			return failed(op, "", e)
		}
		dst, err := filepath.Abs(args[1])
		if err != nil {
			return invalid(op, "Provide a valid output directory")
		}
		if err = exportUI(z, dst); err != nil {
			return failed(op, "", failure("ui_export", "Could not export the dashboard to a new directory; ensure it does not exist and its parent is writable"))
		}
		return verified(op, "", map[string]any{"directory": dst, "files": len(z.File)}, fmt.Sprintf("Dashboard exported to %s", dst))
	}
	fs := commandFlags(op)
	port := fs.Int("port", 0, "loopback HTTP port (0 automatically selects one)")
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *port < 0 || *port > 65535 {
		return invalid(op, "Usage: zashboard ui serve [--port 0]")
	}
	z, e := embeddedUI()
	if e != nil {
		return failed(op, "", e)
	}
	var bootstrap *uiBootstrap
	if a.profileID != "" {
		p, c, e := a.target(ctx)
		if e != nil {
			return failed(op, p.ID, e)
		}
		c.http.CloseIdleConnections()
		if p.Transport != "http" {
			return failed(op, p.ID, unsupported("A browser bootstrap requires an HTTP(S) Controller profile; use the CLI for sockets and named pipes"))
		}
		var err error
		bootstrap, err = newUIBootstrap(p, c.token)
		if err != nil {
			return failed(op, p.ID, failure("ui_bootstrap", "Cannot create a secure bootstrap nonce"))
		}
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		return failed(op, "", failure("ui_listen", "Cannot bind the requested loopback port"))
	}
	defer listener.Close()
	addr := listener.Addr().String()
	url := "http://" + addr + "/"
	handler := uiHandler(z, addr)
	var ack <-chan struct{}
	if bootstrap != nil {
		handler = bootstrap.handler("http://"+addr, handler)
		url += "#zashboard-bootstrap=" + bootstrap.nonce
		ack = bootstrap.ack
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 20 * time.Second}
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	defer server.Close()
	// A long-running command emits readiness before the final summary, without logging headers.
	if a.asJSON {
		ready := verified(op, a.profileID, map[string]any{"kind": "ready", "url": url}, "")
		ready.SchemaVersion, ready.ObservedAt = 1, time.Now().UTC()
		if json.NewEncoder(a.out).Encode(ready) != nil {
			return failed(op, "", failure("ui_output", "Cannot write dashboard readiness result"))
		}
	} else {
		fmt.Fprintln(a.out, "Dashboard: "+url)
	}
	acknowledged := false
serve:
	for {
		select {
		case <-ack:
			ack = nil
			acknowledged = true
			if a.asJSON {
				event := verified(op, a.profileID, map[string]any{"kind": "bootstrap_ack"}, "")
				event.SchemaVersion, event.ObservedAt = 1, time.Now().UTC()
				if json.NewEncoder(a.out).Encode(event) != nil {
					return failed(op, a.profileID, failure("ui_output", "Cannot write bootstrap acknowledgement"))
				}
			} else {
				fmt.Fprintln(a.out, "Browser runtime profile activated and acknowledged.")
			}
		case err = <-stopped:
			if !errors.Is(err, http.ErrServerClosed) {
				return failed(op, a.profileID, failure("ui_serve", "Dashboard server ended unexpectedly"))
			}
			break serve
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = server.Shutdown(shutdown)
			cancel()
			break serve
		}
	}
	return verified(op, a.profileID, map[string]any{"kind": "summary", "url": "http://" + addr + "/", "state": "stopped", "bootstrapAcknowledged": acknowledged}, "Dashboard server stopped")
}

func uiHandler(z fs.FS, host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Loopback alone does not prevent DNS rebinding. Enforce the exact bound
		// authority; the server has no API or arbitrary proxy/write endpoint.
		if r.Host != host {
			http.Error(w, "Invalid local host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.URL.Path == "/" || strings.HasSuffix(r.URL.Path, ".html") || strings.HasSuffix(r.URL.Path, "sw.js") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(z, name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 32<<20 {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(z, name)
		if err != nil {
			http.Error(w, "Cannot read embedded asset", http.StatusInternalServerError)
			return
		}
		http.ServeContent(w, r, name, info.ModTime(), bytes.NewReader(data))
	})
}

func exportUI(z *zip.Reader, dst string) error {
	// Destination MUST be new. Never merge or overwrite existing user data.
	if err := os.Mkdir(dst, 0700); err != nil {
		return err
	}
	for _, entry := range z.File {
		if !fs.ValidPath(entry.Name) || !entry.Mode().IsRegular() || strings.ContainsAny(entry.Name, "\\:") {
			return errors.New("invalid embedded entry")
		}
		target := filepath.Join(dst, filepath.FromSlash(entry.Name))
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		in, err := entry.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			in.Close()
			return err
		}
		_, err = io.Copy(out, in)
		closeErr := out.Close()
		in.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
