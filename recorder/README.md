# Runtime history recorder

A standalone, local evidence journal for a stock Mihomo or Smart Controller. No fork or open dashboard is required. The dashboard remains useful without the recorder; the recorder can be queried without the dashboard. It never writes Controller state and never runs forwarded commands.

## Install on the collector, not necessarily on the device running the browser

Use the [Recorder releases](https://github.com/Starfie1d1272/zashboard/releases?q=recorder-v&expanded=true). If a matching release/architecture is not published, build from this directory with **Go 1.23+**: `CGO_ENABLED=0 go build -trimpath -o zashboard-recorder .`. Do not substitute unrelated dashboard releases. Download the pinned package and compare its SHA-256 to that release's `SHA256SUMS`; this detects download corruption, not compromise of a release maintainer.

| Host | First setup | Lifecycle |
| --- | --- | --- |
| Windows amd64/arm64 | Extract the matching ZIP into an empty folder; open `Install.cmd` and confirm the displayed Controller and connection scope. If organizational policy blocks the unsigned script, use the portable binary and an approved service manager instead. | Per-user scheduled task **Zashboard Runtime Recorder** with login and recovery triggers, using a limited S4U principal (noninteractive session; no stored account password). Updates migrate an existing owned interactive task in place. Stop, start or remove it from Task Scheduler; no admin or SYSTEM task requested. |
| macOS amd64/arm64 | Extract the archive and open `Install.command` in Terminal. The package is not notarized. Respect platform or organizational policy rather than disabling protections. | User LaunchAgent `io.zashboard.recorder` runs while logged in. Use `launchctl bootout gui/$(id -u)/io.zashboard.recorder` and remove its matching plist to uninstall. |
| Linux amd64/arm64 with systemd | Extract the archive and run `sh ./Install.command` from a terminal. | `systemctl --user status/stop/start zashboard-recorder`. To uninstall: disable --now, remove its unit and its binary, then daemon-reload. Login/service-manager availability determines uptime. |
| OpenWrt / always-on appliance | Use a compatible standalone Linux binary. Place the configuration/journal on persistent storage, not tiny overlay flash or /tmp. Run under a dedicated procd service or use Native's matching template. If no compatible architecture/space exists, run the recorder on another trusted, already reachable machine. | Only the recorder is restarted, never Mihomo. Use a read/write private data directory and the 8 MiB per-controller profile where suitable. For a small single-backend collector, `GOMEMLIMIT=12MiB GOMAXPROCS=2` is a measured starting profile, not a hard RSS cap; verify the actual host and Controller response sizes. |
| NAS/container | Build from repository root: `docker build -f recorder/Dockerfile -t zashboard-recorder .`. Create a dedicated persistent directory owned by uid 10001. Run init/add against the mounted /data path, then start the container with a restart policy. | The listener is loopback only. On a trusted Linux host, host networking reaches that host's loopback; **do not** publish the Controller or make either listener public. Otherwise place a trusted HTTPS reverse proxy or query client in the same private network namespace. |

The desktop setup scripts copy the official sibling binary; neither uses a web page's credentials nor silently downloads and executes another script. They prompt for the Controller secret without echoing it. For two backends, add the second binding before restarting **only the recorder**. Reinstalling an existing package retains the private configuration and journal; uninstalling the service does not delete history. Do not run two instances against one journal directory. The recorder holds an OS lock for each backend while serving, including during migration; a second writer fails closed. Windows/macOS/Linux installers manage their own per-user service; Native may instead own the one recorder service. Check existing ownership before installing. First startup can be verified with the capabilities/coverage endpoints below.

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

For an already authorized **local managed deployment**, the installer or Agent should complete authorization without asking the user for another click. After verifying the actual running Controller, Recorder service and history, issue the private link in the Recorder owner's context:

```sh
zashboard-recorder pair --config /private/recorder/config.json --id home --origin http://127.0.0.1:9090 --dashboard http://127.0.0.1:9090/ui/ --managed-link
```

Pass the resulting fragment directly into the verified original user's browser session without logging or sending it. This works with standalone Zashboard/Recorder as well as Native deployments. The browser automatically binds only to its matching active local Controller, verifies the scoped Recorder authorization, and commits its private binding before reporting success. The returned fragment contains a non-secret `requestId`. The owner CLI can verify browser persistence without UI automation:
```sh
zashboard-recorder pair-status --config /private/recorder/config.json --id home --request-id REQUEST_ID --wait 30
```
This prints JSON with `issued`, `exchanged`, `bound`, `cancelled`, `expired`, `unknown`, or `unavailable`; only `bound` exits successfully. A browser acknowledges only after a committed binding and actual history read. Opening a browser or exchanging a code is not proof of durable authorization. A healthy existing binding is preserved. Managed grants require loopback for the Controller, Recorder and exact Dashboard origin; a URL flag alone cannot convert an ordinary grant. For another already registered loopback Controller alias, specify `--controller-alias` explicitly; managed mode cannot add an alias. The caller must already be authorized to deploy and pair the device. Ordinary remote or independent browser authorization continues to use `--link`.

The owner may cancel that exact unfinished managed request with `pair-cancel --config PATH --id ID --request-id REQUEST_ID` (also `zashboard history pair-cancel`). Cancellation frees its grant slot and invalidates the pending code and acknowledgement; it never removes origins, rotates credentials or revokes an existing binding. A confirmed binding cannot be cancelled. If the request had exchanged credentials, the result reports `credentialsMayHaveBeenIssued: true`; credentials already issued are not recalled. Repeat cancellation is verified while the same unexpired request remains current.

Open its five-minute, single-use authorization link. It carries a short-lived code in the URL fragment, scoped to that backend/origin; no persistent token appears in the link. Ordinary links replace the preceding unused link; managed issuance preserves an unfinished grant until expiry. The front end checks the controller binding; don't bind a different backend just because it has the same name. For trusted local integration without a browser, omitting `--link` prints JSON containing this backend's two sensitive tokens. Only do this in a private process and never copy it into a ticket or chat. To revoke issued capabilities, stop the recorder, rotate the affected backend tokens in the private config, clear its `origins` list as appropriate, and restart the recorder. Origin removal alone is not bearer-token revocation.

Default `baseUrl` is `http://127.0.0.1:9877`, which is **relative to the browser machine**. For another machine explicitly configure the collector's HTTPS reverse-proxy endpoint with `init --public-base https://private.example/recorder` (or edit the private config), keeping Recorder bound to loopback and limiting proxy access to authorized users. The proxy must preserve the HTTP Origin and use validated TLS. A Controller secret is never an installation credential. Web pages cannot install software on an unmanaged host; use its official installer, the trusted Native flow, or an already authorized remote recorder. Native can start the same executable and issue the same one-time link. No SSH/API remote-execution interface is provided.

### Native terminal contract (Agent-first)

The Recorder's own CLI is the full operational interface. An Agent can install, configure, start/stop through the existing service manager, inspect bindings, diagnose, query, migrate, update and verify without opening a browser or using MCP. The Dashboard is for the human-facing UI; Mihomo routing changes remain Mihomo/Native operations, never Recorder RPCs.

Use one active configuration per independent private data directory. Journals and managed grants live beside that configuration; do not place multiple active config files in the same directory or reuse a stable backend ID for a different Controller.

```sh
# No credentials in this output. One command checks all local bindings;
# specify --id to inspect one. Remote read-only mode requires --id and token-env.
zashboard-recorder version --json
zashboard-recorder config list --config PATH
zashboard-recorder status --config PATH
zashboard-recorder doctor --config PATH --id home
zashboard-recorder capabilities --config PATH --id home
zashboard-recorder overview --config PATH --id home
zashboard-recorder diagnose --config PATH --id home --provider airport --target https://example.invalid/ --fresh-seconds 300
zashboard-recorder query --config PATH --id home --kind health --all > health.jsonl
# Stop only Recorder before offline checks or changing its settings.
zashboard-recorder verify --config PATH --id home
zashboard-recorder migration-check --config PATH --id home
zashboard-recorder config set --config PATH --interval 30 --budget 33554432
zashboard-recorder config set --config PATH --id home --connections=false
zashboard-recorder config revoke --config PATH --id home --origin https://panel.example
# Removing a binding does not delete its journal.
zashboard-recorder config remove --config PATH --id home
```

Restart only Recorder after changed configuration, then verify with `status`. `config check` validates configuration without printing tokens; `config set --secret-env NAME` reads a replacement Controller secret from the named environment variable. An explicitly set empty value clears the Controller secret. Existing binding URLs are immutable in place; use the correct independent ID/authority. Changes use the same serialized configuration lock as pairing; lowering a budget also requires offline backend journal locks. Removing a binding or revoking an origin/alias invalidates its pending grant. The ordinary and managed pairing commands remain as documented above. `verify` checks all retained frames, their CRCs, authority and legacy divergence, never repairs or writes history. `migration-check` measures the candidate compressed size using the actual frame encoder and checks required free space without creating a candidate archive or publishing history.

Exit 0 means the requested operation/query succeeded. Exit 1 indicates invalid arguments, transport or other operation failure; `status`/`doctor` exit 3 when any requested backend is unavailable or its current collection is degraded. Their JSON still provides capabilities, freshness and stream-specific coverage. The separate `operational` field distinguishes an available Recorder with failed Controller observations from a Recorder that cannot read or persist history. Stored historical retention watermarks remain visible separately. `diagnose`/ `overview` success means the query completed, not that all tests passed; inspect the classification and coverage. `query --all` streams one complete JSON object per line, fixes the upper observation time before pagination and rejects malformed/foreign records, inconsistent order/window/cursors, storage errors or a changed retention watermark. An unsuccessful export may leave a prefix on stdout; only consume as a completed export if exit 0. Historical data may already have been rolled up; this is retained evidence, not a snapshot of every network event. Use an explicit fixed time window when repeating analyses. A fixed upper bound is not an atomic journal snapshot: new backfilled observations and revisions can occur while paging; for a repeatable retained snapshot, stop only Recorder and use verified offline export.

For unattended installation, extract the matching release archive and pass the raw sibling binary's verified SHA256 from the release's SHA256SUMS (not the ZIP checksum). These options do not prompt for credentials; the value is obtained from an already authorized environment. Use the asset appropriate for the host and ownership model.

```sh
sh ./Install.command --non-interactive --sha256 VERIFIED_RAW_BINARY_SHA256 --controller CONTROLLER_URL --id home --secret-env ZR_CONTROLLER_SECRET --connections
sh ./Install.command --update --sha256 VERIFIED_RAW_BINARY_SHA256
```
```powershell
.\install.ps1 -NonInteractive -SHA256 VERIFIED_RAW_BINARY_SHA256 -Controller CONTROLLER_URL -Id home -SecretEnv ZR_CONTROLLER_SECRET -Connections
.\install.ps1 -Update -SHA256 VERIFIED_RAW_BINARY_SHA256
```

The standalone installer updates only its existing per-user service and preserves configuration, history and supervisor settings. On Windows it retains an existing task unchanged; a new task uses logon and repeat recovery triggers. It returns successful machine-readable status only after checking fresh collection. A Controller outage returns degraded status without rolling back a working Recorder. An actual update startup/storage failure restores the previous binary and service state, using a temporary transaction copy that is removed on completion. If the journal format changed during migration, the incompatible previous binary is restored but its service remains disabled; reconcile preserved archives offline instead of allowing a legacy writer to fork authority. A failed initial installation may leave an installed but not yet healthy Recorder: inspect its status and service, rather than reinstalling or restarting Mihomo. For Native/system-owned services, OpenWrt and NAS, use the existing systemd/procd/launchd/WinSW or container lifecycle and the same verified binary, CLI checks and migration preflight. Do not install a second supervisor. No platform protection bypass is required. With an already-authorized local managed Dashboard, issue a managed grant using `pair --managed-link` and verify acknowledgment with `pair-status`; Agent-only history does not open any browser.

### Query from an Agent

```sh
# Trusted local operator with access to this recorder config
zashboard-recorder query --config /private/recorder/config.json --id home --kind group --limit 30
# Lower-privilege or remote Agent: ONLY the selected backend's read token is needed.
zashboard-recorder query --url https://private.example/recorder --token-env ZR_HISTORY_READ --id home --kind health --limit 40
# Actual group chain and provider, not the Smart display prediction.
zashboard-recorder query --config /private/recorder/config.json --id home --kind connection --group AI --provider airport
# Observed same-route counter deltas within a specified <=24h window.
zashboard-recorder query --config /private/recorder/config.json --id home --aggregate --from 2026-01-01T08:00:00Z --to 2026-01-01T09:00:00Z --group AI
```

HTTP v1, relative to the configured base path:

* GET `/v1/backends/{id}/capabilities`: schema version, canonical controllerUrl (no credentials), collector name, intervalSeconds, authorized connection scope and receipt support. No management operations.
* GET `/v1/backends/{id}/history`: Bearer readToken. Filters: from/to RFC3339 inclusive, kind, source, group, node, provider, target, host, connectionId, chain, providerChain, rule, rulePayload, destinationIP, process, limit 1–1000 and opaque cursor. For connections, node/provider match the actual first chain/provider-chain element, group matches later chain elements, and chain/providerChain match any element. Other labels match their named field. Latest observer time first, then deterministic ID. Response: `{version,events,nextCursor,coverage}`. Events have `{id,backendId,kind,at,observedAt,source,data}`. Case-sensitive labels match exactly. `at` is the source's original sample or action time, while the query time window uses `observedAt`. Read the next page if nextCursor is nonempty; a page may return fewer than limit when the response-byte budget is reached. The recorder streams matching compressed blocks and jumps past newer blocks using the cursor. Use a fixed upper time bound for a multi-page analysis.
* GET `/v1/backends/{id}/overview`: read token. Fixed 24 hours, 288 five-minute buckets using original probe timestamps and the latest retained observation per provider/node/target in each bucket. The last bucket supplies successful/observed counts and the successful-probe median latency. Missing observations remain empty, pressure/retention limits are explicitly incomplete, and controller coverage and last poll are reported separately from probe outcomes. A passing probe is not proof of application or account availability. No additional controller probes or stored fields are introduced. The browser refreshes only an open, visible panel at two-minute intervals. The query prioritizes recent buckets, has a two-second wall/lock limit and a 32 MiB/4096-frame scan budget, and marks unscanned buckets incomplete without reporting a storage failure. Durable health loss markers conservatively qualify affected earlier observations.
* GET `/v1/backends/{id}/diagnostics?provider=NAME&target=URL&freshSeconds=300&asOf=RFC3339`: read token. For the last known provider membership and **one exact observed target**, reports observed/last-known/removed/incomplete membership and counts fresh passing/failing/unknown members, gives timestamped coverage and supporting evidence IDs. Missing or stale samples are unknown; a success for another target isn't an AI-service result. Inspect `membershipObservedAt` for stale membership and coverage for permission or sampling failures. Membership or latest-health evidence that may have lost newer observations to retention is explicitly classified as incomplete, while available counts and evidence IDs remain queryable.
* GET `/v1/backends/{id}/aggregate?from=RFC3339&to=RFC3339&group=NAME`: read token, explicit inclusive window of at most 24 hours, same exact connection filters. Groups by observed leaf node, leaf provider and outermost group. Processes observations in global logical timestamp order, regardless of compaction order. Reports same-route/rule counter deltas only when both endpoints match the filter and have continuous coverage within the coalescing interval plus polling grace. First-observed counters for connections starting within the observed window are separate; invalid baselines, rule/filter boundaries, resets, reappeared connections, coverage gaps and retention-loss intervals are explicitly excluded. Query state and number of labeled buckets are bounded; omitted samples and overflow are explicit. Use a shorter window if the state cap is reached. Short connections and last counters can be unobserved. This is not a billing ledger or proof of a complete transfer.
* POST `/v1/backends/{id}/operations`: Bearer receiptToken only. Body `{id,at,group,action?,requested,outcome,before?,observed?,observedAt?,source?}`; action select (default) or unpin, outcome accepted/rejected/unknown. Missing source retains dashboard-receipt; cli-receipt is accepted only for native requests without a browser Origin. Capabilities advertises receiptSources; older Recorder builds must not receive CLI-labelled receipts. The updated dashboard recognizes the distinct CLI source. Retry by operation ID, allow only a monotonic outcome or missing observation, reject conflicting identity/observations. A later connection is not implicitly linked to the action. This endpoint cannot change a route.
* POST `/v1/backends/{id}/pair`: JSON `{code}` for ordinary grants, or `{code,managedController}` for owner-issued managed loopback grants, with the exact paired browser Origin. The stored grant purpose and Controller must match; the managed field alone cannot enable automatic authorization. One-use exchange returns only this backend's capability bundle. An untrusted Origin is rejected before reading history. A CLI needs no CORS permission but still requires the scoped bearer. Controller management, arbitrary URLs, and commands are not HTTP inputs.

### What the evidence proves

Only GET /version, /proxies, /providers/proxies and optionally /connections on each explicitly configured Controller are polled. No URL-delay requests, external probes, subscription refresh, collectdata, raw logs, or active traffic replay. An inaccessible stream is recorded separately as error; no Controller response is not an airport outage. `Smart.now` is a group observation, not an actual egress. Selection receipts distinguish the request/outcome/readback; an observed state change has no known actor unless independently evidenced.

* **group/controller/provider:** versions and group selection/fixed/member changes; observed provider membership/test endpoint/updated time. Provider subscription URLs/config dumps are not kept because they can confer subscription access and add no selection evidence.
* **health:** original sample timestamp, node/provider if known, actual test target if provided, delay and success. Repeated snapshots from providers and /proxies are deduplicated by their stable measurement IDs. A late observed measurement from a compacted history is still preserved; `retentionUncertain` marks measurements that cannot safely be counted as a new unique archived result. An endpoint without a known URL is not silently treated as a specific AI check. A delay measurement cannot confirm account eligibility, regional authorization, or proxy logic not exposed by the Controller.
* **connection:** opt in by explicitly assigning the sampled device/shared-network scope. Includes observed destination host/IP/port, sniffed host when provided, reported rule, rulePayload, actual chain and provider chain, traffic counters, process/path as reported by the Controller. Active connections are sampled; short-lived connections may never appear. Updates are coalesced (observed route/metadata changes, sampled counter decreases and recently departed connection reappearances immediately; long-lived ordinary counter-only changes at most every five minutes). These are observed counters, not a billing ledger; absent process/host/region is unknown. No packet body, cookies, authentication header, request/response content, or raw connection dump.
* **coverage and retention:** observer restart, endpoint errors, last successful/error polling state and periodic five-minute coverage checkpoints. Offline/sleep/partition gaps remain gaps. Oversized omitted observations and interrupted tail recovery produce durable partial-coverage markers; an oversized receipt is rejected rather than acknowledged. At most seven days of exact detail and 90 days of daily rollups, with earlier compaction under pressure. Sparse operations, membership/selection, coverage incidents, failures and representative observed chains have reserved detail space; other evicted samples contribute daily passing/failing counts by provider/target and observed route sample counts (24 labeled buckets each, plus an explicit overflow bucket). `detailDroppedThrough` and `summaryDroppedThrough` describe pressure loss. These are samples, not unique nodes, traffic totals or proven outages.
* **privacy:** original domain, IP, label, target and process values remain locally useful, including in authorized read queries. Explicit credential assignments, URL userinfo and recognized secret query fields are removed; full cookies/headers, raw configs, subscriber authorization and unlimited opaque logs are never needed. Name fields and process paths can contain arbitrary private text. No magic anonymization guarantee: before external sharing, filter the time/backend/kind, inspect values, and redact only the fields the recipient need not see. A local read token grants access to that entire authorized backend, not just a single user on a family gateway. Do not grant it to a general/shared account.

## Storage, resource bounds and rollback

The framed internal journal (`history/<id>.journal`) uses independently checksummed gzip frames with a checksum-protected size header with a 256 KiB target raw size and a 1 MiB hard frame ceiling. HTTP v1 event fields, timing, IDs and credentials are unchanged. The recorder retains a fixed-size recent-ID cache, per-frame time/type/Bloom indexes and bounded compact current-state hashes. An exact on-disk lookup confirms each Bloom hit and the globally newest revision of an imported duplicate; earlier revisions cannot reappear on later pages. Operation receipts are looked up on disk instead of retained as full rows. Diagnostics keep compact evidence only for a bounded actual-member set and report when a query limit excludes members. It does not retain the decoded full historical journal in memory. Queries decode bounded frames and paginate by observer time/ID.

`bytesPerBackend` is the **physical active journal ceiling**, default 32 MiB (8 MiB on constrained hosts). It excludes the configuration, executable and explicit legacy rollback file. A successful polling batch appends compressed frames and syncs once; unchanged polls do not write. Compaction replaces the file atomically under the writer lock and may temporarily need up to another journal-sized file on the same volume. Filesystems and flash translation layers add their own metadata/wear overhead. Do not interpret process write-byte metrics as NAND writes. RSS includes runtime, active Controller responses, caches and concurrent queries; Go memory targets are soft limits, not RSS guarantees.

A v1 JSONL archive is imported locally on first new-version startup only if its compressed representation fits. Its original bytes and timestamps are checked by round-trip SHA-256 and record validation before publication. The original `.jsonl` is **not** modified or automatically deleted. This temporary rollback copy adds its full size to disk use; migration checks that the filesystem has room for the full configured active budget and maximum compaction scratch in addition to the legacy original, and refuses before publishing if the compressed result does not fit. A bounded line reader and per-frame write limit prevent an oversized legacy record or temp journal from consuming unbounded resources. A torn framed append has its exact physical suffix preserved in a private `.journal.torn-<hash>` file before atomically replacing its good prefix with a recovery marker. The suffix is outside the active budget and can be archived separately after review. Complete checksum failure is not silently truncated. If an old recorder modifies the legacy file after migration, the new recorder refuses to open ambiguous history. Reconcile both archives offline.

To downgrade or export retained evidence, stop the recorder and use a new private output file:

```sh
zashboard-recorder export-legacy --config /private/recorder/config.json --id home --output /private/export/home-retained.jsonl
```

This verifies checksums, writes the original retained record bytes without overwriting a file, and refuses while another writer holds the backend. The uncompressed export can be substantially larger than the compressed journal; a legacy service needs a suitable storage budget. After a verified migration and any required rollback export, the operator may archive or remove the old JSONL separately. Never point the old and new services at the same live binding.

## Verify

`go test -race ./...` runs isolated synthetic Controller fixtures (one Smart-like, one standard/partial) with no real proxy traffic: scoped authorization, origins, one-use grant, operation deduplication, stable sample timestamp and labels, explicit capture limitations and bounded retention. `go test -bench=. -benchmem` measures already-seen records; this microbenchmark is not a router RAM/flash or desktop installer qualification.

### Reproduce capacity and local evidence checks

Run `go test -run '^$' -bench FourSyntheticDays -benchtime=1x -benchmem` to exercise identical four-day synthetic input with both 8 and 32 MiB budgets. It reports physical active journal size, retained rows, detail-loss watermark, Go heap after GC and query latency. On x86-64 WSL with Go 1.26, this fixture retained all 87,552 rows after four days in both profiles (3,693,340 physical bytes, about 2 MiB Go heap after GC, single-result query p50 below 1 ms). These are not device RSS or retention guarantees.

With a private local v1 journal, `ZASHBOARD_RECORDER_BENCHMARK_JOURNAL=/private/local.jsonl go test -run '^TestLocalJournalBenchmark$' -v` verifies a temporary migration, reopens and fully paginates it while emitting only aggregate storage/time/Go heap metrics (Linux also reports process RSS/high-water). Never commit or upload a private journal. Check sustained process RSS and physical write behavior separately on each intended collector under its actual Controller workload. If a router lacks safe RAM/flash headroom, use the same collector on an always-on NAS rather than weakening the evidence scope just to fit the router.
