# Bazel rules for remote_engflow_secure_action

## Documentation

- [Architecture and Execution Flow](docs/architecture.md) — covers the 3-rule
  chain (`engflow_upload_inputs`, `engflow_run_with_user_secrets`,
  `engflow_download_outputs`), the `remote_engflow_secure_action` macro, build
  flags, JSON schemas, and testing strategy.

## Installation

From the release you wish to use:
<https://github.com/bookingcom/rules_remote_engflow_secure_action/releases>
copy the Bzlmod snippet into your `MODULE.bazel` file.

To use a commit rather than a release, you can point at any SHA of the repo with an `archive_override` in MODULE.bazel.

For example to use commit `abc123`:

```starlark
archive_override(
    module_name = "rules_remote_engflow_secure_action",
    url = "https://github.com/bookingcom/rules_remote_engflow_secure_action/archive/abc123.tar.gz",
    strip_prefix = "rules_remote_engflow_secure_action-abc123",
    # The easiest way to set this is to commout out this line, then Bazel will print
    # a message with the correct value. Note that GitHub source archives don't have a strong
    # guarantee on the sha256 stability, see <https://github.blog/2023-02-21-update-on-the-future-stability-of-source-code-archives-and-hashes/>
    integrity = "...",
)
```

## Performance

CAS uploads (`write`, `run`) and downloads (`read --tree`) run in parallel with
digest deduplication and `BatchReadBlobs` / `BatchUpdateBlobs` batching for
small blobs. The defaults are tuned for monorepo-scale workloads (thousands of
small files).

You can tune them via CLI flags on `remote_engflow_secure_action` or via
matching attributes on `remote_engflow_secure_action`,
`engflow_upload_inputs`, `engflow_run_with_user_secrets`, and
`engflow_download_outputs`:

| CLI flag                    | Rule attribute          | Default | Description                                                                                    |
| --------------------------- | ----------------------- | ------- | ---------------------------------------------------------------------------------------------- |
| `--concurrency=N`           | `concurrency`           | `32`    | Maximum concurrent CAS upload/download operations                                              |
| `--batch-threshold-bytes=N` | `batch_threshold_bytes` | `65536` | Blobs smaller than this size use batch RPCs instead of ByteStream (`0` disables batching)      |
| `--batch-max-bytes=N`       | `batch_max_bytes`       | `0`     | Max total payload bytes per batch RPC (`0` queries server capabilities, falling back to 4 MiB) |
| `--batch-max-count=N`       | `batch_max_count`       | `256`   | Max number of blobs per batch RPC                                                              |

**Tuning guidance**:

- Raising `--concurrency` helps when transferring many small blobs over a
  high-latency link; it provides little benefit for a few large blobs or when
  the server throttles concurrent streams.
- `--batch-max-bytes=0` automatically honors the server's advertised
  `max_batch_total_size_bytes` via `Capabilities.GetCapabilities`, so you
  generally only need to override it if you want smaller batches.
