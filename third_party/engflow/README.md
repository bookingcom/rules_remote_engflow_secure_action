# Vendored EngFlow proto APIs

This directory vendors the subset of [EngFlow/engflowapis](https://github.com/EngFlow/engflowapis)
that the `remote_engflow_secure_action` tool depends on. EngFlow publishes
only the `.proto` files, not pre-generated Go bindings, so we generate them
via `rules_proto` + `rules_go`'s `go_proto_library`.

Current vendored files:

- `secret/v1/secret.proto` — the `engflow.secret.v1.Secret` service for
  managing **instance** secrets. Kept for completeness; the current client
  does not use it.
- `secret/v1/user_secrets.proto` — the `engflow.secret.v1.UserSecrets`
  envelope sent as the `x-engflow-user-secrets-bin` gRPC metadata header on
  an `Execute` request. The client encrypts a plaintext secrets blob,
  stores the ciphertext in the CAS, and ships the digest + decryption key
  via this message.
- `type/compact_digest.proto` — `engflow.type.CompactDigest`, used by
  `UserSecrets` to reference the encrypted blob. We drop the upstream
  `google.api.field_behavior` annotations (code-generation hints only) to
  avoid pulling googleapis into the dev-only dep set.

Local patches are limited to `option go_package` so the generated bindings
land under this module's import path, plus the field_behavior strip on
`compact_digest.proto`. When refreshing from upstream, re-apply those and
keep the wire format identical.
