package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const (
	trafficHelp = "zashboard traffic watch [--duration 10s] [--limit 10]"
	memoryHelp  = "zashboard memory watch [--duration 10s] [--limit 10]\n\nMihomo can emit an initial synthetic zero before memory samples."
	logsHelp    = "zashboard logs watch [--duration 10s] [--limit 10] [--level info] [--format legacy|structured]\n\nLogs may contain private domains, paths or addresses. Review before sharing."
)

func (a *application) telemetryCommand(ctx context.Context, domain string, args []string) result {
	if len(args) == 0 || args[0] != "watch" {
		return invalid(domain, map[string]string{"traffic": trafficHelp, "memory": memoryHelp, "logs": logsHelp}[domain])
	}
	return a.watchCommand(ctx, domain, args[1:])
}

func (a *application) watchCommand(ctx context.Context, domain string, args []string) result {
	op := domain + " watch"
	fs := commandFlags(op)
	duration := fs.Duration("duration", 10*time.Second, "maximum time after the stream opens")
	limit := fs.Int("limit", 10, "maximum number of samples")
	query := make(url.Values)
	var interval *time.Duration
	var level, format *string
	if domain == "connections" {
		interval = fs.Duration("interval", time.Second, "time between connection snapshots")
	}
	if domain == "logs" {
		level = fs.String("level", "info", "minimum Controller log level")
		format = fs.String("format", "legacy", "Controller event format")
	}
	if fs.Parse(args) != nil || fs.NArg() != 0 || *duration <= 0 || *duration > 2*time.Minute || *limit < 1 || *limit > 1000 {
		return invalid(op, "Use --duration greater than zero and at most 2m and --limit from 1 to 1000; see command help for options")
	}
	if interval != nil {
		if *interval < 100*time.Millisecond || *interval > 30*time.Second || *interval%time.Millisecond != 0 {
			return invalid(op, "--interval must be 100ms through 30s in whole milliseconds")
		}
		query.Set("interval", strconv.FormatInt(interval.Milliseconds(), 10))
	}
	if level != nil {
		if !oneOf(*level, "debug", "info", "warning", "error", "silent") || !oneOf(*format, "legacy", "structured") {
			return invalid(op, "Use --level debug|info|warning|error|silent and --format legacy|structured")
		}
		query.Set("level", *level)
		if *format == "structured" {
			query.Set("format", *format)
		}
	}

	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	conn, e := c.openRuntimeWatch(ctx, domain, query)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(bodyLimit)
	watchCtx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()
	evidence := []readEvidence{{"GET", "/" + domain, "stream_open"}}
	count := 0
	end := "limit"
	var outErr *commandError
	enc := json.NewEncoder(a.out)
	for count < *limit {
		kind, raw, err := conn.Read(watchCtx)
		if err != nil {
			switch {
			case ctx.Err() != nil:
				end, outErr = "cancelled", unknown("cancelled", "Watch cancelled")
			case errors.Is(watchCtx.Err(), context.DeadlineExceeded):
				end = "duration"
				if count == 0 && domain != "logs" {
					outErr = unknown("watch_no_samples", "Watch duration elapsed before the Controller sent a sample")
				}
			default:
				end, outErr = "disconnected", unknown("watch_disconnected", "Controller stream ended before the requested limit or duration")
			}
			break
		}
		if kind != websocket.MessageText {
			end, outErr = "invalid_sample", unknown("invalid_watch_sample", "Controller did not send a text JSON sample")
			break
		}
		var human string
		var warmup bool
		if domain == "connections" {
			var snap connectionSnapshot
			snap, e = parseConnections(raw)
			if e == nil {
				raw = snap.normalized
				human = fmt.Sprintf("%d active connections", len(snap.entries))
			}
		} else {
			human, warmup, e = describeWatchSample(domain, raw, query.Get("format"), count == 0, c.token)
		}
		if e != nil {
			end, outErr = "invalid_sample", e
			break
		}
		event := map[string]any{
			"kind": "sample", "sequence": count + 1, "sample": safeRuntimeJSON(raw, c.token),
		}
		if warmup {
			event["possibleWarmupZero"] = true
		}
		if a.asJSON {
			r := verified(op, p.ID, event, "")
			r.SchemaVersion, r.ObservedAt, r.Evidence = 1, time.Now().UTC(), evidence
			err = enc.Encode(r)
		} else {
			_, err = fmt.Fprintln(a.out, human)
		}
		if err != nil {
			end, outErr = "output_error", failure("watch_output", "Could not write watch sample")
			break
		}
		count++
	}
	data := map[string]any{"kind": "summary", "samples": count, "end": end}
	if outErr != nil {
		r := failed(op, p.ID, outErr)
		r.Data, r.Evidence = data, evidence
		return r
	}
	r := verified(op, p.ID, data, fmt.Sprintf("Watch complete: %d samples (%s).", count, end))
	r.Evidence = evidence
	return r
}

