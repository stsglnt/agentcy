#!/bin/sh
# Install the native Antigravity plugin bundle for agentcy.
# `make agy-plugin` runs this.
#
# Usage: install-agy-plugin.sh REPO_ROOT BRIDGE VERSION DEST
#   REPO_ROOT  the absolute path of the agentcy checkout
#   BRIDGE     the absolute path of bin/agentcy
#   VERSION    the semantic version string (e.g. 0.9.0)
#   DEST       the target plugin directory (e.g. ~/.gemini/config/plugins/agentcy)
set -eu

fail() {
    echo "$1" >&2
    exit 1
}

if [ "$#" -ne 4 ]; then
    fail "Usage: install-agy-plugin.sh REPO_ROOT BRIDGE VERSION DEST"
fi

repo_root="$1"
bridge="$2"
version="$3"
dest="$4"
newline='
'

# Validate paths before interpolating into JSON or passing to file operations.
check_path() {
    case "$1" in
        /*) ;;
        *) fail "Not an absolute path: $1" ;;
    esac
    case "$1" in
        *'"'* | *'\'* | *"$newline"*)
            fail "Path contains characters unsupported in plugin config: $1" ;;
    esac
}

check_path "$repo_root"
check_path "$bridge"
check_path "$dest"

case "$dest" in
    "/" | "$HOME" | "$HOME/")
        fail "Refusing to overwrite unsafe destination: $dest" ;;
esac

if [ ! -x "$bridge" ]; then
    fail "Bridge binary is not executable: $bridge"
fi

case "$version" in
    "" | *[!0-9A-Za-z._+-]*)
        fail "Invalid version string: $version" ;;
esac

template_dir="$repo_root/packaging/agy-plugin"
icon_src="$repo_root/packaging/icon.svg"
if [ ! -d "$template_dir" ]; then
    fail "Missing plugin template directory: $template_dir"
fi
if [ ! -f "$icon_src" ]; then
    fail "Missing icon file: $icon_src"
fi

# Substitute a placeholder token safely without sed delimiter or '&' collisions.
render_template() {
    src="$1"
    out="$2"
    placeholder="$3"
    value="$4"
    awk -v key="$placeholder" -v val="$value" '
        {
            while ((idx = index($0, key)) > 0) {
                $0 = substr($0, 1, idx - 1) val substr($0, idx + length(key))
            }
            print
        }
    ' "$src" > "$out"
}

dest_parent="$(dirname "$dest")"
mkdir -p "$dest_parent"
stage="$(mktemp -d "$dest_parent/.agentcy-agy-plugin.XXXXXX")"
trap 'rm -rf "$stage"' EXIT

mkdir -p "$stage/assets" "$stage/rules" "$stage/skills"

render_template "$template_dir/plugin.json" "$stage/plugin.json" "@VERSION@" "$version"
render_template "$template_dir/mcp_config.json" "$stage/mcp_config.json" "@BRIDGE@" "$bridge"
cp "$template_dir/README.md" "$stage/README.md"
cp "$template_dir/rules/AGENTS.md" "$stage/rules/AGENTS.md"
cp "$icon_src" "$stage/assets/logo.svg"

for skill in lead-conversation join-conversation kickoff-team; do
    src_skill="$repo_root/internal/shim/skills/$skill/SKILL.md"
    if [ ! -f "$src_skill" ]; then
        fail "Missing bridge skill: $src_skill"
    fi
    mkdir -p "$stage/skills/$skill"
    cp "$src_skill" "$stage/skills/$skill/SKILL.md"
done

brief_skill="$repo_root/.agents/skills/new-chat-brief/SKILL.md"
if [ -f "$brief_skill" ]; then
    mkdir -p "$stage/skills/new-chat-brief"
    cp "$brief_skill" "$stage/skills/new-chat-brief/SKILL.md"
fi

rm -rf "$dest"
mv "$stage" "$dest"
trap - EXIT

echo "Installed Antigravity plugin to $dest"
