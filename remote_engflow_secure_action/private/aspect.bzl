"""Aspects that surface exec_properties to the engflow rules.

- `exec_properties_aspect` runs on a runnable target (the user's `tool`) and
  collects `exec_properties` from the rule's attrs (following aliases).
- `platform_info_aspect` runs on the hidden `_exec_platform` dep (resolved
  via `configured_exec_platform_transition`) and reads `PlatformInfo.exec_properties`
  off the current exec platform target, where Bazel keeps platform-wide
  settings like `container-image`.

Both expose their output through the same `ExecPropertiesInfo` provider so
the rule impl can merge them uniformly.
"""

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

def _platform_info_aspect_impl(_target, ctx):
    # Bazel 9's Starlark surface on PlatformInfo doesn't expose
    # `exec_properties` as a field, so read the native platform() rule's
    # `exec_properties` attribute directly from the aspect's rule ctx.
    if ctx.rule.kind != "platform":
        return []
    own = getattr(ctx.rule.attr, "exec_properties", None)
    if not own:
        return []
    return [ExecPropertiesInfo(properties = dict(own))]

platform_info_aspect = aspect(
    implementation = _platform_info_aspect_impl,
    doc = """\
Extracts `exec_properties` from a `platform()` target via `PlatformInfo`
and re-exposes them via `ExecPropertiesInfo` for uniform consumption.
""",
)
