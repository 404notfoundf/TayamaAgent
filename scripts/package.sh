#!/usr/bin/env sh
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
VERSION=${VERSION:-0.1.3}
OUTPUT=${OUTPUT_DIR:-"$ROOT/dist"}
TARGETS=${TARGETS:-"windows/amd64 linux/amd64 linux/arm64"}
BUILD_VCS=${BUILD_VCS:-false}

case "$BUILD_VCS" in
    auto|true|false) ;;
    *)
        printf 'BUILD_VCS 只能是 auto、true 或 false\n' >&2
        exit 1
        ;;
esac

mkdir -p "$OUTPUT"
publish=$(mktemp -d)
stage=""
cleanup() {
    [ -n "$stage" ] && rm -rf "$stage"
    rm -rf "$publish"
}
trap cleanup EXIT HUP INT TERM
previous_goos=${GOOS-}
previous_goarch=${GOARCH-}
previous_cgo=${CGO_ENABLED-}
previous_gowork=${GOWORK-}

assert_staged_file() {
    if [ ! -f "$1" ]; then
        printf '发布包缺少 %s：%s\n' "$2" "$3" >&2
        exit 1
    fi
}

sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    elif command -v openssl >/dev/null 2>&1; then
        openssl dgst -sha256 "$1" | awk '{print $NF}'
    else
        printf '缺少 sha256sum、shasum 或 openssl，无法生成校验文件\n' >&2
        return 1
    fi
}

diagnose_skill_hash=$(sha256_of "$ROOT/diagnose-agent/skills/diagnose-agent/SKILL.md")
gate_skill_hash=$(sha256_of "$ROOT/gate-agent/skills/gate-agent/SKILL.md")

restore_environment() {
    if [ -n "$previous_goos" ]; then export GOOS="$previous_goos"; else unset GOOS; fi
    if [ -n "$previous_goarch" ]; then export GOARCH="$previous_goarch"; else unset GOARCH; fi
    if [ -n "$previous_cgo" ]; then export CGO_ENABLED="$previous_cgo"; else unset CGO_ENABLED; fi
    if [ -n "$previous_gowork" ]; then export GOWORK="$previous_gowork"; else unset GOWORK; fi
}

