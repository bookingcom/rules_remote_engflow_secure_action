"""Rules implementing the 3-step chained remote secure action workflow.

Step 1 (`engflow_upload_inputs`):
    Runs remotely on the EngFlow cluster with the `ENGFLOW_RPC_CREDENTIALS`
    on-demand secret enabled via `exec_properties = {"engflow:secrets": ...}`.
    Uploads input files/directories (and optionally the runnable target and its
    runfiles) to CAS using the remote toolchain binary and writes a digest
    manifest file.

Step 2 (`engflow_run_with_user_secrets`):
    Runs locally with `execution_requirements = {"no-remote-exec": "1",
    "no-sandbox": "1"}`. Reads the input digest manifest from step 1, extracts
    `exec_properties` from the runnable target via `exec_properties_aspect`,
    passes the user-secrets store path and auth-config JSON path verbatim so
    they are resolved only by the remote_engflow_secure_action tool (never
    read or expanded by Bazel; the tool handles ~, $HOME, and ${HOME}), and
    schedules a remote `run` with `--output-digest` (no local download).
    Produces an output digest manifest. `$(rlocationpath :NAME)` and
    `$(rootpath :NAME)` references in `args` are expanded to the remote
    action's input-root layout for NAMEEs declared in `outs`/`out_dirs`;
    other location-style refs (e.g. to `tool`) are expanded via
    `bazel_lib`'s `expand_locations`.

Step 3 (`engflow_download_outputs`):
    Runs remotely on the EngFlow cluster (same `ENGFLOW_RPC_CREDENTIALS`
    mechanism as step 1). Reads the output digest manifest from step 2,
    downloads output files and directory trees via the remote toolchain binary,
    and exposes them through both `DefaultInfo` and `RemoteOutputsDirectoryInfo`.
"""

load("@bazel_lib//lib:expand_make_vars.bzl", "expand_locations")
load("@bazel_skylib//rules:common_settings.bzl", "BuildSettingInfo")
load(":aspect.bzl", "exec_properties_aspect", "platform_info_aspect")
load(
    ":providers.bzl",
    "CasInputDigestsInfo",
    "CasOutputDigestsInfo",
    "ExecPropertiesInfo",
    "RemoteOutputsDirectoryInfo",
)
load(":transitions.bzl", "configured_exec_platform_transition")

_TOOLCHAIN_TYPE = "//remote_engflow_secure_action/toolchain:type"

def _resolve_cluster_url(ctx):
    if ctx.attr.cluster_url:
        return ctx.attr.cluster_url
    val = ctx.attr._cluster_url[BuildSettingInfo].value
    if not val:
        fail(
            "%s: --//remote_engflow_secure_action:cluster_url is not set. " % ctx.label +
            "Pass --//remote_engflow_secure_action:cluster_url=grpcs://<cluster>:443.",
        )
    return val

def _runfiles_path(short_path, workspace_name):
    """Maps a File.short_path to its runfiles-tree-relative path.

    - Main-repo files (short_path = `<pkg>/<name>`) become `<workspace>/<pkg>/<name>`.
    - External-repo files (short_path = `../<repo>/<pkg>/<name>`) become
      `<repo>/<pkg>/<name>`.

    This matches Bazel's `$(rlocationpath :label)` expansion, so the REAPI
    input root can be used as a runfiles tree by tools that call `rlocation`
    at runtime (sh_binary launchers, go_binary runfiles lookups, …).
    """
    if short_path.startswith("../"):
        return short_path[len("../"):]
    return workspace_name + "/" + short_path

_UPLOAD_SCRIPT = """\
set -eu

TOOL="$1"
CLUSTER_URL="$2"
INSTANCE="$3"
MANIFEST="$4"
shift 4

CRED="${ENGFLOW_RPC_CREDENTIALS:-}"
if [ -z "$CRED" ]; then
    echo "error: ENGFLOW_RPC_CREDENTIALS environment variable is not set" >&2
    exit 1
fi

OLD_UMASK="$(umask)"
umask 077
TOKEN_FILE="$(mktemp)"
umask "$OLD_UMASK"
trap 'rm -f "$TOKEN_FILE"' EXIT
printf '%s' "$CRED" > "$TOKEN_FILE"
unset CRED

: > "$MANIFEST"

while [ "$#" -ge 3 ]; do
    KIND="$1"
    LOCAL_PATH="$2"
    ACTION_PATH="$3"
    shift 3

    if [ -n "$INSTANCE" ]; then
        LINE="$("$TOOL" write --kind="$KIND" --server="$CLUSTER_URL" --instance="$INSTANCE" --auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE" "$LOCAL_PATH")"
    else
        LINE="$("$TOOL" write --kind="$KIND" --server="$CLUSTER_URL" --auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE" "$LOCAL_PATH")"
    fi

    VALUE="$(printf '%s\\n' "$LINE" | cut -f1)"
    ANNOTATION="$(printf '%s\\n' "$LINE" | cut -f3- -s)"
    if [ -n "$ANNOTATION" ]; then
        printf '%s\\t%s\\t%s\\n' "$VALUE" "$ACTION_PATH" "$ANNOTATION" >> "$MANIFEST"
    else
        printf '%s\\t%s\\n' "$VALUE" "$ACTION_PATH" >> "$MANIFEST"
    fi
done
"""

