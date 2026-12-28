# Runtime history recorder

A standalone, local evidence journal for a stock Mihomo or Smart Controller. No fork or open dashboard is required. The dashboard remains useful without the recorder; the recorder can be queried without the dashboard. It never writes Controller state and never runs forwarded commands.

## Install on the collector, not necessarily on the device running the browser

Use the [Recorder releases](https://github.com/Starfie1d1272/zashboard/releases?q=recorder-v&expanded=true). If a matching release/architecture is not published, build from this directory with **Go 1.23+**: `CGO_ENABLED=0 go build -trimpath -o zashboard-recorder .`. Do not substitute unrelated dashboard releases. Download the pinned package and compare its SHA-256 to that release's `SHA256SUMS`; this detects download corruption, not compromise of a release maintainer.

| Host | First setup | Lifecycle |
| --- | --- | --- |
| Windows amd64/arm64 | Extract the matching ZIP into an empty folder; open `Install.cmd` and confirm the displayed Controller and connection scope. If organizational policy blocks the unsigned script, use the portable binary and an approved service manager instead. | Per-user scheduled task **Zashboard Runtime Recorder**, at login. Stop, start or remove it from Task Scheduler; no admin or SYSTEM task requested. |
| macOS amd64/arm64 | Extract the archive and open `Install.command` in Terminal. The package is not notarized. Respect platform or organizational policy rather than disabling protections. | User LaunchAgent `io.zashboard.recorder` runs while logged in. Use `launchctl bootout gui/$(id -u)/io.zashboard.recorder` and remove its matching plist to uninstall. |
| Linux amd64/arm64 with systemd | Extract the archive and run `sh ./Install.command` from a terminal. | `systemctl --user status/stop/start zashboard-recorder`. To uninstall: disable --now, remove its unit and its binary, then daemon-reload. Login/service-manager availability determines uptime. |
| OpenWrt / always-on appliance | Use a compatible standalone Linux binary. Place the configuration/journal on persistent storage, not tiny overlay flash or /tmp. Run under a dedicated procd service or use Native's matching template. If no compatible architecture/space exists, run the recorder on another trusted, already reachable machine. | Only the recorder is restarted, never Mihomo. Use a read/write private data directory and the 8 MiB per-controller profile where suitable. |
| NAS/container | Build from repository root: `docker build -f recorder/Dockerfile -t zashboard-recorder .`. Create a dedicated persistent directory owned by uid 10001. Run init/add against the mounted /data path, then start the container with a restart policy. | The listener is loopback only. On a trusted Linux host, host networking reaches that host's loopback; **do not** publish the Controller or make either listener public. Otherwise place a trusted HTTPS reverse proxy or query client in the same private network namespace. |

The desktop setup scripts copy the official sibling binary; neither uses a web page's credentials nor silently downloads and executes another script. They prompt for the Controller secret without echoing it. For two backends, add the second binding before restarting **only the recorder**. Reinstalling an existing package retains the private configuration and journal; uninstalling the service does not delete history. Do not run two instances against one journal directory. Windows/macOS/Linux installers manage their own per-user service; Native may instead own the one recorder service. Check existing ownership before installing. First startup can be verified with the capabilities/coverage endpoints below.

### Provision and link

```sh
zashboard-recorder init --config /private/recorder/config.json
# Use --budget 8388608 for a constrained recorder; default: 32 MiB per backend.
# Load ZR_CONTROLLER_SECRET through private local input / service tooling.
zashboard-recorder add --config /private/recorder/config.json --id home --url http://127.0.0.1:9090 --secret-env ZR_CONTROLLER_SECRET --connections
zashboard-recorder serve --config /private/recorder/config.json
```

The secret environment variable is only needed during provisioning. Omit `--secret-env` for a Controller configured without a secret. The private configuration contains credentials: protect it with user-only OS permissions. Never share this file. Unix setup uses mode 0600/private parent directory. On Windows, use a per-user application directory with its private profile ACL, not a shared/public path. Stable IDs are explicit; conflicting ID/URL bindings are rejected. The on-disk archive also pins the canonical authority: reusing an ID for a different address fails closed. Different URLs might reach one Controller (e.g. aliases or two loopback endpoints on two machines); the operator must choose one canonical authority. A standard Controller does not supply a globally verifiable device identifier. No LAN scanning or arbitrary registration endpoint.

For the browser, run locally on the collector:

```sh
zashboard-recorder pair --config /private/recorder/config.json --id home --origin https://panel.example --dashboard https://panel.example/ui/ --link
```

If the browser reaches this same core via another explicit URL (for example via its private reverse proxy), add `--controller-alias https://my-host.example/mihomo` during pairing. This declares identity only; no polling URL or permission changes. Conflicting aliases are rejected.

Open its five-minute, single-use authorization link. It carries a short-lived code in the URL fragment, scoped to that backend/origin; no persistent token appears in the link. Creating another link replaces the preceding unused one. The front end checks the controller binding; don't bind a different backend just because it has the same name. For trusted local integration without a browser, omitting `--link` prints JSON containing this backend's two sensitive tokens. Only do this in a private process and never copy it into a ticket or chat. To revoke issued capabilities, stop the recorder, rotate the affected backend tokens in the private config, clear its `origins` list as appropriate, and restart the recorder. Origin removal alone is not bearer-token revocation.

Default `baseUrl` is `http://127.0.0.1:9877`, which is **relative to the browser machine**. For another machine explicitly configure the collector's HTTPS reverse-proxy endpoint with `init --public-base https://private.example/recorder` (or edit the private config), keeping Recorder bound to loopback and limiting proxy access to authorized users. The proxy must preserve the HTTP Origin and use validated TLS. A Controller secret is never an installation credential. Web pages cannot install software on an unmanaged host; use its official installer, the trusted Native flow, or an already authorized remote recorder. Native can start the same executable and issue the same one-time link. No SSH/API remote-execution interface is provided.

### Query from an Agent

```sh
# Trusted local operator with access to this recorder config
zashboard-recorder query --config /private/recorder/config.json --id home --kind group --limit 30
# Lower-privilege or remote Agent: ONLY the selected backend's read token is needed.
zashboard-recorder query --url https://private.example/recorder --token-env ZR_HISTORY_READ --id home --kind health --limit 40
```

HTTP v1, relative to the configured base path:

* GET `/v1/backends/{id}/capabilities`: schema version, canonical controllerUrl (no credentials), collector name, intervalSeconds, authorized connection scope and receipt support. No management operations.
* GET `/v1/backends/{id}/history`: Bearer readToken. Filters: from/to RFC3339 inclusive, kind, source, group, node, provider, target, host, connectionId, limit 1–1000 and opaque cursor. Latest observer time first, then deterministic ID. Response: `{version,events,nextCursor,coverage}`. Events have `{id,backendId,kind,at,observedAt,source,data}`. Case-sensitive labels match exactly. `at` is the source's original sample or action time, while the query time window uses `observedAt`. Read the next page if nextCursor is nonempty. Use a fixed upper time bound for a multi-page analysis.
* GET `/v1/backends/{id}/diagnostics?provider=NAME&target=URL&freshSeconds=300&asOf=RFC3339`: read token. For the last known provider membership and **one exact observed target**, reports observed/last-known/removed/incomplete membership and counts fresh passing/failing/unknown members, gives timestamped coverage and supporting evidence IDs. Missing or stale samples are unknown; a success for another target isn't an AI-service result. Inspect `membershipObservedAt` for stale membership and coverage for permission or sampling failures.
* POST `/v1/backends/{id}/operations`: Bearer receiptToken only. Body `{id,at,group,action?,requested,outcome,before?,observed?,observedAt?}`; action select (default) or unpin, outcome accepted/rejected/unknown. Retry by operation ID, allow only a monotonic outcome or missing observation, reject conflicting identity/observations. A later connection is not implicitly linked to the action. This endpoint cannot change a route.
* POST `/v1/backends/{id}/pair`: JSON `{code}` with the exact paired browser Origin. One-use exchange returns only this backend's capability bundle. An untrusted Origin is rejected before reading history. A CLI needs no CORS permission but still requires the scoped bearer. Controller management, arbitrary URLs, and commands are not HTTP inputs.

### What the evidence proves

Only GET /version, /proxies, /providers/proxies and optionally /connections on each explicitly configured Controller are polled. No URL-delay requests, external probes, subscription refresh, collectdata, raw logs, or active traffic replay. An inaccessible stream is recorded separately as error; no Controller response is not an airport outage. `Smart.now` is a group observation, not an actual egress. Selection receipts distinguish the request/outcome/readback; an observed state change has no known actor unless independently evidenced.

* **group/controller/provider:** versions and group selection/fixed/member changes; observed provider membership/test endpoint/updated time. Provider subscription URLs/config dumps are not kept because they can confer subscription access and add no selection evidence.
* **health:** original sample timestamp, node/provider if known, actual test target if provided, delay and success. Repeated snapshots from providers and /proxies are deduplicated. An endpoint without a known URL is not silently treated as a specific AI check. A delay measurement cannot confirm account eligibility, regional authorization, or proxy logic not exposed by the Controller.
* **connection:** opt in by explicitly assigning the sampled device/shared-network scope. Includes observed destination host/IP/port, sniffed host when provided, reported rule, rulePayload, actual chain and provider chain, traffic counters, process/path as reported by the Controller. Active connections are sampled; short-lived connections may never appear. Updates are coalesced (chain changes immediately, unchanged long-lived connections at most every five minutes). These are observed counters, not a billing ledger; absent process/host/region is unknown. No packet body, cookies, authentication header, request/response content, or raw connection dump.
* **coverage and retention:** observer restart, endpoint errors, last successful/error polling state and periodic five-minute coverage checkpoints. Offline/sleep/partition gaps remain gaps. Oversized omitted observations produce durable partial-coverage markers/counts; an oversized receipt is rejected rather than acknowledged. On disk, journals are bounded per backend: at most 7 days of detail, then daily counts, passing/failing samples and last pass/fail by exact provider/test target (24 labeled buckets plus an explicitly unlabeled overflow bucket), and coverage issues by stream/reason, up to 90 days; pressure can compact earlier, with space prioritized for actions, group/provider changes and coverage incidents. Aggregates count samples, not unique nodes or proven service outages; and `detailDroppedThrough` tells the reader where loss occurred. Retention limits are ceilings, not guaranteed days of history. Writes are append-only between compactions, not a full rewrite on every successful poll. Atomic replacement can temporarily require an additional journal's worth of free space. Configuration and executable are separate. Keep data on a suitable volume.
* **privacy:** original domain, IP, label, target and process values remain locally useful, including in authorized read queries. Explicit credential assignments, URL userinfo and recognized secret query fields are removed; full cookies/headers, raw configs, subscriber authorization and unlimited opaque logs are never needed. Name fields and process paths can contain arbitrary private text. No magic anonymization guarantee: before external sharing, filter the time/backend/kind, inspect values, and redact only the fields the recipient need not see. A local read token grants access to that entire authorized backend, not just a single user on a family gateway. Do not grant it to a general/shared account.

## Verify

`go test -race ./...` runs isolated synthetic Controller fixtures (one Smart-like, one standard/partial) with no real proxy traffic: scoped authorization, origins, one-use grant, operation deduplication, stable sample timestamp and labels, explicit capture limitations and bounded retention. `go test -bench=. -benchmem` measures already-seen records; this microbenchmark is not a router RAM/flash or desktop installer qualification.

### A measured capacity profile (not a retention guarantee)

Run `go test -run '^$' -bench FourSyntheticDays -benchtime=1x` to reproduce four synthetic days:
48 node/target measurements, 24 new sampled connections and four coverage checkpoints every five
minutes. On an x86-64 WSL host this generated 7.96 MB on day one. At 8 MiB the journal held
about one day of detail and daily aggregates for earlier days (7.93 MB total after day four).
At 32 MiB the same four days remained detailed (31.84 MB). The retained test-process Go heap
after GC was about 20/79 MiB respectively; this is neither total RSS nor a router measurement.
Connections, measurement update frequency, labels and the number of backends change these figures.
On limited router RAM/flash, prefer collecting from an always-on NAS or disable connection capture
for that binding, rather than promising seven days of detail under every load.
