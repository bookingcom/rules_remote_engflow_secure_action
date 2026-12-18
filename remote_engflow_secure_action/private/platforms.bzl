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
        exe_ext = "",
    ),
    "linux_arm64": struct(
        compatible_with = [
            "@platforms//os:linux",
            "@platforms//cpu:aarch64",
        ],
        exe_ext = "",
    ),
    "darwin_amd64": struct(
        compatible_with = [
            "@platforms//os:osx",
            "@platforms//cpu:x86_64",
        ],
        exe_ext = "",
    ),
    "darwin_arm64": struct(
        compatible_with = [
            "@platforms//os:osx",
            "@platforms//cpu:aarch64",
        ],
        exe_ext = "",
    ),
    "windows_amd64": struct(
        compatible_with = [
            "@platforms//os:windows",
            "@platforms//cpu:x86_64",
        ],
        exe_ext = ".exe",
    ),
    "windows_arm64": struct(
        compatible_with = [
            "@platforms//os:windows",
            "@platforms//cpu:aarch64",
        ],
        exe_ext = ".exe",
    ),
}