_RUN_SCRIPT = """\
set -eu

TOOL="$1"
CLUSTER_URL="$2"
INSTANCE="$3"
INPUT_MANIFEST="$4"
OUTPUT_MANIFEST="$5"
SECRETS_FILE="$6"
AUTH_CONFIG="$7"
WORK_DIR="$8"
DO_NOT_CACHE="$9"
CREDENTIAL_HELPER="${10}"
shift 10

# $SECRETS_FILE, $AUTH_CONFIG, and $CREDENTIAL_HELPER are passed through to the
# tool verbatim; the tool resolves ~, $HOME, and ${HOME} via os.UserHomeDir().
# Keeping path expansion out of this shell avoids relying on $HOME being
# present in the action env (Bazel strips it for hermeticity).

OLD_UMASK="$(umask)"
umask 077
FLAG_ARGS_FILE="$(mktemp)"
umask "$OLD_UMASK"
trap 'rm -f "$FLAG_ARGS_FILE"' EXIT

emit_arg() {
    printf '%s\\0' "$1" >> "$FLAG_ARGS_FILE"
}

emit_arg "run"
emit_arg "--server=$CLUSTER_URL"
if [ -n "$INSTANCE" ]; then
    emit_arg "--instance=$INSTANCE"
fi
if [ -n "$WORK_DIR" ]; then
    emit_arg "--working-directory=$WORK_DIR"
fi
if [ "$DO_NOT_CACHE" = "1" ]; then
    emit_arg "--do-not-cache"
fi
emit_arg "--user-secrets=$SECRETS_FILE"
if [ -n "$AUTH_CONFIG" ]; then
    emit_arg "--auth-config=$AUTH_CONFIG"
fi
if [ -n "$CREDENTIAL_HELPER" ]; then
    emit_arg "--credential-helper=$CREDENTIAL_HELPER"
fi
emit_arg "--output-digests-file=$OUTPUT_MANIFEST"

while IFS="$(printf '\\t')" read -r DIGEST ACTION_PATH ANNOTATION; do
    if [ -z "$DIGEST" ]; then
        continue
    fi
    case "$ANNOTATION" in
        *"# directory"*)
            emit_arg "--input-dir-digest=$ACTION_PATH=$DIGEST"
            ;;
        *"# executable"*)
            emit_arg "--input-exec-file-digest=$ACTION_PATH=$DIGEST"
            ;;
        *"# symlink"*)
            emit_arg "--input-symlink=$ACTION_PATH=$DIGEST"
            ;;
        *)
            emit_arg "--input-file-digest=$ACTION_PATH=$DIGEST"
            ;;
    esac
done < "$INPUT_MANIFEST"

for ARG in "$@"; do
    emit_arg "$ARG"
done

xargs -0 "$TOOL" < "$FLAG_ARGS_FILE"
"""

