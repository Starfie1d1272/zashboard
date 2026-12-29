# Policy groups, nodes, providers, and probes

Run `zashboard COMMAND --help` for the argument order. Use `--json --profile ID` for machine output against an explicit Controller.

- `groups select` verifies the requested member using `now` on a manual Selector or `fixed` on an automatic group. `groups unpin` verifies that `fixed` is empty. Neither changes existing connections or verifies their traffic route.
- `nodes list` lists the non-group entries visible in `/proxies`; JSON labels the `inventoryScope` as `controller-proxies` and `providerMembersEnumerated` as `false`. It is not a complete inventory of provider-owned members. Use `providers proxies list` to discover providers and `providers proxies show PROVIDER [NODE]` for provider-owned member details.
- Named node and group tests require an explicit HTTP(S) test URL. A group test deliberately probes the named group’s members; the CLI only calls the group delay endpoint on pinned builds validated to honor `keep-fixed=true`. For other builds, explicitly test an individual named node.
- Proxy/group/node results include reported optional capabilities and group settings (e.g. UDP, XUDP, TFO, MPTCP, test target, Smart settings) and cached `extra` per-target health when supplied. False and zero are values; absent fields are unknown. On an unknown fork with malformed optional metadata, core inventory stays available with `metadataIncomplete: true`. URL references with userinfo, query strings, fragments, non-HTTP(S) schemes, or invalid shapes are redacted; distinct redacted target histories retain separate opaque labels. Ordinary HTTP(S) hosts and paths remain visible, which cannot guarantee redaction of arbitrary secrets embedded in them. Review output before sharing. This does not probe any target.
- Provider inventory retains every entry and labels `Compatible` as virtual, `File`/`HTTP`/`Inline` as configured, and unfamiliar vehicle types as unknown.
- Proxy provider list/detail expose optional `subscriptionInfo`: raw signed `Upload`, `Download`, `Total`, `Expire` from the Controller, safely derived `usedBytes` and `remainingBytes` only when known and representable, plus `quotaState`/`expiryState`. Zero total is not evidence of an unlimited quota; zero expiry can mean no expiry or a missing header field. Negative/invalid expiry stays unknown. Provider update/readback still uses raw configured health targets internally.
- Whole-provider health checks use configured Controller targets and can probe every member of the named provider. They do not sweep other providers. Mihomo returns 204 without measurements; the CLI reports only fresher configured-target history observed after the request, not causation or per-request latency. Missing history, unsynchronized clocks, or absent readback may give an unknown outcome. The CLI does not trigger extra probes to obtain evidence.
- Provider refresh acknowledgment alone is not proof of a state change. A newer timestamp, changed member list, or changed rule count is evidence; unchanged or unavailable readback is unknown. Do not retry a write solely because its verification was inconclusive.
- `smart weights [GROUP]` only reads cached rankings. No entries is a valid result; unavailable groups are reported separately.

## Explicit batch operations

Examples (the profile is fixed for every item):

~~~sh
zashboard --profile local --json providers proxies update provider-a provider-b
zashboard --profile local --json providers rules update --all
zashboard --profile local --json test groups group-a group-b --url https://example.invalid/204 --expected 204
zashboard --profile local --json test nodes --all --url https://example.invalid/204 --expected 204
zashboard --profile local --json test group-members group-a group-b --url https://example.invalid/204 --expected 204
zashboard --profile local --json test provider-members provider-a --all --url https://example.invalid/204 --expected 204
~~~

- No command silently expands an omitted selection to all. Proxy-provider updates with `--all` exclude `default` and virtual `Compatible` providers; rule-provider updates enumerate the rule provider inventory. Group `--all` excludes `GLOBAL` and known empty groups, and reports unknown membership separately.
- `test nodes` addresses named eligible leaves, not policy groups. `--all` enumerates direct and configured provider member identities, retaining two different provider owners of a same-named member. An ambiguous unscoped name requires an explicit scope. `test group-members` is a separately requested manual fallback, deduplicating shared leaf identities and returning the owning `groups` array. Nested groups and Reject/RejectDrop/Block leaves are excluded rather than implicitly probed. `test provider-members` is explicitly scoped to one provider and uses the supplied test URL. None of these commands auto-fallback after a failed group/provider endpoint or add extra URLs.
- `test groups` uses the existing verified-build, `keep-fixed=true` group endpoint, retaining the per-group samples. The concurrency bound of three is for outer Controller requests, not the Controller's internal group testing. All batches accept at most 1000 resources, execute no more than three items concurrently, never retry automatically, and preserve requested item order or deterministic inventory order. Cancellation stops starting new work; an unstarted item reports unknown.
- JSON includes `items` with the explicit identity, `started`, `state`, per-item `data`, `evidence`, and `error`; `counts` and `excluded` describe the scope. Exit 0 means all item operations verified/accepted (group member samples remain individually visible), 4 takes precedence if any item outcome is unknown, 3 means every item is unsupported, otherwise any incomplete success exits 1. Mixed outcomes use `state: partial`. For individual probes a positive sample is verified, zero or the documented node-failure response is a measurement failure, and unexplained gateway errors/missing samples remain unknown. A group timeout does not fabricate failed member samples. Inspect item state and read back uncertain mutations before attempting a new command.

## Close old group connections (explicit opt-in)

`groups select GROUP MEMBER --close-old-connections` captures current connection
IDs whose chain contains the exact group before changing selection. It requires
attributable connection snapshots and a known current member. Only after a
successful selection readback **and a confirmed effective member change to the
requested member** does it close those IDs individually. It never closes newer
connections or unrelated chains. Ordinary select/unpin do not close connections;
an already selected member is a no-op with the option, and pinning an automatic
group without an effective member change does not close connections.

The existing group result is retained with `selectionState` and a separate
`connectionCleanup` receipt; incomplete closure after a verified selection
returns partial/exit 4. Per-ID request outcomes and final absence are distinct:
a 404 followed by absence does not establish that this command closed the ID.
No automatic reattempt, global close, or real traffic route probe is performed.

## Local Recorder receipts

Actual group select/unpin requests automatically record a best-effort operation
receipt when the selected HTTP(S) Controller has a unique exact URL/alias match
in the current account's private canonical local Recorder configuration and the
running loopback Recorder confirms it supports CLI receipts. Add
`--no-record-receipt` to opt out. Validation failures or opt-in same-selection
no-ops never create a receipt. A missing, mismatched, or older service is not
started, modified or contacted outside that configured local endpoint.

The existing result contains `operationReceipt`; a failed or unconfirmed receipt
never changes a selection or cleanup outcome. The recorded operation describes
the actual request outcome and any group readback, not real routing or later
connection cleanup. Use `history query --id BACKEND --kind operation --source cli-receipt`
to filter native receipts from browser receipts. No Controller token, read token,
or receipt token is included in the output. An unconfirmed receipt is not retried.
