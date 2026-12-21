# Architecture: Remote EngFlow Secure Actions

`rules_remote_engflow_secure_action` enables a Bazel build action to execute
remotely on an EngFlow cluster while consuming **local user secrets** — without
ever placing plaintext secrets into Bazel's action graph, sandbox, cache key,
or Content Addressable Storage (CAS).

## Overview

The user-facing macro `remote_engflow_secure_action` (loaded from
`//remote_engflow_secure_action:defs.bzl`) expands into a chain of **three
rules**:

```mermaid
flowchart LR
    srcs["srcs + tool (runfiles)"] --> S1["1. engflow_upload_inputs<br/>(remote, ENGFLOW_RPC_CREDENTIALS)"]
    S1 -- "CasInputDigestsInfo<br/>(input_digests.tsv)" --> S2["2. engflow_run_with_user_secrets<br/>(local, no-remote-exec, no-sandbox)"]
    tool["tool (exec_properties_aspect)"] -- "ExecPropertiesInfo" --> S2
    secrets["--//remote_engflow_secure_action:user_secrets_file<br/>(verbatim, shell-expanded at runtime)"] -.-> S2
    auth["--//remote_engflow_secure_action:auth_config_file<br/>(verbatim JSON flags path)"] -.-> S2
    S2 -- "CasOutputDigestsInfo<br/>(output_digests.tsv)" --> S3["3. engflow_download_outputs<br/>(remote, ENGFLOW_RPC_CREDENTIALS)"]
    S3 -- "DefaultInfo +<br/>RemoteOutputsDirectoryInfo" --> consumers["Downstream Bazel rules"]
```

## Sequence of Execution

```mermaid
sequenceDiagram
    participant Bazel as Bazel Host
    participant CAS as EngFlow CAS
    participant RE as EngFlow Execution
    participant Worker as Remote Worker

    Note over Bazel,Worker: Step 1 — engflow_upload_inputs (remote)
    Bazel->>Worker: Schedule upload action (exec_properties: engflow:secrets=ENGFLOW_RPC_CREDENTIALS)
    Worker->>Worker: Write $ENGFLOW_RPC_CREDENTIALS to 0600 temp file (trap rm on EXIT)
    Worker->>CAS: remote_engflow_secure_action write (jwt-v0, --auth-token-file)
    CAS-->>Worker: Input file / executable / directory digests
    Worker-->>Bazel: input_digests.tsv

    Note over Bazel,RE: Step 2 — engflow_run_with_user_secrets (local: no-remote-exec, no-sandbox)
    Bazel->>Bazel: Shell-expand user_secrets_file & auth_config_file (no eval)
    Bazel->>Bazel: Filter local secrets store to --user-secret-name values
    Bazel->>Bazel: Encrypt filtered secrets with AES-256-GCM (random 256-bit key + 96-bit nonce)
    Bazel->>CAS: Upload ciphertext blob (nonce || ciphertext || tag)
    Bazel->>RE: Execution.Execute with x-engflow-user-secrets-bin metadata<br/>+ input digests + --platform flags from aspect + --output-digest
    RE->>Worker: Run tool with decrypted secrets as env vars
    Worker->>CAS: Store outputs (files & directory Trees)
    RE-->>Bazel: ActionResult digests (no local download)
    Bazel->>Bazel: Write output_digests.tsv

    Note over Bazel,Worker: Step 3 — engflow_download_outputs (remote)
    Bazel->>Worker: Schedule download action (exec_properties: engflow:secrets=ENGFLOW_RPC_CREDENTIALS)
    Worker->>Worker: Write $ENGFLOW_RPC_CREDENTIALS to 0600 temp file (trap rm on EXIT)
    Worker->>CAS: remote_engflow_secure_action read [--tree] (jwt-v0, --auth-token-file)
    CAS-->>Worker: Output blobs & directory trees
    Worker-->>Bazel: Materialized outs + out_dirs (RemoteOutputsDirectoryInfo)
```

