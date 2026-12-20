"""Transition that captures the configured exec platform.

Rule impls can't read `PlatformInfo` of the current exec platform directly,
so we fish the platform label out of `--platforms` / `--extra_execution_platforms`
and bind it to the `//remote_engflow_secure_action:configured_exec_platform`
label flag. A hidden rule attr (`_exec_platform`) then depends on that flag
under this transition, so after the transition the attr resolves to the
user-configured platform target. From there, `platform_info_aspect`
(see aspect.bzl) pulls out `PlatformInfo.exec_properties`.
"""

_LABEL_FLAG = "//remote_engflow_secure_action:configured_exec_platform"

def _canonicalize(entry):
    # Bazel hands `settings["//command_line_option:platforms"]` to the
    # transition as a user-typed string in a command-line context, but as a
    # Label in an analysistest `config_settings` context. In the string case,
    # writing the value back into a label_flag that lives in this ruleset's
    # repo would make Bazel re-resolve `//:rbe` against the ruleset (wrong
    # module); command-line labels are always main-workspace-relative, so
    # force the `@@` prefix. Labels are already canonical.
    if type(entry) == "Label":
        return entry
    if entry.startswith("//"):
        # buildifier: disable=canonical-repository
        return "@@" + entry
    return entry

def _configured_exec_platform_transition_impl(settings, _attr):
    extra = settings["//command_line_option:extra_execution_platforms"]
    platforms = settings["//command_line_option:platforms"]

    # Prefer --extra_execution_platforms[0] (that's what toolchain resolution
    # tries first for exec platforms). Fall back to --platforms[0] when the
    # caller ran everything on a single platform, which is the common
    # single-arch dev setup here.
    if extra:
        resolved = _canonicalize(extra[0])
    elif platforms:
        resolved = _canonicalize(platforms[0])
    else:
        resolved = "@platforms//host"
    return {_LABEL_FLAG: resolved}

configured_exec_platform_transition = transition(
    implementation = _configured_exec_platform_transition_impl,
    inputs = [
        "//command_line_option:platforms",
        "//command_line_option:extra_execution_platforms",
    ],
    outputs = [_LABEL_FLAG],
)
