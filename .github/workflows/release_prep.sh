#!/usr/bin/env bash
#
# Release prep for rules_remote_engflow_secure_action.
#
# Called by the reusable release workflow with the tag (e.g. "v0.1.0") as $1.
# Emits:
#   - rules_remote_engflow_secure_action-<version>.tar.gz   (the module source archive)
#   - rules_remote_engflow_secure_action-<version>.docs.tar.gz (generated API docs)
#   - remote_engflow_secure_action-<tag>-<platform>[.exe]   (one per supported platform)
# And prints the release notes body to stdout.
#
# The source archive has its `remote_engflow_secure_action/private/versions.bzl`
# patched before archiving so the ruleset's download path points at this tag
# and verifies the shipped binaries' integrities.

set -o errexit -o nounset -o pipefail

TAG=$1
VERSION=${TAG:1}                              # strip leading "v"
MODULE_NAME="rules_remote_engflow_secure_action"
PREFIX="${MODULE_NAME}-${VERSION}"
ARCHIVE="${MODULE_NAME}-${TAG}.tar.gz"

# ---- 1. Build the Go tool binaries for every supported platform ------------
# One go_cross_binary per platform is declared in
# //cmd/remote_engflow_secure_action/BUILD.bazel.
PLATFORMS=(
    "linux_amd64"
    "linux_arm64"
    "darwin_amd64"
    "darwin_arm64"
    "windows_amd64"
    "windows_arm64"
)

bazel build \
    "//cmd/remote_engflow_secure_action:release_binaries"

BAZEL_BIN="$(bazel info bazel-bin)"
mkdir -p release-assets
for p in "${PLATFORMS[@]}"; do
    case "$p" in
        windows_*) ext=".exe" ;;
        *)         ext="" ;;
    esac
    asset="release-assets/remote_engflow_secure_action-${TAG}-${p}${ext}"
    cp "${BAZEL_BIN}/cmd/remote_engflow_secure_action/remote_engflow_secure_action_${p}${ext}" "$asset"
    chmod +x "$asset"
done

# ---- 2. Pin version + integrities into versions.bzl ------------------------
# The committed versions.bzl keeps placeholders so developer checkouts don't
# accidentally depend on stale download URLs (see that file's docstring).
VERSIONS_BZL="remote_engflow_secure_action/private/versions.bzl"

python3 - "$VERSIONS_BZL" "$VERSION" "${PLATFORMS[@]}" <<'PY'
import base64, hashlib, re, sys
versions_bzl, version, *platforms = sys.argv[1:]

def integrity(path):
    digest = hashlib.sha256(open(path, "rb").read()).digest()
    return "sha256-" + base64.b64encode(digest).decode()

entries = {}
for p in platforms:
    ext = ".exe" if p.startswith("windows_") else ""
    entries[p] = integrity(f"release-assets/remote_engflow_secure_action-v{version}-{p}{ext}")

text = open(versions_bzl).read()
text = re.sub(r'TOOL_VERSION\s*=\s*"[^"]*"', f'TOOL_VERSION = "{version}"', text, count=1)
text = re.sub(
    r"TOOL_INTEGRITY\s*=\s*\{[^}]*\}",
    "TOOL_INTEGRITY = {\n" + "".join(
        f'    "{p}": "{i}",\n' for p, i in entries.items()
    ) + "}",
    text,
    count=1,
)
open(versions_bzl, "w").write(text)
PY

# ---- 3. Build the source archive from the (patched) tree -------------------
# Build a scratch index that is identical to the tagged tree except for the
# patched versions.bzl, then `git archive` that tree. This never mutates the
# working tree or the real index, so re-runs are idempotent.
# NB: 'git archive' attributes are in /.gitattributes.
TREE_INDEX="$(mktemp)"
GIT_INDEX_FILE="$TREE_INDEX" git read-tree "$TAG"
BLOB=$(git hash-object -w "$VERSIONS_BZL")
GIT_INDEX_FILE="$TREE_INDEX" git update-index \
    --add --cacheinfo "100644,${BLOB},${VERSIONS_BZL}"
TREE=$(GIT_INDEX_FILE="$TREE_INDEX" git write-tree)
git archive --format=tar --prefix="${PREFIX}/" "$TREE" | gzip > "$ARCHIVE"
SHA=$(shasum -a 256 "$ARCHIVE" | awk '{print $1}')

# ---- 4. Generated API docs tarball -----------------------------------------
docs="$(mktemp -d)"
targets="$(mktemp)"
bazel --output_base="$docs" query --output=label --output_file="$targets" \
    'kind("starlark_doc_extract rule", //...)'
bazel --output_base="$docs" build --target_pattern_file="$targets"
tar --create --auto-compress \
    --directory "$(bazel --output_base="$docs" info bazel-bin)" \
    --file "$GITHUB_WORKSPACE/${ARCHIVE%.tar.gz}.docs.tar.gz" .

# ---- 5. Release notes ------------------------------------------------------
cat <<EOF
## Bzlmod

Add to your \`MODULE.bazel\` file:

\`\`\`starlark
bazel_dep(name = "${MODULE_NAME}", version = "${VERSION}")
\`\`\`

## Prebuilt tool binaries

This release ships \`remote_engflow_secure_action\` v${VERSION} for:

$(for p in "${PLATFORMS[@]}"; do echo "- \`${p}\`"; done)

The ruleset's toolchain downloads the binary matching the exec platform and
verifies its sha256 integrity (pinned at build time in
\`remote_engflow_secure_action/private/versions.bzl\`).
EOF
