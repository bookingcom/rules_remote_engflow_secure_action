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
