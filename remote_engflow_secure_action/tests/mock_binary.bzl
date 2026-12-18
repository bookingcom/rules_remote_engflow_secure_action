"""Minimal executable rule used in Starlark analysis tests without rules_shell."""

def _mock_binary_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = out, target_file = ctx.file.src, is_executable = True)
    return [DefaultInfo(executable = out, files = depset([out]))]

mock_binary = rule(
    implementation = _mock_binary_impl,
    executable = True,
    attrs = {
        "src": attr.label(
            mandatory = True,
            allow_single_file = True,
        ),
    },
)

def _mock_symlink_impl(ctx):
    link = ctx.actions.declare_symlink(ctx.label.name)
    ctx.actions.symlink(output = link, target_path = ctx.attr.target_path)
    return [DefaultInfo(files = depset([link]))]

mock_symlink = rule(
    implementation = _mock_symlink_impl,
    attrs = {
        "target_path": attr.string(
            mandatory = True,
        ),
    },
)
