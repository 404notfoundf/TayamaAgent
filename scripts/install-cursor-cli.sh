#!/usr/bin/env bash
set -euo pipefail

CURSOR_CLI_VERSION=2026.12.23-045d656
CURSOR_CLI_SHA256=a3e30342107d18925ec8f0caaddfdaea187ea05b7d8498259c34e3bbb5635094

if [ "$(uname -s)" != "Linux" ] || [ "$(uname -m)" != "x86_64" ]; then
  echo "Cursor release runner only supports Linux x86_64" >&2
  exit 1
fi

temporary="$(mktemp -d)"
trap 'rm -rf "$temporary"' EXIT

archive="$temporary/agent-cli-package.tar.gz"
url="https://downloads.cursor.com/lab/$CURSOR_CLI_VERSION/linux/x64/agent-cli-package.tar.gz"
curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 0 "$url" -o "$archive"
printf '%s  %s\n' "$CURSOR_CLI_SHA256" "$archive" | sha256sum -c -

mkdir -p "$temporary/extracted" "$HOME/.local/bin"
tar --strip-components=1 -xzf "$archive" -C "$temporary/extracted"

install_root="$HOME/.local/share/cursor-agent/versions/$CURSOR_CLI_VERSION"
rm -rf "$install_root"
mkdir -p "$(dirname "$install_root")"
mv "$temporary/extracted" "$install_root"
ln -sfn "$install_root/cursor-agent" "$HOME/.local/bin/agent"
ln -sfn "$install_root/cursor-agent" "$HOME/.local/bin/cursor-agent"

test -x "$HOME/.local/bin/agent"