_DOWNLOAD_SCRIPT = """\
set -eu

TOOL="$1"
CLUSTER_URL="$2"
INSTANCE="$3"
MANIFEST="$4"
shift 4

CRED="${ENGFLOW_RPC_CREDENTIALS:-}"
if [ -z "$CRED" ]; then
    echo "error: ENGFLOW_RPC_CREDENTIALS environment variable is not set" >&2
    exit 1
fi

OLD_UMASK="$(umask)"
umask 077
TOKEN_FILE="$(mktemp)"
umask "$OLD_UMASK"
trap 'rm -f "$TOKEN_FILE"' EXIT
printf '%s' "$CRED" > "$TOKEN_FILE"
unset CRED

while [ "$#" -ge 3 ]; do
    KIND="$1"
    ACTION_PATH="$2"
    LOCAL_PATH="$3"
    shift 3

    ENTRY="$(awk -F'\\t' -v p="$ACTION_PATH" '$2 == p { print $1 "\\t" $3; exit }' "$MANIFEST")"
    if [ -z "$ENTRY" ]; then
        echo "error: output path '$ACTION_PATH' not found in digest manifest '$MANIFEST'" >&2
        exit 1
    fi
    DIGEST="$(printf '%s\\n' "$ENTRY" | cut -f1)"
    ANNOTATION="$(printf '%s\\n' "$ENTRY" | cut -f2- -s)"

    if [ "$KIND" = "dir" ]; then
        if [ -n "$INSTANCE" ]; then
            "$TOOL" read --tree --server="$CLUSTER_URL" --instance="$INSTANCE" --auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE" --output="$LOCAL_PATH" "$DIGEST"
        else
            "$TOOL" read --tree --server="$CLUSTER_URL" --auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE" --output="$LOCAL_PATH" "$DIGEST"
        fi
    else
        case "$ANNOTATION" in
            *"# symlink"*)
                mkdir -p "$(dirname "$LOCAL_PATH")"
                ln -sfn "$DIGEST" "$LOCAL_PATH"
                ;;
            *)
                if [ -n "$INSTANCE" ]; then
                    "$TOOL" read --server="$CLUSTER_URL" --instance="$INSTANCE" --auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE" --output="$LOCAL_PATH" "$DIGEST"
                else
                    "$TOOL" read --server="$CLUSTER_URL" --auth-method=jwt-v0 --auth-token-file="$TOKEN_FILE" --output="$LOCAL_PATH" "$DIGEST"
                fi
                ;;
        esac
    fi
done
"""

def _engflow_upload_inputs_impl(ctx):
    toolchain = ctx.toolchains[_TOOLCHAIN_TYPE].info
    manifest = ctx.actions.declare_file(ctx.label.name + ".input_digests.tsv")

    workspace_name = ctx.workspace_name or "_main"

    input_files = []
    args = ctx.actions.args()
    args.add(toolchain.tool.path)
    args.add(_resolve_cluster_url(ctx))
    args.add(ctx.attr.instance)
    args.add(manifest.path)

    seen_action_paths = {}

    def _add_pair(f):
        action_path = _runfiles_path(f.short_path, workspace_name)
        if action_path in seen_action_paths:
            return
        seen_action_paths[action_path] = True
        input_files.append(f)

        # Inside Bazel's sandbox every input is a symlink, so pass the
        # true entry kind explicitly: dereference sandbox symlinks for
        # regular files/directories, and preserve real symlinks.
        if f.is_symlink:
            kind = "symlink"
        elif f.is_directory:
            kind = "dir"
        else:
            kind = "file"
        args.add(kind)
        args.add(f.path)
        args.add(action_path)

    tool_exec_path = None
    exec_props = {}
    if ctx.attr.tool:
        tool_exec = ctx.executable.tool
        tool_exec_path = _runfiles_path(tool_exec.short_path, workspace_name)
        _add_pair(tool_exec)
        for f in ctx.attr.tool[DefaultInfo].default_runfiles.files.to_list():
            _add_pair(f)
        if ExecPropertiesInfo in ctx.attr.tool:
            exec_props = ctx.attr.tool[ExecPropertiesInfo].properties

    for src in ctx.attr.srcs:
        for f in src[DefaultInfo].files.to_list():
            _add_pair(f)
        if DefaultInfo in src and src[DefaultInfo].default_runfiles:
            for f in src[DefaultInfo].default_runfiles.files.to_list():
                _add_pair(f)

    ctx.actions.run_shell(
        inputs = depset(input_files, transitive = [toolchain.tool_files]),
        outputs = [manifest],
        command = _UPLOAD_SCRIPT,
        arguments = [args],
        mnemonic = "EngflowUploadInputs",
        progress_message = "Uploading inputs to CAS for %{label}",
    )

    providers = [
        DefaultInfo(files = depset([manifest])),
        CasInputDigestsInfo(
            manifest = manifest,
            tool_executable_path = tool_exec_path,
            input_files = depset(input_files),
        ),
    ]
    if exec_props:
        providers.append(ExecPropertiesInfo(properties = exec_props))
    return providers

