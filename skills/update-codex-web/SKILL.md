---
name: update-codex-web
description: Update codex-web compatibility for a selected Codex release, including protocol contracts, immutable model catalogs and native utility verification. Use for Codex version upgrades; this repository does not select a runtime package.
---

# Update Codex compatibility

Read this repository's AGENTS.md and the development and ephemeral utility
sections of docs/reference.md. A consuming application supplies the exact Codex
version, executable and source. If called directly, establish those inputs before
changing the compatibility contract. Do not add a binary dependency to this
repository's flake merely to select a release.

The strict `RunEphemeralTurn` contract supports Codex 0.163.0 with both existing
model profiles. `RunPromptedEphemeralTurn` supports naming with raw Codex 0.164.0
or 0.165.0 and Luna with low or high effort. It also accepts the separate exact
0.172.0 Luna catalog, whose bytes are retained for 0.174.0 and 0.175.0,
and the distinct 0.177.3 resource shared with 0.180.0. Before live use, run
the experimental-schema and matching native checks against the exact selected executable. The strict profiles remain
low-only. The prompted contract retains the bounded runner and fixed defenses.
Its prompt
guides the model without establishing tool-effect isolation. Preserve both API
contracts; do not relabel a prompted native pass as strict isolation evidence.
The consuming runtime verifies the exact executable. Identical catalog bytes or
a pathname cannot identify a native version.

## Inspect the selected release

Record the exact executable's version and SHA-256, its package/source revisions
and any downstream patches. Compare upstream changes since the supported release
for request/event shapes, config keys and defaults, native tools, catalog fields,
daemon startup, persistence and cancellation. A version string does not identify
a patched executable or an already-running daemon.

Generate schemas from that executable in disposable private state:

```sh
CODEX_HOME="$probe_home" "$codex_binary" app-server generate-json-schema \
  --experimental --out "$schema_dir"
python3 test/codex_protocol_contract.py "$schema_dir" codex/client.go
python3 test/codex_ephemeral_config_contract.py "$codex_source/core/config.schema.json"
```

Use absolute paths belonging to this update. Run tools in the repository's Nix
environment. The config source must belong to the exact built candidate,
including relevant downstream changes. Preserve the request-corpus call-site
coverage and validation of fields actually consumed by the client. Adapt client
code only where the selected protocol requires it; retain public capabilities
and fail-closed utility behavior.

## Refresh catalogs together

The full fixture in codex/testdata/ephemeral-models.json is the unchanged 0.163
source models-manager/models.json. The 0.164 source is byte-identical. Retain
one canonical resource per catalog and provenance for both releases. Derive
codex/ephemeral_luna_models.json from that same full catalog, selecting only Luna
and changing its tool_mode to direct, experimental_supported_tools to an empty
list, and use_responses_lite to false. Preserve all other Luna metadata.

```sh
python3 skills/update-codex-web/scripts/refresh-catalogs.py \
  --source "$codex_source" --version "$codex_version"
```

For `--version 0.165.0`, the helper validates the exact source catalog, the
addition of Terra and unchanged retained metadata, then writes a separate 0.165
provenance record. It preserves strict fixtures and the shared Luna resource.

For `--version 0.172.0`, use upstream tag `rust-v0.172.0`, commit
`3d86e43b075adeba2193ec5c22ac92f55afd82e6`. The helper requires the exact
667,893-byte full catalog, SHA-256
`d50b6749506d97e5f334dbabcb666eb1689f423cf3e88cfabdcf3c536b873068`, and
62,432-byte derived Luna catalog, SHA-256
`8e13505e9735049a6fd25579d30525bb8c3a1d016b00d9a0cdf98d804fa579b8`.
It writes only `codex/ephemeral_luna_models_0172.json` and separate 0.172
provenance. Select Luna and apply only the existing three transformations; keep
all remaining selected-source metadata. Do not copy the new full catalog into
the strict fixture or overwrite retained resources or provenance. The prompted
helper accepts either the retained Luna catalog or this exact new resource,
while the
strict helper retains its original model/catalog pairs. Every other content or
model combination fails; no caller supplies an acceptance hash.

