"""Unit tests for starlark helpers.

See https://bazel.build/rules/testing#testing-starlark-utilities.
"""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("//remote_engflow_secure_action/private:platforms.bzl", "TOOLCHAIN_PLATFORMS")
load("//remote_engflow_secure_action/private:versions.bzl", "TOOL_INTEGRITY")

def _integrity_covers_every_platform_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(
        env,
        sorted(TOOLCHAIN_PLATFORMS.keys()),
        sorted(TOOL_INTEGRITY.keys()),
        "TOOL_INTEGRITY must have one entry per TOOLCHAIN_PLATFORMS platform",
    )
    return unittest.end(env)

_integrity_covers_every_platform_test = unittest.make(_integrity_covers_every_platform_impl)

def versions_test_suite(name):
    unittest.suite(name, _integrity_covers_every_platform_test)
