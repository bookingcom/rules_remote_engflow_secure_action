"""Toolchain platform definitions for the prebuilt tool."""

# Supported exec platforms for the prebuilt remote_engflow_secure_action binary.
# The key is the Bazel-friendly identifier used in repository names and in the
# release asset filename (`remote_engflow_secure_action-<version>-<platform>`).
TOOLCHAIN_PLATFORMS = {
    "linux_amd64": struct(
        compatible_with = [
            "@platforms//os:linux",
            "@platforms//cpu:x86_64",
        ],
    ),
    "linux_arm64": struct(
        compatible_with = [
            "@platforms//os:linux",
            "@platforms//cpu:aarch64",
        ],
    ),
    "darwin_arm64": struct(
        compatible_with = [
            "@platforms//os:osx",
            "@platforms//cpu:aarch64",
        ],
    ),
}