for target in $TARGETS; do
    GOOS=${target%/*}
    GOARCH=${target#*/}
    if [ "$GOOS" = "darwin" ]; then
        printf 'macOS 尚未提供受支持的 Gate 隔离执行器，不生成 macOS 发布包\n' >&2
        exit 1
    fi
    export GOOS GOARCH CGO_ENABLED=0 GOWORK=off
    suffix=""
    [ "$GOOS" = "windows" ] && suffix=".exe"
    name="tayama-agent-$VERSION-$GOOS-$GOARCH"
    stage=$(mktemp -d)

    (cd "$ROOT/diagnose-agent" && go build -trimpath -buildvcs="$BUILD_VCS" \
        -ldflags "-s -w -X main.version=$VERSION -X main.rulesVersion=1 -X main.skillHash=$diagnose_skill_hash" \
        -o "$stage/tayama-diagnose$suffix" .)
    (cd "$ROOT/gate-agent" && go build -trimpath -buildvcs="$BUILD_VCS" \
        -ldflags "-s -w -X main.version=$VERSION -X main.rulesVersion=1 -X main.skillHash=$gate_skill_hash" \
        -o "$stage/tayama-gate$suffix" .)
    (cd "$ROOT/platform" && go build -trimpath -buildvcs="$BUILD_VCS" \
        -ldflags "-s -w -X main.version=$VERSION" \
        -o "$stage/tayama-workflow$suffix" ./cmd/tayama-workflow)
    mkdir -p "$stage/skills"
    cp -R "$ROOT/diagnose-agent/skills/diagnose-agent" "$stage/skills/diagnose-agent"
    cp -R "$ROOT/gate-agent/skills/gate-agent" "$stage/skills/gate-agent"
    cp "$ROOT/docs/install.md" "$stage/INSTALL.md"
    mkdir -p "$stage/docs" "$stage/github-actions"
    cp "$ROOT/docs/github-actions.md" "$stage/docs/github-actions.md"
    cp "$ROOT/platform/templates/github-actions/tayama-ci.yml" "$stage/github-actions/tayama-ci.example.yml"
    cp "$ROOT/platform/templates/github-actions/tayama-review.yml" "$stage/github-actions/tayama-review.example.yml"
    cp "$ROOT/platform/templates/github-actions/tayama-release.yml" "$stage/github-actions/tayama-release.example.yml"
    cp "$ROOT/platform/templates/github-actions/tayama-quality.yml" "$stage/github-actions/tayama-quality.example.yml"
    cp -R "$ROOT/.github/actions/tayama-ci" "$stage/github-actions/tayama-ci"

    if [ "$GOOS" = "windows" ]; then
        cp "$ROOT/scripts/install.ps1" "$stage/install.ps1"
        cp "$ROOT/scripts/runner-codex.ps1" "$stage/runner-codex.ps1"
        cp "$ROOT/scripts/runner-claude.ps1" "$stage/runner-claude.ps1"
        assert_staged_file "$stage/tayama-diagnose.exe" "tayama-diagnose.exe" "$target"
        assert_staged_file "$stage/tayama-gate.exe" "tayama-gate.exe" "$target"
        assert_staged_file "$stage/tayama-workflow.exe" "tayama-workflow.exe" "$target"
        assert_staged_file "$stage/runner-codex.ps1" "runner-codex.ps1" "$target"
        assert_staged_file "$stage/runner-claude.ps1" "runner-claude.ps1" "$target"
        assert_staged_file "$stage/install.ps1" "install.ps1" "$target"
        assert_staged_file "$stage/skills/diagnose-agent/SKILL.md" "skills/diagnose-agent/SKILL.md" "$target"
        assert_staged_file "$stage/skills/gate-agent/SKILL.md" "skills/gate-agent/SKILL.md" "$target"
        assert_staged_file "$stage/docs/github-actions.md" "docs/github-actions.md" "$target"
        assert_staged_file "$stage/github-actions/tayama-ci.example.yml" "github-actions/tayama-ci.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-review.example.yml" "github-actions/tayama-review.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-release.example.yml" "github-actions/tayama-release.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-quality.example.yml" "github-actions/tayama-quality.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-ci/action.yml" "github-actions/tayama-ci/action.yml" "$target"
        archive="$publish/$name.zip"
        command -v zip >/dev/null 2>&1 || {
            printf '打包 Windows 归档需要 zip 命令\n' >&2
            exit 1
        }
        (cd "$stage" && zip -qr "$archive" .)
    else
        cp "$ROOT/scripts/install.sh" "$stage/install.sh"
        cp "$ROOT/scripts/runner-codex.sh" "$stage/runner-codex.sh"
        cp "$ROOT/scripts/runner-claude.sh" "$stage/runner-claude.sh"
        chmod +x "$stage/install.sh"
        chmod +x "$stage/runner-codex.sh"
        chmod +x "$stage/runner-claude.sh"
        assert_staged_file "$stage/tayama-diagnose" "tayama-diagnose" "$target"
        assert_staged_file "$stage/tayama-gate" "tayama-gate" "$target"
        assert_staged_file "$stage/tayama-workflow" "tayama-workflow" "$target"
        assert_staged_file "$stage/runner-codex.sh" "runner-codex.sh" "$target"
        assert_staged_file "$stage/runner-claude.sh" "runner-claude.sh" "$target"
        assert_staged_file "$stage/install.sh" "install.sh" "$target"
        assert_staged_file "$stage/skills/diagnose-agent/SKILL.md" "skills/diagnose-agent/SKILL.md" "$target"
        assert_staged_file "$stage/skills/gate-agent/SKILL.md" "skills/gate-agent/SKILL.md" "$target"
        assert_staged_file "$stage/docs/github-actions.md" "docs/github-actions.md" "$target"
        assert_staged_file "$stage/github-actions/tayama-ci.example.yml" "github-actions/tayama-ci.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-review.example.yml" "github-actions/tayama-review.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-release.example.yml" "github-actions/tayama-release.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-quality.example.yml" "github-actions/tayama-quality.example.yml" "$target"
        assert_staged_file "$stage/github-actions/tayama-ci/action.yml" "github-actions/tayama-ci/action.yml" "$target"
        archive="$publish/$name.tar.gz"
        tar -czf "$archive" -C "$stage" .
    fi
    hash=$(sha256_of "$archive")
    printf '%s  %s\n' "$hash" "$(basename "$archive")" > "$archive.sha256"
    rm -rf "$stage"
    stage=""
    printf '%s\n' "$(basename "$archive")"
done

restore_environment
for artifact in \
    "$OUTPUT/tayama-agent-$VERSION-"*.zip \
    "$OUTPUT/tayama-agent-$VERSION-"*.zip.sha256 \
    "$OUTPUT/tayama-agent-$VERSION-"*.tar.gz \
    "$OUTPUT/tayama-agent-$VERSION-"*.tar.gz.sha256 \
    "$OUTPUT"/tayama-agent-*-darwin-*
do
    if [ -e "$artifact" ]; then
        rm -f "$artifact"
    fi
done
cp -R "$publish"/. "$OUTPUT"/
