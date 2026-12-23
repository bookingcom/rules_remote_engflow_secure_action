# Setup & Configuration Flags

This document lists all Bazel build settings (flags) exposed by
`//remote_engflow_secure_action` that can be passed on the command line or in
your `.bazelrc`.

All path-valued flags are passed verbatim to the `remote_engflow_secure_action`
binary (never added to Bazel action `inputs`), and leading `~`, `~/`, `$HOME`,
`${HOME}` are expanded at runtime inside the Go process.

## Bazel Flags

| Flag                                                             | Type          | Default                                        | Description                                                                                                                                                                                                   |
| ---------------------------------------------------------------- | ------------- | ---------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--//remote_engflow_secure_action:cluster_url`                   | `string_flag` | `""`                                           | EngFlow cluster endpoint (e.g. `grpcs://remote.example.com:443`). Required unless individual rules set `cluster_url`.                                                                                         |
| `--//remote_engflow_secure_action:user_secrets_file`             | `string_flag` | `"~/.rules_remote_engflow_secure_action.json"` | Path to a JSON file mapping secret names to hardcoded values (`{"NAME": "VALUE", ...}`). Ignored when `user_secrets_cmd_file` is set.                                                                         |
| `--//remote_engflow_secure_action:user_secrets_cmd_file`         | `string_flag` | `""`                                           | Path to a JSON file mapping secret names to local shell commands (`{"NAME": "COMMAND", ...}`). When set, takes precedence over `user_secrets_file` (passes `--user-secrets-cmd` instead of `--user-secrets`). |
| `--//remote_engflow_secure_action:auth_config_file`              | `string_flag` | `""`                                           | Path to a JSON file containing dial/auth flags (`auth_token_file`, `auth_method`, `tls_ca`, `insecure`, `header`). Mutually exclusive with `credential_helper`.                                               |
| `--//remote_engflow_secure_action:credential_helper`             | `string_flag` | `""`                                           | Path to a Bazel-compatible credential helper executable used to obtain auth headers. Mutually exclusive with `auth_config_file`.                                                                              |
| `--//remote_engflow_secure_action:configured_exec_platform`      | `label_flag`  | `"@platforms//host"`                           | **Internal only.** Set automatically by `configured_exec_platform_transition` to capture the active `--platforms` / `--extra_execution_platforms` value. Do not set from the command line.                    |
| `--//remote_engflow_secure_action:default_concurrency`           | `int_flag`    | `32`                                           | Default maximum concurrent CAS upload/download operations. Overridable per target via `concurrency`.                                                                                                          |
| `--//remote_engflow_secure_action:default_batch_threshold_bytes` | `int_flag`    | `65536`                                        | Default size cutoff below which blobs use `BatchReadBlobs` / `BatchUpdateBlobs` instead of ByteStream (`0` disables batching). Overridable per target via `batch_threshold_bytes`.                            |
| `--//remote_engflow_secure_action:default_batch_max_bytes`       | `int_flag`    | `0`                                            | Default max total payload bytes per batch RPC (`0` queries server capabilities, falling back to 4 MiB). Overridable per target via `batch_max_bytes`.                                                         |
| `--//remote_engflow_secure_action:default_batch_max_count`       | `int_flag`    | `256`                                          | Default max number of blobs per batch RPC. Overridable per target via `batch_max_count`.                                                                                                                      |

> **Note on `user_secrets_file` vs `user_secrets_cmd_file`**:
> Because `user_secrets_file` has a non-empty default
> (`~/.rules_remote_engflow_secure_action.json`), setting
> `--//remote_engflow_secure_action:user_secrets_cmd_file` causes
> `engflow_run_with_user_secrets` to pass `--user-secrets-cmd` instead of
> `--user-secrets`. In the Go CLI itself, passing both flags directly is an
> error.

## Mutual Exclusivity Rules

- `--//remote_engflow_secure_action:auth_config_file` and
  `--//remote_engflow_secure_action:credential_helper` cannot both be set.
- Per-request user secrets (`user_secrets`) and instance secrets
  (`exec_properties["engflow:secrets"]`) cannot both be set on the same action.
- In the Go CLI, `--user-secrets` and `--user-secrets-cmd` cannot both be set.

## Config File Schemas

### `user_secrets_file`

```json
{
  "API_TOKEN": "secret-value-1",
  "DB_PASS": "secret-value-2"
}
```

- Keys and values must be non-empty strings.
- Keys must not contain `=`.
- Values must not contain NUL bytes (`\0`).

### `user_secrets_cmd_file`

```json
{
  "API_TOKEN": "op read op://vault/item/api_token",
  "DB_PASS": "pass show db/prod"
}
```

- Commands are executed locally via `sh -c` inside the Go binary process.
- Trailing `\r`/`\n` characters are stripped from stdout.
- Empty stdout or non-zero exit codes fail the invocation without leaking stdout.

### `auth_config_file`

```json
{
  "auth_token_file": "/path/to/engflow.jwt",
  "auth_method": "jwt-v0",
  "tls_ca": "/path/to/ca-bundle.pem",
  "insecure": false,
  "header": ["x-custom-header=value"]
}
```

Unknown fields are rejected. Explicit CLI flags override values loaded from
`--auth-config`.

## Example `.bazelrc` Configuration

```ini
# Cluster endpoint
build --//remote_engflow_secure_action:cluster_url=grpcs://my-cluster.engflow.com:443

# Choose ONE auth mechanism:
build --//remote_engflow_secure_action:auth_config_file=~/.engflow_auth.json
# or:
# build --//remote_engflow_secure_action:credential_helper=~/bin/engflow-cred-helper

# Optional: override the default user secrets store (~/.rules_remote_engflow_secure_action.json)
build --//remote_engflow_secure_action:user_secrets_file=~/secrets/engflow.json

# Optional: CAS I/O performance tuning defaults
build --//remote_engflow_secure_action:default_concurrency=32
build --//remote_engflow_secure_action:default_batch_threshold_bytes=65536
build --//remote_engflow_secure_action:default_batch_max_bytes=0
build --//remote_engflow_secure_action:default_batch_max_count=256
```
