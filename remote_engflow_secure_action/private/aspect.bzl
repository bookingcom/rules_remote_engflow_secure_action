"""Aspect that extracts exec_properties from a runnable target."""

load(":providers.bzl", "ExecPropertiesInfo")

def _exec_properties_aspect_impl(_target, ctx):
    merged = {}

    # Follow alias targets so exec_properties declared on the underlying
    # binary rule are preserved when callers pass an alias().
    if hasattr(ctx.rule.attr, "actual") and ctx.rule.attr.actual:
        actual = ctx.rule.attr.actual
        if type(actual) == "Target" and ExecPropertiesInfo in actual:
            merged.update(actual[ExecPropertiesInfo].properties)

    own = getattr(ctx.rule.attr, "exec_properties", None)
    if own:
        merged.update(own)

    return [ExecPropertiesInfo(properties = merged)]

exec_properties_aspect = aspect(
    implementation = _exec_properties_aspect_impl,
    attr_aspects = ["actual"],
    doc = """\
Extracts `exec_properties` from a runnable target (following `alias` targets)
and exposes them via `ExecPropertiesInfo`.
""",
)