engflow_upload_inputs = rule(
    implementation = _engflow_upload_inputs_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            doc = "Input targets (files, directories, runnables) to upload into CAS.",
        ),
        "tool": attr.label(
            executable = True,
            cfg = "exec",
            aspects = [exec_properties_aspect],
            doc = "Optional runnable target whose executable and runfiles are also uploaded.",
        ),
        "cluster_url": attr.string(
            default = "",
            doc = "Optional EngFlow cluster URL override (defaults to --remote_executor).",
        ),
        "instance": attr.string(
            default = "",
            doc = "Optional REAPI instance_name.",
        ),
        "_cluster_url": attr.label(
            default = Label("//remote_engflow_secure_action:cluster_url"),
        ),
    },
    toolchains = [_TOOLCHAIN_TYPE],
    doc = "Uploads input files and directories into CAS remotely using ENGFLOW_RPC_CREDENTIALS.",
)

def _engflow_run_with_user_secrets_impl(ctx):
    toolchain = ctx.toolchains[_TOOLCHAIN_TYPE].info
    input_info = ctx.attr.input_digests[CasInputDigestsInfo]
    output_manifest = ctx.actions.declare_file(ctx.label.name + ".output_digests.tsv")

    if not ctx.attr.outs and not ctx.attr.out_dirs:
        fail("At least one of 'outs' or 'out_dirs' must be non-empty.")

    # Merge platform-level properties (from the current exec platform, picked
    # up via the hidden `_exec_platform` attr + configured_exec_platform_transition)
    # with tool-attr-level ones (from exec_properties_aspect on the tool rule).
    # Tool-attr-level wins on conflict so a tool can override platform defaults.
    #
    # Bazel resolves an attr.label under a Starlark transition to a *list* of
    # Targets (one per output configuration), even for 1-to-1 transitions, so
    # take the first entry.
    exec_props = {}
    plat_attr = ctx.attr._exec_platform
    plat = plat_attr[0] if type(plat_attr) == "list" and plat_attr else plat_attr
    if plat and ExecPropertiesInfo in plat:
        exec_props.update(plat[ExecPropertiesInfo].properties)
    if ExecPropertiesInfo in ctx.attr.tool:
        for k, v in ctx.attr.tool[ExecPropertiesInfo].properties.items():
            exec_props[k] = v

    if "engflow:secrets" in exec_props and ctx.attr.user_secrets:
        fail(
            "Target %s has exec_properties['engflow:secrets']=%r which conflicts with user_secrets=%r; " % (
                ctx.attr.tool.label,
                exec_props["engflow:secrets"],
                ctx.attr.user_secrets,
            ) + "instance secrets and per-request user secrets are mutually exclusive.",
        )

    # Read build settings verbatim without expanding or adding them to inputs.
    user_secrets_store = ctx.attr._user_secrets_file[BuildSettingInfo].value
    auth_config_path = ctx.attr._auth_config_file[BuildSettingInfo].value
    credential_helper = ctx.attr._credential_helper[BuildSettingInfo].value

    if auth_config_path and credential_helper:
        fail(
            "%s: --//remote_engflow_secure_action:auth_config_file and " % ctx.label +
            "--//remote_engflow_secure_action:credential_helper are mutually exclusive.",
        )

    args = ctx.actions.args()
    args.add(toolchain.tool.path)
    args.add(_resolve_cluster_url(ctx))
    args.add(ctx.attr.instance)
    args.add(input_info.manifest.path)
    args.add(output_manifest.path)
    args.add(user_secrets_store)
    args.add(auth_config_path)
    args.add(ctx.attr.working_directory)
    args.add("1" if ctx.attr.do_not_cache else "0")
    args.add(credential_helper)

    for k in sorted(exec_props.keys()):
        args.add("--platform=%s=%s" % (k, exec_props[k]))

    for k in sorted(ctx.attr.env.keys()):
        args.add("--env=%s=%s" % (k, ctx.attr.env[k]))

    for secret_name in ctx.attr.user_secrets:
        args.add("--user-secret-name=%s" % secret_name)

    # The remote action's input root mirrors Bazel's runfiles tree, so outputs
    # are declared at `<workspace>/<package>/<name>` — the same path that
    # `$(rlocationpath :NAME)` resolves to — so a tool that writes to its
    # rlocationpath arg also leaves the file where the server (and this
    # ruleset's downloader) will look for it.
    workspace_name = ctx.workspace_name or "_main"
    pkg_short = (ctx.label.package + "/") if ctx.label.package else ""
    prefixed_outs = [
        _runfiles_path(pkg_short + p, workspace_name)
        for p in ctx.attr.outs
    ]
    prefixed_out_dirs = [
        _runfiles_path(pkg_short + p, workspace_name)
        for p in ctx.attr.out_dirs
    ]

    for out_path in prefixed_outs:
        args.add("--output-digest=%s" % out_path)

    for dir_path in prefixed_out_dirs:
        args.add("--output-digest=%s" % dir_path)

    args.add("--")

    # Prefix with "./" so the remote process wrapper's execvp() treats the
    # tool path as explicit rather than a PATH lookup. Tools whose action
    # path has no slash (root-package binaries, when runfiles-style paths
    # would otherwise collapse) would fail with execvp(name, ...): the
    # action input root is rarely on PATH.
    tool_exec_path = (
        input_info.tool_executable_path or
        _runfiles_path(ctx.executable.tool.short_path, workspace_name)
    )
    if not tool_exec_path.startswith("./") and not tool_exec_path.startswith("/"):
        tool_exec_path = "./" + tool_exec_path
    args.add(tool_exec_path)

    # Expand `$(rlocationpath :NAME)` / `$(rootpath :NAME)` for each NAME
    # declared in `outs` / `out_dirs`. Those labels are owned by the sibling
    # download target in the macro expansion, so we can't take them as a
    # `targets` list for `ctx.expand_location` (that would create an
    # engflow_run_with_user_secrets → engflow_download_outputs →
    # engflow_run_with_user_secrets cycle). We know the input-root layout
    # (see `_runfiles_path`), so we can resolve them ourselves from
    # `ctx.label.package` and `ctx.workspace_name` without going through the
    # sibling target.
    pkg_label = ("//" + ctx.label.package) if ctx.label.package else "//"
    out_subs = {}
    for name, rloc in list(zip(ctx.attr.outs, prefixed_outs)) + list(zip(ctx.attr.out_dirs, prefixed_out_dirs)):
        short = pkg_short + name
        for label_form in (":" + name, pkg_label + ":" + name):
            out_subs["$(rlocationpath %s)" % label_form] = rloc
            out_subs["$(rootpath %s)" % label_form] = short
            out_subs["$(location %s)" % label_form] = short

    # Remaining location-style refs (e.g. to the `tool` target) are expanded
    # by `bazel_lib`'s `expand_locations`, which wraps `ctx.expand_location`
    # and supports $(rlocationpath), $(rootpath) and $(execpath) against any
    # target passed in `targets`.
    expand_targets = [ctx.attr.tool]
    for a in ctx.attr.args:
        for pattern, value in out_subs.items():
            a = a.replace(pattern, value)
        a = expand_locations(ctx, a, targets = expand_targets)
        args.add(a)

    ctx.actions.run_shell(
        inputs = depset([input_info.manifest], transitive = [toolchain.tool_files]),
        outputs = [output_manifest],
        command = _RUN_SCRIPT,
        arguments = [args],
        mnemonic = "EngflowRunWithUserSecrets",
        progress_message = "Running %{label} remotely with user secrets",
        execution_requirements = {
            "no-remote-exec": "1",
            "no-sandbox": "1",
        },
    )

    return [
        DefaultInfo(files = depset([output_manifest])),
        CasOutputDigestsInfo(
            manifest = output_manifest,
            outs = prefixed_outs,
            out_dirs = prefixed_out_dirs,
        ),
    ]

