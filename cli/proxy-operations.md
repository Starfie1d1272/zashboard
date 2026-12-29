# Policy groups, nodes, providers, and probes

Run `zashboard COMMAND --help` for the argument order. Use `--json --profile ID` for machine output against an explicit Controller.

- `groups select` verifies the requested member using `now` on a manual Selector or `fixed` on an automatic group. `groups unpin` verifies that `fixed` is empty. Neither changes existing connections or verifies their traffic route.
- `nodes list` lists the non-group entries visible in `/proxies`; JSON labels the `inventoryScope` as `controller-proxies` and `providerMembersEnumerated` as `false`. It is not a complete inventory of provider-owned members. Use `providers proxies list` to discover providers and `providers proxies show PROVIDER [NODE]` for provider-owned member details.
- Named node and group tests require an explicit HTTP(S) test URL. A group test deliberately probes the named group’s members; the CLI only calls the group delay endpoint on pinned builds validated to honor `keep-fixed=true`. For other builds, explicitly test an individual named node.
- Provider inventory retains every entry and labels `Compatible` as virtual, `File`/`HTTP`/`Inline` as configured, and unfamiliar vehicle types as unknown.
- Whole-provider health checks use configured Controller targets and can probe every member of the named provider. They do not sweep other providers. Mihomo returns 204 without measurements; the CLI reports only fresher configured-target history observed after the request, not causation or per-request latency. Missing history, unsynchronized clocks, or absent readback may give an unknown outcome. The CLI does not trigger extra probes to obtain evidence.
- Provider refresh acknowledgment alone is not proof of a state change. A newer timestamp, changed member list, or changed rule count is evidence; unchanged or unavailable readback is unknown. Do not retry a write solely because its verification was inconclusive.
- `smart weights [GROUP]` only reads cached rankings. No entries is a valid result; unavailable groups are reported separately.
