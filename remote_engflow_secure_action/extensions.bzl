"""Module extension that materializes the prebuilt-tool toolchains.

This extension takes no inputs: the tool version is baked into the ruleset
(see `//remote_engflow_secure_action/private:versions.bzl`) and each release
pins a single version. Users only call `use_extension` + `use_repo`, then
`register_toolchains(\"@remote_engflow_secure_action_toolchains//:all\")`.
"""

load("//remote_engflow_secure_action/private:platforms.bzl", "TOOLCHAIN_PLATFORMS")
load("//remote_engflow_secure_action/private:tool_repo.bzl", "tool_repo")
load("//remote_engflow_secure_action/private:toolchains_repo.bzl", "toolchains_repo")

_TOOLCHAINS_REPO = "remote_engflow_secure_action_toolchains"

def _extension_impl(_module_ctx):
    for platform in TOOLCHAIN_PLATFORMS.keys():
        tool_repo(
            name = "{}_{}".format(_TOOLCHAINS_REPO, platform),
            platform = platform,
        )
    toolchains_repo(
        name = _TOOLCHAINS_REPO,
        user_repository_name = _TOOLCHAINS_REPO,
    )

remote_engflow_secure_action = module_extension(
    implementation = _extension_impl,
    doc = """\
Materializes per-platform download repositories for the prebuilt
remote_engflow_secure_action tool, plus an aggregator repository that exposes
one `toolchain()` per supported exec platform.
""",
    # Pure function of the ruleset's own pinned versions; nothing to track per
    # module.
    os_dependent = False,
    arch_dependent = False,
)