engflow_run_with_user_secrets = rule(
    implementation = _engflow_run_with_user_secrets_impl,
    attrs = {
        "tool": attr.label(
            mandatory = True,
            executable = True,
            cfg = "exec",
            aspects = [exec_properties_aspect],
            doc = "Runnable target configured for the remote platform. exec_properties are extracted via aspect.",
        ),
        "input_digests": attr.label(
            mandatory = True,
            allow_single_file = True,
            providers = [CasInputDigestsInfo],
            doc = "Output of engflow_upload_inputs providing the CAS input digest manifest.",
        ),
        "cluster_url": attr.string(
            default = "",
            doc = "Optional EngFlow cluster URL override (defaults to --remote_executor).",
        ),
        "instance": attr.string(
            default = "",
            doc = "Optional REAPI instance_name.",
        ),
        "user_secrets": attr.string_list(
            mandatory = True,
            doc = "Names of user secrets from the local secrets store to expose in the remote action.",
        ),
        "_cluster_url": attr.label(
            default = Label("//remote_engflow_secure_action:cluster_url"),
        ),
        "args": attr.string_list(
            default = [],
            doc = "Arguments passed to the runnable target.",
        ),
        "env": attr.string_dict(
            default = {},
            doc = "Non-secret environment variables set on the remote action.",
        ),
        "outs": attr.string_list(
            default = [],
            doc = "Action-relative output file paths to declare and record digests for.",
        ),
        "out_dirs": attr.string_list(
            default = [],
            doc = "Action-relative output directory paths to declare and record tree digests for.",
        ),
        "working_directory": attr.string(
            default = "",
            doc = "Optional working directory relative to the remote action's input root.",
        ),
        "do_not_cache": attr.bool(
            default = False,
            doc = "Disable remote action caching (defaults to False).",
        ),
        "_exec_platform": attr.label(
            default = Label("//remote_engflow_secure_action:configured_exec_platform"),
            providers = [[platform_common.PlatformInfo]],
            aspects = [platform_info_aspect],
            cfg = configured_exec_platform_transition,
            doc = "Hidden dep that resolves to the current exec platform via a transition over --platforms / --extra_execution_platforms. platform_info_aspect reads PlatformInfo.exec_properties off it.",
        ),
        "_user_secrets_file": attr.label(
            default = Label("//remote_engflow_secure_action:user_secrets_file"),
        ),
        "_auth_config_file": attr.label(
            default = Label("//remote_engflow_secure_action:auth_config_file"),
        ),
        "_credential_helper": attr.label(
            default = Label("//remote_engflow_secure_action:credential_helper"),
        ),
    },
    toolchains = [_TOOLCHAIN_TYPE],
    doc = "Locally dispatches a remote action with user secrets and records output digests without downloading outputs.",
)