For `--version 0.174.0`, use upstream tag `rust-v0.174.0`, commit
`2d42293d1d32079068f1e4ed8aa70fdbf146ec01`. Its full and derived catalog bytes
match 0.172 exactly. The helper verifies both hashes, reuses
`codex/ephemeral_luna_models_0172.json` without rewriting it, and writes separate
0.174 provenance. Content equality does not identify the native release.

For `--version 0.175.0`, the catalog bytes also match 0.172. Use source
commit `e238de1bcd1053af0d24da373a37391f5dd4df63` and the separate
`TestPromptedEphemeral0175ProtocolIntegration` selector.

For `--version 0.177.3`, use upstream commit
`58a34cdec07973026e933ce8ee6d436df11d22b9`. The catalog adds GPT-6.3 Astra
and changes Luna's priority. The helper verifies the full and derived hashes
in [the reference](../../docs/reference.md#ephemeral-utility-turns) and writes
`codex/ephemeral_luna_models_0177.json` and separate provenance. Use
`TestPromptedEphemeral0177ProtocolIntegration` with this exact resource.

For `--version 0.180.0`, use upstream commit
`cc8ab2ea5654c15673ca3095fee461c88429a0c3`. Both catalogs match
0.177.3 byte for byte. The helper verifies the retained Luna file
and writes separate provenance. Run
`TestPromptedEphemeral0180ProtocolIntegration` with that file and the
[0.180.0 executable](../../docs/reference.md#ephemeral-utility-turns).

For `--version 0.163.0`, the helper regenerates the strict catalogs and their
original provenance. For `--version 0.164.0`, it verifies that both generated
catalogs match the existing canonical resources, then writes separate prompted
provenance without overwriting the strict resource or provenance. It prints both
hashes. A mismatch requires compatibility inspection; do not manufacture version
distinctions through changed metadata, copied JSON files or trusted pathnames.

Keep corresponding immutable hashes in codex/ephemeral.go, tests and the
reference aligned with actual catalog content. Preserve both strict model/effort
pairs and the prompted Luna/low and Luna/high pairs. Require `model/list` to
advertise the requested effort before thread creation. Do not broaden accepted
contents or change ApplyPatch metadata to make an upgrade pass.

## Verify and return evidence

Run focused Go/browser checks, request corpus coverage and the exact schema and
config-policy checks before final review. Follow the caller's normal commit,
review and publication gates; when orchestrated, return the completed committed
changes for its combined final review before long native tests.

Catalog preparation can run focused fake-transport controls and
`python3 test/codex_protocol_contract.py --coverage-only codex/client.go` without
starting a native binary. The shared 0.172/0.174 catalog does not establish
compatibility with either native selector. Checked-in schemas omit experimental fields and cannot
replace experimental-schema validation. Reuse exact existing schema evidence
when available; otherwise generate the schemas once from the selected binary
when native execution is authorized. Validate the full corpus and fixed config
policy before running the affected native fixture.

After review, follow docs/reference.md for namespace ownership and the native
selector matching the supported contract. Strict 0.163 requires hostile-dispatch
integration with both model profiles. Prompted raw 0.164 naming records actual
tool schemas without requiring an empty list or absent registry handlers. It
still checks fixed requests, output, retry proof, question rejection, deadlines
and process teardown. Retain binary/source/patch/catalog identities and actual
observations. Missing prerequisites or failed required checks block release.
Fake transports and schemas establish neither native isolation nor real-provider
adherence to naming instructions. The consuming runtime owns its real naming
canary and native state/activation verification.

Return the final source revision, selected Codex/source identities, catalog
hashes, API/compatibility changes, executed checks and remaining release gates.
The consuming runtime owns its dependency pin and deployment. Existing callers
must update their catalog and library selection together.
