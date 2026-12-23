"""Public API for rules_remote_engflow_secure_action."""

load("//remote_engflow_secure_action/private:aspect.bzl", _exec_properties_aspect = "exec_properties_aspect")
load(
    "//remote_engflow_secure_action/private:providers.bzl",
    _CasInputDigestsInfo = "CasInputDigestsInfo",
    _CasOutputDigestsInfo = "CasOutputDigestsInfo",
    _ExecPropertiesInfo = "ExecPropertiesInfo",
    _RemoteOutputsDirectoryInfo = "RemoteOutputsDirectoryInfo",
)
load(
    "//remote_engflow_secure_action/private:rules.bzl",
    _engflow_download_outputs = "engflow_download_outputs",
    _engflow_run_with_user_secrets = "engflow_run_with_user_secrets",
    _engflow_upload_inputs = "engflow_upload_inputs",
)

exec_properties_aspect = _exec_properties_aspect

ExecPropertiesInfo = _ExecPropertiesInfo
CasInputDigestsInfo = _CasInputDigestsInfo
CasOutputDigestsInfo = _CasOutputDigestsInfo
RemoteOutputsDirectoryInfo = _RemoteOutputsDirectoryInfo

engflow_upload_inputs = _engflow_upload_inputs
engflow_run_with_user_secrets = _engflow_run_with_user_secrets
engflow_download_outputs = _engflow_download_outputs

def remote_engflow_secure_action(
        name,
        tool,
        user_secrets,
        srcs = [],
        outs = [],
        out_dirs = [],
        args = [],
        env = {},
        instance = "",
        instance_secret = "ENGFLOW_RPC_CREDENTIALS",
        working_directory = "",
        do_not_cache = False,
        concurrency = -1,
        batch_threshold_bytes = -1,
        batch_max_bytes = -1,
        batch_max_count = -1,
        visibility = None,
        tags = None,
        **kwargs):
    """Runs a runnable target remotely on EngFlow with per-request user secrets.

    Expands into a chain of three rules:

    1. `<name>_upload_inputs` (`engflow_upload_inputs`): runs remotely with
       `ENGFLOW_RPC_CREDENTIALS` enabled, uploads `srcs` and `tool` (with its
       runfiles) to CAS, and emits an input digest manifest.
    2. `<name>_run` (`engflow_run_with_user_secrets`): runs locally
       (`no-remote-exec`, `no-sandbox`), extracts `exec_properties` from `tool`
       via `exec_properties_aspect`, reads the local user-secrets store (from
       `--//remote_engflow_secure_action:user_secrets_file`, shell-expanded
       inside the action) and auth config (from
       `--//remote_engflow_secure_action:auth_config_file`), schedules the
       remote action without downloading outputs, and emits an output digest
       manifest.
    3. `<name>` (`engflow_download_outputs`): runs remotely with
       `ENGFLOW_RPC_CREDENTIALS` enabled, downloads declared `outs` and
       `out_dirs` from CAS, and exposes them via `DefaultInfo` and
       `RemoteOutputsDirectoryInfo`.

    Args:
        name: Name of the public target (step 3 of the chain).
        tool: Label of the runnable target to execute remotely (similar to
            `bazel_lib`'s `run_binary`).
        user_secrets: List of secret names from the local JSON secrets store to
            expose as environment variables in the remote action.
        srcs: Optional list of input labels (files, directories, runnables) to
            make available to the remote action.
        outs: Optional list of output file paths produced by `tool`.
        out_dirs: Optional list of output directory paths produced by `tool`.
        args: Optional list of arguments passed to `tool`.
        env: Optional dict of non-secret environment variables for `tool`.
        instance: Optional REAPI `instance_name`.
        instance_secret: EngFlow on-demand/instance secret name for steps 1 & 3.
            Defaults to `"ENGFLOW_RPC_CREDENTIALS"`.
        working_directory: Optional working directory inside the remote exec root.
        do_not_cache: Whether to disable remote action caching (default `False`).
        concurrency: Maximum concurrent CAS upload/download operations (`-1`
            inherits `--//remote_engflow_secure_action:default_concurrency`, default `32`).
        batch_threshold_bytes: Blobs smaller than this size use `BatchReadBlobs` /
            `BatchUpdateBlobs` instead of ByteStream (`0` disables batching; `-1`
            inherits `--//remote_engflow_secure_action:default_batch_threshold_bytes`, default `65536`).
        batch_max_bytes: Maximum total payload bytes per batch RPC (`0` queries
            server capabilities and falls back to 4 MiB; `-1` inherits
            `--//remote_engflow_secure_action:default_batch_max_bytes`, default `0`).
        batch_max_count: Maximum number of blobs per batch RPC (`-1` inherits
            `--//remote_engflow_secure_action:default_batch_max_count`, default `256`).
        visibility: Standard Bazel visibility applied to the public target.
        tags: Standard Bazel tags applied to all three targets.
        **kwargs: Forwarded to the public target (`engflow_download_outputs`).
    """
    if not outs and not out_dirs:
        fail("remote_engflow_secure_action(%r): at least one of 'outs' or 'out_dirs' must be non-empty" % name)

    upload_name = name + "_upload_inputs"
    run_name = name + "_run"
    remote_exec_props = {"dockerNetwork": "standard"}
    if instance_secret:
        remote_exec_props["engflow:secrets"] = instance_secret

    engflow_upload_inputs(
        name = upload_name,
        srcs = srcs,
        tool = tool,
        instance = instance,
        concurrency = concurrency,
        batch_threshold_bytes = batch_threshold_bytes,
        batch_max_bytes = batch_max_bytes,
        batch_max_count = batch_max_count,
        exec_properties = remote_exec_props,
        tags = tags,
        visibility = ["//visibility:private"],
    )

    engflow_run_with_user_secrets(
        name = run_name,
        tool = tool,
        input_digests = ":" + upload_name,
        instance = instance,
        user_secrets = user_secrets,
        args = args,
        env = env,
        outs = outs,
        out_dirs = out_dirs,
        working_directory = working_directory,
        do_not_cache = do_not_cache,
        concurrency = concurrency,
        batch_threshold_bytes = batch_threshold_bytes,
        batch_max_bytes = batch_max_bytes,
        batch_max_count = batch_max_count,
        tags = tags,
        visibility = ["//visibility:private"],
    )

    engflow_download_outputs(
        name = name,
        output_digests = ":" + run_name,
        outs = outs,
        out_dir_names = out_dirs,
        instance = instance,
        concurrency = concurrency,
        batch_threshold_bytes = batch_threshold_bytes,
        batch_max_bytes = batch_max_bytes,
        batch_max_count = batch_max_count,
        exec_properties = remote_exec_props,
        tags = tags,
        visibility = visibility,
        **kwargs
    )