def _engflow_download_outputs_impl(ctx):
    toolchain = ctx.toolchains[_TOOLCHAIN_TYPE].info
    digest_info = ctx.attr.output_digests[CasOutputDigestsInfo]

    workspace_name = ctx.workspace_name or "_main"

    out_files = []
    out_file_map = {}
    out_dir_map = {}
    all_paths = []

    args = ctx.actions.args()
    args.add(toolchain.tool.path)
    args.add(_resolve_cluster_url(ctx))
    args.add(ctx.attr.instance)
    args.add(digest_info.manifest.path)

    for out_file in ctx.outputs.outs:
        action_path = _runfiles_path(out_file.short_path, workspace_name)
        out_files.append(out_file)
        out_file_map[action_path] = out_file
        all_paths.append(action_path)
        args.add("file")
        args.add(action_path)
        args.add(out_file.path)

    for dir_name in ctx.attr.out_dir_names:
        out_dir = ctx.actions.declare_directory(dir_name)
        action_path = _runfiles_path(out_dir.short_path, workspace_name)
        out_files.append(out_dir)
        out_dir_map[action_path] = out_dir
        all_paths.append(action_path)
        args.add("dir")
        args.add(action_path)
        args.add(out_dir.path)

    ctx.actions.run_shell(
        inputs = depset([digest_info.manifest], transitive = [toolchain.tool_files]),
        outputs = out_files,
        command = _DOWNLOAD_SCRIPT,
        arguments = [args],
        mnemonic = "EngflowDownloadOutputs",
        progress_message = "Downloading remote outputs from CAS for %{label}",
    )

    files_depset = depset(out_files)
    return [
        DefaultInfo(files = files_depset),
        RemoteOutputsDirectoryInfo(
            files = files_depset,
            outs = out_file_map,
            out_dirs = out_dir_map,
            paths = all_paths,
        ),
    ]

engflow_download_outputs = rule(
    implementation = _engflow_download_outputs_impl,
    attrs = {
        "output_digests": attr.label(
            mandatory = True,
            allow_single_file = True,
            providers = [CasOutputDigestsInfo],
            doc = "Output of engflow_run_with_user_secrets providing output CAS digests.",
        ),
        "outs": attr.output_list(
            doc = "Output files to download from CAS.",
        ),
        "out_dir_names": attr.string_list(
            default = [],
            doc = "Output directory names (declared as tree artifacts) to download from CAS.",
        ),
        "cluster_url": attr.string(
            default = "",
            doc = "Optional EngFlow cluster URL override (defaults to --remote_executor).",
        ),
        "instance": attr.string(
            default = "",
            doc = "Optional REAPI instance_name.",
        ),
        "_cluster_url": attr.label(
            default = Label("//remote_engflow_secure_action:cluster_url"),
        ),
    },
    toolchains = [_TOOLCHAIN_TYPE],
    doc = "Downloads remote action outputs from CAS using ENGFLOW_RPC_CREDENTIALS and exposes them via RemoteOutputsDirectoryInfo.",
)