func (c *controllerClient) openRuntimeWatch(ctx context.Context, domain string, query url.Values) (*websocket.Conn, *commandError) {
	u := *c.endpoint
	u.Path = strings.TrimRight(u.Path, "/") + "/" + domain
	u.RawPath = strings.TrimRight(c.endpoint.EscapedPath(), "/") + "/" + domain
	u.RawQuery = query.Encode()
	header := make(http.Header)
	if c.token != "" {
		header.Set("Authorization", "Bearer "+c.token)
	}
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: c.http, HTTPHeader: header,
	})
	if err == nil {
		return conn, nil
	}
	if resp != nil {
		var e *commandError
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			e = failure("unauthorized", "Controller rejected authentication; verify the selected profile credential")
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			e = unsupported("The Controller did not expose this watch route")
		default:
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				e = failure("redirect", "Controller returned a redirect; configure its final address explicitly")
			} else {
				e = unknown("watch_handshake", "Controller did not provide a usable WebSocket stream")
			}
		}
		e.HTTPStatus = resp.StatusCode
		return nil, e
	}
	var timer net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return nil, unknown("cancelled", "Watch was cancelled before the stream opened")
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timer) && timer.Timeout()):
		return nil, unknown("timeout", "Controller did not open the stream before --timeout")
	default:
		return nil, unknown("transport", "Cannot open the Controller stream with this profile; verify address, transport and TLS")
	}
}

func describeWatchSample(domain string, raw []byte, format string, first bool, token string) (string, bool, *commandError) {
	switch domain {
	case "traffic":
		var fields struct {
			Up   *int64 `json:"up"`
			Down *int64 `json:"down"`
		}
		if json.Unmarshal(raw, &fields) == nil && fields.Up != nil && fields.Down != nil && *fields.Up >= 0 && *fields.Down >= 0 {
			return fmt.Sprintf("Upload %d B/s · download %d B/s", *fields.Up, *fields.Down), false, nil
		}
	case "memory":
		var fields struct {
			Inuse *uint64 `json:"inuse"`
		}
		if json.Unmarshal(raw, &fields) == nil && fields.Inuse != nil {
			if first && *fields.Inuse == 0 {
				return "Memory 0 B (may be Controller warm-up)", true, nil
			}
			return fmt.Sprintf("Memory %d B", *fields.Inuse), false, nil
		}
	case "logs":
		var fields struct {
			Type    string  `json:"type"`
			Payload *string `json:"payload"`
			Level   string  `json:"level"`
			Message *string `json:"message"`
		}
		if json.Unmarshal(raw, &fields) == nil {
			if format == "structured" {
				if fields.Level != "" && fields.Message != nil {
					return fmt.Sprintf("%q: %q", redactRuntimeString(fields.Level, token), redactRuntimeString(*fields.Message, token)), false, nil
				}
				if fields.Type != "" && fields.Payload != nil {
					return "", false, unsupported("Controller returned legacy logs instead of the requested structured format")
				}
			} else if fields.Type != "" && fields.Payload != nil {
				return fmt.Sprintf("%q: %q", redactRuntimeString(fields.Type, token), redactRuntimeString(*fields.Payload, token)), false, nil
			}
		}
	}
	return "", false, unknown("invalid_watch_sample", "Controller returned a sample that does not match the requested stream")
}

// Never emit the selected bearer token, even if a Controller echoes it in arbitrary log or metadata fields.
func redactRuntimeString(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "[redacted]")
}

func safeRuntimeJSON(raw json.RawMessage, token string) any {
	if token == "" {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if dec.Decode(&value) != nil {
		return nil
	}
	return redactRuntimeValue(value, token)
}

func redactRuntimeValue(value any, token string) any {
	switch x := value.(type) {
	case string:
		return redactRuntimeString(x, token)
	case []any:
		for i := range x {
			x[i] = redactRuntimeValue(x[i], token)
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, item := range x {
			out[redactRuntimeString(key, token)] = redactRuntimeValue(item, token)
		}
		return out
	}
	return value
}
