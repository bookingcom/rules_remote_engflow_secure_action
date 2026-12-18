"""Repository rule that downloads one prebuilt tool binary for a given platform."""

load(":platforms.bzl", "TOOLCHAIN_PLATFORMS")
load(":versions.bzl", "TOOL_INTEGRITY", "TOOL_VERSION")

_RELEASE_URL = "https://github.com/bookingcom/rules_remote_engflow_secure_action/releases/download/v{version}/remote_engflow_secure_action-v{version}-{platform}{ext}"

_BUILD = """\
load("@rules_remote_engflow_secure_action//remote_engflow_secure_action:toolchain.bzl", "remote_engflow_secure_action_toolchain")

remote_engflow_secure_action_toolchain(
    name = "toolchain",
    tool = "remote_engflow_secure_action{ext}",
    visibility = ["//visibility:public"],
)
"""

def _tool_repo_impl(rctx):
    platform = rctx.attr.platform
    meta = TOOLCHAIN_PLATFORMS[platform]
    integrity = TOOL_INTEGRITY.get(platform, "")
    if not integrity:
        fail(
            "No integrity pinned for platform {!r}. ".format(platform) +
            "This is expected only when consuming the ruleset from a source checkout " +
            "that has not been through the release flow; build the tool from source via " +
            "//cmd/remote_engflow_secure_action instead, or install a tagged release.",
        )
    url = _RELEASE_URL.format(
        version = TOOL_VERSION,
        platform = platform,
        ext = meta.exe_ext,
    )
    rctx.download(
        url = url,
        output = "remote_engflow_secure_action" + meta.exe_ext,
        executable = True,
        integrity = integrity,
    )
    rctx.file("BUILD.bazel", _BUILD.format(ext = meta.exe_ext))
    return rctx.repo_metadata(reproducible = True)

tool_repo = repository_rule(
    implementation = _tool_repo_impl,
    doc = "Downloads a single prebuilt remote_engflow_secure_action binary for one platform.",
    attrs = {
        "platform": attr.string(
            mandatory = True,
            values = TOOLCHAIN_PLATFORMS.keys(),
            doc = "One of the TOOLCHAIN_PLATFORMS keys.",
        ),
    },
)
