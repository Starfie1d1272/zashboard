# Zashboard CLI

The native CLI talks to a running Mihomo Controller directly, independently of the dashboard or a resident service. The CLI offers read-only inspection, named Controller operations, bounded watches and explicit maintenance. Profile and feedback changes remain local.

## Install and first use

Full binaries include the no-fonts dashboard and the native CLI. Download the matching artifact from a candidate [dashboard build](https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml) or a [release](https://github.com/Starfie1d1272/zashboard/releases) that includes Full.

| System | Artifact |
| --- | --- |
| Windows | `zashboard-full-windows-amd64.exe` / `zashboard-full-windows-arm64.exe` |
| macOS | `zashboard-full-darwin-arm64` (Apple silicon) / `zashboard-full-darwin-amd64` (Intel) |
| Linux | `zashboard-full-linux-amd64` / `zashboard-full-linux-arm64` |

Match the SHA-256 in the build's `SHA256SUMS` before renaming: `sha256sum FILE` (Linux), `shasum -a 256 FILE` (macOS) or `Get-FileHash FILE -Algorithm SHA256` (PowerShell). Rename to `zashboard` (`zashboard.exe` on Windows), place it in a user PATH directory such as `~/.local/bin` on macOS/Linux, and on Unix run `chmod +x zashboard`. The manifest `artifacts.json` records edition, bytes, version, commit and hashes.

~~~sh
zashboard --json version
zashboard --json capabilities --local
zashboard --json status
zashboard --json capabilities
~~~

With no saved profiles, live Controller commands check only the default local HTTP endpoint at `127.0.0.1:9090` and require a valid Mihomo version response. This transient target is reported as `local`; it is not saved, does not read private core configuration, and sends no credentials. For an authenticated or non-default Controller, configure a named profile using a secure environment variable (omit `--token-env` only if authentication is not required):

~~~sh
zashboard profile add local --url http://127.0.0.1:9090 --token-env MIHOMO_TOKEN
zashboard --profile local --json status
~~~

Open the dashboard on demand with `zashboard --profile local ui serve`, or export it with `zashboard ui export DIRECTORY`. Lite ZIPs remain standalone static dashboards; their existing Mihomo UI update URLs are unchanged.

Mihomo Stable v1.19.36 is the initial API baseline; supported operations on older cores and Smart depend on the controller's reported capabilities and actual responses. Continuous history uses the optional Recorder. Managed domain routes require the corresponding opt-in Mihomo Native provisioning.

Default CLI state: Linux `$XDG_CONFIG_HOME/zashboard/cli` (or `~/.config/zashboard/cli`), macOS `~/Library/Application Support/zashboard/cli`, Windows `%LOCALAPPDATA%\zashboard\cli`.

### Build from source

From the repository root, with Go 1.26 and Python 3 available, build a headless development CLI:

~~~sh
cli/build.sh /tmp/zashboard development
/tmp/zashboard version
~~~

Provide the credential in the named process environment using your secret manager or safe shell input; do not put the token itself in the command. Profile files store names, endpoints and credential references, not credential values. Use HTTPS with a valid certificate for remote authenticated Controllers. The Controller client does not follow redirects or send Controller requests through environment proxies. Explicit public network diagnostics and release lookup use the host route and environment proxy settings; they never receive the Controller credential.

Use `zashboard --json capabilities --local` to obtain the installed build, edition and command help inventory offline, without reading any profile or contacting a Controller. This inventory does not establish actual Controller or Recorder support.

Use `--socket /absolute/path` for a Unix Controller socket, or `--pipe '\\.\pipe\NAME'` for a Windows Controller pipe. CLI state uses the user's configuration directory (LocalAppData on Windows). To isolate a task, set `ZASHBOARD_CONFIG_DIR` to a private absolute directory; on Windows it must be beneath the actual OS account's LocalAppData. The directory must be private, and ancestors must not grant untrusted principals the ability to modify or replace the path. On Windows a private leaf beneath a shared Temp directory is insufficient. On macOS both the standard private TMPDIR and user-owned private children of /tmp are accepted, while user-controlled symlinks and unsafe ancestors are rejected. Profiles are not activated by adding them. Once any profiles exist, explicitly specify `--profile ID` or set your persistent choice with `profile use ID`; the CLI never falls back from a configured or explicitly requested target. For changing an authenticated endpoint, select its authentication again explicitly.

For an isolated Windows PowerShell task, choose a fresh direct child of the account's LocalAppData and let the CLI create it. Do not change the ACL of existing shared directories to make the check pass:

~~~powershell
$env:ZASHBOARD_CONFIG_DIR = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) ("zashboard-task-" + [guid]::NewGuid())
zashboard --json profile list
~~~