## The Three Rules

### 1. `engflow_upload_inputs`

- **Execution**: Runs remotely on the EngFlow cluster with
  `exec_properties = {"engflow:secrets": "ENGFLOW_RPC_CREDENTIALS"}` (set by
  the `remote_engflow_secure_action` macro; callers using the rule directly
  should pass the same `exec_properties`).
- **Toolchain**: Resolves `//remote_engflow_secure_action/toolchain:type` for
  the remote execution platform.
- **Auth**: Reads `ENGFLOW_RPC_CREDENTIALS` from the environment, writes it to a `0600` temp
  file created under `umask 077` with an `EXIT` cleanup trap, and passes
  `--auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE"` so the token never
  appears on argv or in logs.
- **Behavior**: Calls `remote_engflow_secure_action write` for every input
  file, directory, and (when provided) the `tool` executable and its runfiles.
  - Note: In this tool, `write` uploads a local path to CAS and prints its
    digest (`HASH/SIZE\tPATH[\t# executable|# directory]`), while `read`
    downloads a CAS blob/tree by digest.
- **Outputs**:
  - `DefaultInfo(files = depset([manifest]))`
  - `CasInputDigestsInfo(manifest, tool_executable_path, input_files)`
  - `ExecPropertiesInfo` (forwarded from `tool` via `exec_properties_aspect`)

### 2. `engflow_run_with_user_secrets`

- **Execution**: Tagged `execution_requirements = {"no-remote-exec": "1",
"no-sandbox": "1"}` so it runs locally with access to the developer's or CI
  runner's local secrets store and authentication config.
- **Aspect**: Attaches `exec_properties_aspect` to `tool` (following `alias`
  targets) to extract its `exec_properties` and forward them as
  `--platform=KEY=VALUE` flags on the remote `Action`.
  - If `tool` sets `exec_properties["engflow:secrets"]` while `user_secrets`
    is non-empty, analysis fails immediately (instance secrets and per-request
    user secrets are mutually exclusive).
- **Inputs**: Only the input digest manifest from Step 1 and the toolchain
  binary. Neither the secrets store nor the auth config JSON is ever added to
  Bazel's `inputs`.
- **Flags (passed verbatim)**:
  - `//remote_engflow_secure_action:user_secrets_file`
    (default: `~/.rules_remote_engflow_secure_action.json`)
  - `//remote_engflow_secure_action:user_secrets_cmd_file` (default: `""`;
    when set, passes `--user-secrets-cmd` instead of `--user-secrets`)
  - `//remote_engflow_secure_action:auth_config_file` (default: `""`)
  - Both string values are passed verbatim as positional arguments to the
    action wrapper and expanded at runtime (`~`, `~/...`, `$HOME`, `${HOME}`)
    using pure POSIX parameter expansion — never `eval` and never expanded by
    Bazel.
- **Secrets filtering**: Passes `--user-secret-name=<name>` for each secret
  listed in `user_secrets`. The Go tool filters the JSON store to only those
  names and fails if any requested name is absent.
- **Outputs**: Uses `--output-digest=PATH` (never `--output=`), so outputs are
  NOT downloaded locally. Emits `output_digests.tsv` via
  `CasOutputDigestsInfo(manifest, outs, out_dirs)`.
- **Caching**: Defaults to `do_not_cache = False` (cached remotely by default).

### 3. `engflow_download_outputs`

- **Execution**: Runs remotely on the EngFlow cluster with the same
  `ENGFLOW_RPC_CREDENTIALS` + temp-file `jwt-v0` pattern as Step 1.
- **Behavior**: Parses `output_digests.tsv` from Step 2 and runs
  `remote_engflow_secure_action read` for each declared file output and
  `read --tree` for each declared directory output (`declare_directory`
  TreeArtifact).
