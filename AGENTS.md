# AGENTS.md

Guidance for AI coding agents (Claude Code, Codex, Cursor, etc.) working
in this repository. Human contributors should also skim it, but the real
onboarding doc is `CONTRIBUTING.md`.

## What this repo is

`rules_remote_engflow_secure_action` is a Bzlmod-only Bazel ruleset that
ships a single prebuilt Go tool — `remote_engflow_secure_action` — via a
toolchain. The tool is a minimal REAPI client (see
`cmd/remote_engflow_secure_action/`) with three subcommands:

- `run` — execute a remote action on an EngFlow endpoint
- `write` — upload a local file to the CAS
- `read` — download a CAS blob by digest

Downstream users consume the prebuilt binary attached to each GitHub
release. Everything under `cmd/`, `third_party/`, `go.mod`, and `go.sum`
is dev-only (`export-ignore`'d in `.gitattributes`).

## Golden rule: never hand-edit BUILD files

**Do not edit `BUILD`, `BUILD.bazel`, or any `*.bzl` file directly.**
Treat the BUILD graph as generated artifacts.

- When you add, remove, or move Go imports under `cmd/`, run:

  ```
  bazel run //:gazelle
  ```

  Gazelle rewrites `cmd/remote_engflow_secure_action/BUILD.bazel` from the
  Go sources and the `go.mod` resolver config. Hand-written dep lists
  rot the second another import changes and will be clobbered on the
  next gazelle run anyway.

- When you add or bump a Go module, edit `go.mod`, run
  `bazel run @rules_go//go -- mod tidy` to regenerate `go.sum`, then
  `bazel run //:gazelle` to refresh BUILD deps. Never add an
  `@gazelle++go_deps+...` label to a BUILD file by typing it — it will
  shift the moment gazelle re-resolves.

- Starlark formatting goes through buildifier via pre-commit. If a
  `*.bzl` or `MODULE.bazel` file needs a change that gazelle can't make
  (adding a `bazel_dep`, a new module extension, a toolchain), edit the
  file, then run `pre-commit run --all-files` (or the buildifier tool
  from `bazel_env`) to normalize it before committing.

### Where this rule is relaxed

Two BUILD trees are not under gazelle's control and **do** require
hand edits:

- `//third_party/engflow/**/BUILD.bazel` — vendored proto bindings.
  Hand-written `proto_library` + `go_proto_library` with
  `strip_import_prefix = "/third_party"` so upstream-style imports
  keep working. Gazelle is told to skip this subtree via
  `# gazelle:exclude third_party` in the root `BUILD.bazel`. Each
  package also has a stub `doc.go` so `go mod tidy` recognizes it as
  internal — do not delete those.
- `//BUILD.bazel`, `//tools/BUILD.bazel`, `//third_party/patches/BUILD.bazel`,
  `//remote_engflow_secure_action/**` — Starlark glue for the ruleset
  itself (the `bazel_env` toolbelt, the `aspect_gazelle` target, the
  toolchain repo rules, the repo-wide gazelle directives, …). Edit
  them by hand, then normalize with buildifier.

`//tools/pre_commit/BUILD.bazel` is gazelle-managed: the `py_binary`
and `py_library` rules are regenerated from `pre_commit_main.py` on
every `bazel run //:gazelle`. Only the `pip_compile`, `exports_files`,
and the gazelle directives at the top are hand-maintained. If you add
a new Python source there, run gazelle; don't type a `py_binary`.

If you are about to write to a BUILD/.bzl file **outside** those
areas, stop and run gazelle instead.

## Build / run / test

```
bazel build //cmd/remote_engflow_secure_action:remote_engflow_secure_action
```

The developer toolbelt materializes with:

```
bazel run //:bazel_env
```

After that, `./.bazel_env/bin/` holds pinned `buildifier`, `gazelle`,
`go`, `pre-commit`, and `remote_engflow_secure_action`. `direnv` will
prepend that directory to `PATH` automatically if you `direnv allow`.

## Repo layout

| Path                                 | What lives there                                           |
| ------------------------------------ | ---------------------------------------------------------- |
| `remote_engflow_secure_action/`      | The ruleset's public API (extensions, toolchain)           |
| `cmd/remote_engflow_secure_action/`  | The Go tool: subcommands, REAPI client, flags              |
| `third_party/engflow/`               | Vendored EngFlow proto bindings (hand-written BUILD files) |
| `third_party/patches/`               | Patches applied to go_deps-managed external repos          |
| `tools/`                             | gazelle target + bazelrc preset                            |
| `tools/pre_commit/`                  | aspect_rules_py py_binary wrapping pre-commit              |
| `MODULE.bazel` / `MODULE.bazel.lock` | Bzlmod graph and its committed lockfile                    |

## Secrets model (don't confuse the two)

- `engflow:secrets=<name>` platform property → **instance** secrets
  (persistent, stored via `engflow.secret.v1.Secret.Set` RPC).
- `--user-secrets=FILE.json` → **per-request** user secrets, encrypted
  with AES-256-GCM, ciphertext uploaded to CAS, and attached as
  `x-engflow-user-secrets-bin` gRPC metadata on the Execute call only.

These are different protocols. The two flags are mutually exclusive;
`cmd_run.go` refuses the combination.

## Conventions carried forward

- Always run `pre-commit run --all-files` before pushing (use
  `./.bazel_env/bin/pre-commit run --all-files` if not on `PATH`; never skip
  hooks with `--no-verify`).
- Keep commit messages conventional-commits-style (`feat:`, `chore:`,
  `fix:`). The release automation reads them to pick the next version.
- Add attribution trailers to commits authored by an AI agent.
- Don't commit `.bazel_env` (symlink into bazel-out), `.envrc.local`
  (personal overrides), or `MODULE.bazel.lock.user`; all gitignored.