## Output contract

`--json` returns one JSON object (watches emit JSONL samples followed by a summary) with `schemaVersion`, `operation`, `state`, `observedAt` and, where relevant, `profile`, `data`, `evidence` and `error`. JSON and JSONL are UTF-8. Prefer machine-readable state and error code to rendered messages. Exit codes: `0` verified or accepted (read the state to distinguish them), `1` rejected/failed, `2` usage, `3` unsupported on this build, `4` unknown or partial diagnostics (e.g. timeout/unreadable response). Read-back verifies the API response, not proxy traffic or route health. Capabilities use Controller scope and version-and-root-only discovery; read/write/probe domain states not actually probed remain unknown.

On Windows, a shell using a legacy console code page may misdecode Unicode names before JSON parsing. In PowerShell 7+, capture UTF-8 explicitly (without changing global locale or terminal settings):

~~~powershell
$start = [Diagnostics.ProcessStartInfo]::new("zashboard.exe")
$start.UseShellExecute = $false
$start.RedirectStandardOutput = $true
$start.StandardOutputEncoding = [Text.Encoding]::UTF8
'--json', '--profile', 'local', 'groups', 'list' | ForEach-Object { $start.ArgumentList.Add($_) }
$p = [Diagnostics.Process]::Start($start)
$json = $p.StandardOutput.ReadToEnd() | ConvertFrom-Json
$p.WaitForExit()
# Inspect both $p.ExitCode and $json.state.
~~~

## Controller commands

`zashboard --help` lists the command domains; each domain has detailed help. Use a named profile explicitly for operations that can alter network settings. See [policy groups, probes and providers](proxy-operations.md). Other domains include `rules`, `connections`, `traffic`, `memory`, `logs`, `config`, `dns`, `cache`, `geo`, `core`, `ui`, and `smart`. The core lifecycle applies only to explicitly declared standalone Controller ownership; do not use it to operate package-managed or embedded deployments. Do not retry an uncertain mutation until you have inspected current state.

## Explicit host diagnostics and update checks

