"""Tool version and per-platform integrities.

This file is patched at release time by `.github/workflows/release_prep.sh`
with the real `TOOL_VERSION` (the release tag) and populated `TOOL_INTEGRITY`
entries (one `sha256-<base64>` per supported exec platform).

A development checkout keeps the placeholder values below; dev builds don't
hit the download path because they build the tool from source via
`//cmd/remote_engflow_secure_action` and `rules_go`.
"""

# Replaced at release time with the tag, e.g. "0.1.0".
TOOL_VERSION = "0.0.0-dev"

# Per-platform integrity (subresource integrity string, "sha256-<base64>").
# Replaced at release time by the release_prep.sh script.
TOOL_INTEGRITY = {
    "linux_amd64": "",
    "linux_arm64": "",
    "darwin_amd64": "",
    "darwin_arm64": "",
    "windows_amd64": "",
    "windows_arm64": "",
}