- **Outputs**:
  - `DefaultInfo(files = depset(all_outputs))`
  - `RemoteOutputsDirectoryInfo(files, outs, out_dirs, paths)` so downstream
    Bazel rules can consume the materialized paths through a structured
    provider as well as standard labels.

## Build Settings & Config Files

| Flag                                                     | Default                                      | Description                                                                                                      |
| -------------------------------------------------------- | -------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| `--//remote_engflow_secure_action:user_secrets_file`     | `~/.rules_remote_engflow_secure_action.json` | Path to JSON object `{"NAME": "VALUE", ...}` read only at local action runtime.                                  |
| `--//remote_engflow_secure_action:user_secrets_cmd_file` | `""`                                         | Path to JSON object `{"NAME": "COMMAND", ...}` executed locally via `sh -c` to resolve secret values at runtime. |
| `--//remote_engflow_secure_action:auth_config_file`      | `""`                                         | Path to JSON object containing dial/auth flags for `remote_engflow_secure_action`.                               |

### `auth_config_file` JSON schema

```json
{
  "auth_token_file": "/path/to/engflow.jwt",
  "auth_method": "jwt-v0",
  "tls_ca": "/path/to/ca-bundle.pem",
  "insecure": false,
  "header": ["x-custom-header=value"]
}
```

Unknown fields are rejected. Explicit CLI flags always override values loaded
from `--auth-config`.

### `user_secrets_file` JSON schema

```json
{
  "API_TOKEN": "secret-value-1",
  "DB_PASS": "secret-value-2"
}
```

Values must be non-empty strings without newlines or NUL bytes.

## Usage Example

```starlark
load("@rules_remote_engflow_secure_action//remote_engflow_secure_action:defs.bzl", "remote_engflow_secure_action")

remote_engflow_secure_action(
    name = "deploy_artifact",
    tool = "//tools:my_runner",
    srcs = ["//config:inputs"],
    outs = ["result.txt"],
    out_dirs = ["result_dir"],
    args = ["--target=staging"],
    env = {"ENV": "staging"},
    user_secrets = ["API_TOKEN", "DB_PASS"],
    cluster_url = "grpcs://my-cluster.engflow.com:443",
)
```

Run with default secrets store (`~/.rules_remote_engflow_secure_action.json`):

```bash
bazel build //pkg:deploy_artifact \
  --//remote_engflow_secure_action:auth_config_file=~/.engflow_auth.json
```

Override the secrets store path (passed verbatim, expanded in the action):

```bash
bazel build //pkg:deploy_artifact \
  --//remote_engflow_secure_action:user_secrets_file=~/secrets/ci.json \
  --//remote_engflow_secure_action:auth_config_file=~/secrets/engflow_auth.json
```

## Testing Without a Remote Cluster

Because no live EngFlow cluster is available in CI or local dev:

1. **Go mock REAPI gRPC simulation**
   (`cmd/remote_engflow_secure_action/simulation_test.go`): spins up an
   in-process gRPC server implementing `ContentAddressableStorage`,
   `ByteStream`, and `Execution`, and runs the full 3-step chain
   (`write` -> `run` -> `read`/`read --tree`). It decrypts
   `x-engflow-user-secrets-bin` to verify only requested secrets were sent,
   checks `jwt-v0` auth metadata and `--auth-config` headers, verifies
   `Platform.Properties`, executable bits, no local download in Step 2, and
   round-tripped directory trees in Step 3.
2. **Starlark analysis tests**
   (`remote_engflow_secure_action/tests/secure_action_test.bzl`): validates
   provider chaining, `exec_properties_aspect` extraction, verbatim flag
   forwarding, secrets-store exclusion from action inputs, and `--output-digest`
   usage without `--output=`.
3. **Action graph inspection**: `bazel aquery` verifies
   `ExecutionInfo: {engflow:secrets: ENGFLOW_RPC_CREDENTIALS}` on Steps 1 & 3
   and `ExecutionInfo: {no-remote-exec: 1, no-sandbox: 1}` on Step 2.