- `network ip` requests the same two default public IP services as the dashboard (ipip.net and ip.sb). Select up to two distinct services by name, including ipwho.is and ipapi.is. The reported IPs describe each service's observed connection; two services may report different IPs because of host routing, VPNs or proxies. The comparison is unknown if only one result is obtained.
- `network latency [baidu|cloudflare|github|youtube ...]` requests the same HTTP favicon targets as the dashboard, at most four in parallel. A successful result measures small HTTP response completion, not ICMP, browser image decoding, throughput or an individual proxy node. HTTP errors and timeouts remain separate results, and partial reports retain their successful rows.
- These operations reach public services only on explicit invocation. They use the CLI host's normal network route and Go environment proxy configuration; they do not discover desktop PAC or remote Controller traffic. They do not select a Controller profile, follow redirects, download large files, schedule background probes or update any configuration.
- `network request --node NAME --url URL` sends an actual GET (or `--method HEAD`) through a single named node of the authorized local Mihomo installation. `network download --node NAME --url URL --output NEW_FILE` uses the same request path with streamed atomic file publication. Use `--follow` for up to five redirects, `--request-timeout 2m` and `--max-bytes N` for limits (in-memory 1 MiB by default, maximum 4 MiB; file 512 MiB by default, maximum 8 GiB). Existing files are never overwritten; a failed request leaves no published file. Node selection does not change system proxy settings, active groups, or existing connections.
- The local config and installed Mihomo binary are discovered at the standard platform locations, or may be supplied explicitly with `--config` and `--mihomo`. Only local readable config/cached provider data is used; remote profiles cannot supply node authentication. Without `--provider`, an exact configured inline node takes precedence; use `--provider NAME` to select a same-named provider node or disambiguate provider membership. For cached provider nodes, copy the exact effective name from `zashboard --profile LOCAL providers proxies show PROVIDER` (including configured prefixes, suffixes or renames), rather than the raw subscription cache name. No subscription refresh or other-node retry is made. A node requiring an independent dialer chain is currently unsupported. The ephemeral private core is retired before successful publication. Normal cancellation/timeout also retires it; forcibly killing the CLI on macOS/other systems without parent-death process support can leave its private isolated child and stage, so interrupt the CLI normally. Linux uses parent-death signaling and Windows a private kill-on-close Job Object. `observed` denotes a matching actual connection chain for every request, while `configured_pin_verified` denotes exclusive one-node configuration with incomplete observation of short requests. The target field displays only the origin, not its URL query or path. A pre-response `request_failed` result includes a typed `failureKind` (`canceled`, `deadline`, `dns`, `timeout`, `tls_certificate`, `tls`, `connect`, `eof`, or `unknown`); it does not expose raw errors or infer which upstream component failed.
- `core check-update` reads the selected Controller's version and then the official release endpoint for Stable, Alpha or Smart Alpha. Stable compares numeric release versions; Alpha compares reported hash prefixes with the single published build in release assets. A different Alpha hash indicates a different available branch build, not proven chronological ordering. Unknown builds, ambiguous assets or unavailable release metadata are explicitly unknown.
- `ui check-update [--current VERSION]` compares the local Zashboard build version or an explicitly supplied external UI version with the official latest Zashboard release. It cannot infer the selected Controller's externally deployed UI version. Both check commands are read-only and never trigger any upgrade or restart.

## Full UI

The Full build includes the same no-fonts Lite dashboard resources, compressed once and embedded in a single executable. With an existing Vite build, generate the archive using `python3 scripts/package_cli_assets.py dist cli/ui-assets.zip` and build with `ZASHBOARD_FULL=1 cli/build.sh /tmp/zashboard development`.

- `zashboard ui serve` opens a temporary HTTP listener on 127.0.0.1. Use the reported URL and stop it with Ctrl+C. Add `--profile ID` to transfer the explicitly selected HTTP(S) Controller configuration to the browser once. The browser acknowledges in-memory activation, not Controller connectivity. Only a random, short-lived session handle is kept in sessionStorage for reload (maximum eight hours and invalid after server exit); the Controller credential is never stored in browser Web Storage. `--json` emits readiness, an optional bootstrap ACK, and a final summary.
- `zashboard ui export NEW_DIRECTORY` exports the same files, refusing to overwrite or merge into an existing directory.
- `zashboard ui update` still updates the selected Controller's configured external UI, not this executable.

The Full CLI does not change Controller settings merely by opening a dashboard. Lite release ZIP names and their external-ui update URLs stay unchanged.

## Shared dashboard settings

Both CLI editions support `ui settings get`, `put` (JSON on stdin), `import FILE`, `export NEW_FILE` and `delete` against the selected Controller's single `/storage/zashboard` value. Resolve the target through the same selection rules as other Controller commands.

