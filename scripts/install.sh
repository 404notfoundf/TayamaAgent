#!/usr/bin/env sh
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
INSTALL_DIR=${1:-"$HOME/.local/bin"}
DEFAULT_SKILLS_DIR=${XDG_DATA_HOME:-"$HOME/.local/share"}/tayama/skills
SKILLS_DIR=${2:-"${TAYAMA_SKILL_HOME:-$DEFAULT_SKILLS_DIR}"}
RUNTIME_DIR="$INSTALL_DIR/runtime"

mkdir -p "$INSTALL_DIR" "$RUNTIME_DIR" "$SKILLS_DIR"
install -m 0755 "$ROOT/tayama-diagnose" "$RUNTIME_DIR/tayama-diagnose"
install -m 0755 "$ROOT/tayama-gate" "$RUNTIME_DIR/tayama-gate"
install -m 0755 "$ROOT/tayama-workflow" "$RUNTIME_DIR/tayama-workflow"
install -m 0755 "$ROOT/runner-cursor.sh" "$INSTALL_DIR/tayama-cursor-runner"
install -m 0755 "$ROOT/runner-codex.sh" "$INSTALL_DIR/tayama-codex-runner"

write_launcher() {
    agent=$1
    launcher="$INSTALL_DIR/tayama-$agent"
    cat >"$launcher" <<EOF
#!/bin/sh
if [ "\$(uname -s)" = "Darwin" ]; then
    config="\$HOME/Library/Application Support"
else
    config="\${XDG_CONFIG_HOME:-\$HOME/.config}"
fi
release_root="\${TAYAMA_RELEASE_DIR:-\$config/TayamaAgent/releases/$agent}"
if [ -x "\$release_root/active/tayama-$agent" ]; then
    exec "\$release_root/active/tayama-$agent" "\$@"
fi
install_root=\$(CDPATH= cd -- "\$(dirname -- "\$0")" && pwd)
exec "\$install_root/runtime/tayama-$agent" "\$@"
EOF
    chmod 0755 "$launcher"
}
write_launcher diagnose
write_launcher gate
cat >"$INSTALL_DIR/tayama-workflow" <<'EOF'
#!/bin/sh
install_root=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
exec "$install_root/runtime/tayama-workflow" "$@"
EOF
chmod 0755 "$INSTALL_DIR/tayama-workflow"

for name in diagnose-agent gate-agent; do
    mkdir -p "$SKILLS_DIR/$name"
    cp -R "$ROOT/skills/$name/." "$SKILLS_DIR/$name/"
done

printf '已安装二进制：%s\n' "$INSTALL_DIR"
printf '稳定启动器：%s/tayama-diagnose、%s/tayama-gate、%s/tayama-workflow\n' "$INSTALL_DIR" "$INSTALL_DIR" "$INSTALL_DIR"
printf '已安装 Skill：%s\n' "$SKILLS_DIR"
case ":${PATH}:" in
    *":$INSTALL_DIR:"*) ;;
    *) printf '当前 PATH 未包含 %s，请加入 PATH 后重开终端。\n' "$INSTALL_DIR" ;;
esac
