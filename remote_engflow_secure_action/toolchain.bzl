"""Toolchain rule wrapping a single prebuilt tool binary."""

RemoteEngflowSecureActionInfo = provider(
    doc = "Information about how to invoke the prebuilt remote_engflow_secure_action tool.",
    fields = {
        "tool": "File handle for the tool executable.",
        "tool_files": "depset of files needed to run the tool.",
    },
)

def _impl(ctx):
    tool = ctx.file.tool
    tool_files = depset([tool])
    return [
        DefaultInfo(
            files = tool_files,
            runfiles = ctx.runfiles(files = [tool]),
        ),
        platform_common.ToolchainInfo(
            info = RemoteEngflowSecureActionInfo(
                tool = tool,
                tool_files = tool_files,
            ),
        ),
        platform_common.TemplateVariableInfo({
            "REMOTE_ENGFLOW_SECURE_ACTION_BIN": tool.path,
        }),
    ]

remote_engflow_secure_action_toolchain = rule(
    implementation = _impl,
    attrs = {
        "tool": attr.label(
            mandatory = True,
            allow_single_file = True,
            executable = True,
            cfg = "exec",
            doc = "The prebuilt tool executable for this platform.",
        ),
    },
    doc = """\
Defines a remote_engflow_secure_action toolchain backed by a single prebuilt
binary.

See https://docs.bazel.build/versions/main/toolchains.html#defining-toolchains.
""",
)