- `get --json` returns a GUI-compatible map under `data.settings`, plus `present` and the number of omitted fields. `export` writes just that map into a new file without overwriting.
- `put` and `import` merge recognized portable settings with the current value, and confirm the complete effective map by GET. Unsupported existing ordinary GUI config scalars are retained with their original JSON types and never shown or exported. Unknown or unsafe new input, non-config stored keys, credential fields, or non-scalar stored values block the merge without a write. Readback compares the full object, including opaque untouched values.
- `delete` removes the entire shared settings value, including any excluded entries, and checks that the Controller returns null. It does not delete other storage keys, profiles, credentials, browser localStorage or runtime configuration.
- The input format is the GUI's config-only JSON map (scalar values, including its string-encoded structured preferences), bounded to 1 MiB. The CLI restricts this further to known, value-constrained preferences; arbitrary URLs/CSS, private names/labels, setup and runtime state are excluded from export and new input. A structurally valid HTTP(S) speed-test endpoint (including local or LAN hosts) without URL credentials, query or fragment can be set and returned by get/export. The CLI never fetches it; review the path before storing or sharing a settings file because a credential embedded in an arbitrary URL path cannot reliably be detected. Other stored URL values remain opaque. For a URL-based settings file, download and review it separately, then explicitly import the file or pipe it to `put`. There is no automatic URL fetch or background sync.
- The Controller has no conditional write/ETag on this route. Avoid concurrent dashboard uploads; readback reports uncertainty on mismatched states, not transactional isolation.

## Runtime history and Recorder service

`zashboard history --help` exposes the same Recorder commands and journal. The legacy `zashboard-recorder` executable remains compatible. The unified command uses `--id` and `--config` for Recorder scope; the Controller profile store is independent. With `--json` it wraps the Recorder's native protocol result in the product envelope; `history query --all` emits JSONL samples and, for machine mode, a final summary. History protocol versions remain independent of the product version.

Full browser sessions keep scoped Recorder credentials only in server memory associated with their transient session. Same-tab reload restores the binding, and closing the native server invalidates it. Native browser operation history is memory-only unless an authorized Recorder records a receipt; ordinary Lite browser storage is unchanged.

The optional Recorder uses its established per-user desktop supervisor and storage: Linux systemd-user `zashboard-recorder.service`, macOS LaunchAgent `io.zashboard.recorder`, and Windows Task Scheduler `Zashboard Runtime Recorder`. Use `history service install/update/status/start/stop/uninstall`. Install/update reuse the existing installer and canonical executable/config/journal, never a second collector. Uninstall unregisters the owned service and retains the binary and history. To deliberately reinstall an unregistered retained configuration, use `history service install --adopt-existing` only after its previous supervisor is retired; known external supervisor registration or an occupied local Recorder endpoint blocks adoption. NAS/container/procd/system-owned deployments must use their original supervisor. Check collection separately with `history status`; a running service is not proof that collection is healthy.

## Development feedback

Use `zashboard feedback add --help` to report friction with expected/observed behavior, a blocker and an improvement. For automated use prefer `feedback add --stdin` with an explicit `{"expected":"…","observed":"…","blocker":"…","suggestion":"…","domain":"status","state":"unknown"}` object. Never include raw command arguments, credentials, node/connection details or live configs. Entries retain the build identity, are local only and expire after 30 days (up to 64 entries). `feedback export` produces JSONL with coarse dates and best-effort redaction; review it before sharing. Nothing submits an Issue automatically. `ZASHBOARD_FEEDBACK_HINT=0` disables candidate hints; stable builds never emit them.

### Managed device routes (opt-in Native)

Unlike a profile's runtime rules or a single-node request, `routes` owns only the
local device's pre-provisioned Mihomo Native slots. Native provisions protected
state and an owner inbox, and its privileged lifecycle task processes requests.
Use `routes add DOMAIN --match exact|suffix --node NODE [--provider NAME]
--ttl 30m` for a lease, or `--permanent`; use `routes list` and
`routes remove DOMAIN --match exact|suffix`. A queued request has a random ID;
`routes receipt ID` reads its outcome. The readback verifies managed selector
and local rule-provider state, **not actual traffic or existing connections**.
Requests do not reload the whole Controller config, switch unrelated groups, or
probe traffic. No `--profile` is accepted. Only the Native admin helper may
provision/reconcile; unprovisioned or unsupported layouts fail closed.
