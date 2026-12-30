#!/usr/bin/env bash
set -euo pipefail

fail() {
    printf 'Tayama Actions: %s\n' "$1" >&2
    exit 1
}

version=${TAYAMA_VERSION_INPUT:-}
if [[ -z "$version" ]]; then
    action_ref=${TAYAMA_ACTION_REF:-}
    if [[ "$action_ref" =~ ^v?([A-Za-z0-9][A-Za-z0-9._-]*)$ ]]; then
        version=${BASH_REMATCH[1]}
    fi
fi
[[ -n "$version" ]] || fail "未提供 version，且当前 action ref 不是版本标签"
[[ "$version" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || fail "version 格式无效"

case "${RUNNER_ARCH:-X64}" in
    X64) arch=amd64 ;;
    ARM64) arch=arm64 ;;
    *) fail "Linux Actions 只支持 X64 和 ARM64" ;;
esac

asset="tayama-agent-$version-linux-$arch.tar.gz"
runner_temp=${RUNNER_TEMP:-/tmp}
work=$(mktemp -d "$runner_temp/tayama-agent.XXXXXX")
archive="$work/$asset"
checksum="$archive.sha256"

if [[ -n "${TAYAMA_ARCHIVE_PATH:-}" ]]; then
    source_archive=$TAYAMA_ARCHIVE_PATH
    if [[ "$source_archive" != /* ]]; then
        source_archive="${GITHUB_WORKSPACE:-$PWD}/$source_archive"
    fi
    [[ -f "$source_archive" ]] || fail "找不到本地发布归档：$source_archive"
    [[ -f "$source_archive.sha256" ]] || fail "本地发布归档缺少 .sha256：$source_archive.sha256"
    cp "$source_archive" "$archive"
    cp "$source_archive.sha256" "$checksum"
else
    base_url=${TAYAMA_RELEASE_BASE_URL:-}
    if [[ -z "$base_url" ]]; then
        [[ -n "${TAYAMA_SERVER_URL:-}" && -n "${TAYAMA_REPOSITORY:-}" ]] ||
            fail "缺少发布仓库或 release-base-url"
        base_url="${TAYAMA_SERVER_URL%/}/${TAYAMA_REPOSITORY}/releases/download/v$version"
    fi
    base_url=${base_url%/}
    header_file=""
    if [[ -n "${TAYAMA_GITHUB_TOKEN:-}" ]]; then
        header_file="$work/release-headers"
        umask 077
        printf 'Authorization: Bearer %s\n' "$TAYAMA_GITHUB_TOKEN" > "$header_file"
    fi
    download() {
        local url=$1
        local target=$2
        local args=(-fsSL --retry 3 --proto '=https' -o "$target")
        if [[ -n "$header_file" ]]; then
            args+=(-H "@$header_file")
        fi
        curl "${args[@]}" "$url"
    }
    download "$base_url/$asset" "$archive"
    download "$base_url/$asset.sha256" "$checksum"
fi

expected=$(awk 'NR == 1 { print tolower($1) }' "$checksum")
[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || fail "发布归档的 SHA-256 文件格式无效"
actual=$(sha256sum "$archive" | awk '{ print tolower($1) }')
[[ "$actual" == "$expected" ]] || fail "发布归档 SHA-256 不一致"

extract="$work/package"
mkdir -p "$extract"
tar -xzf "$archive" -C "$extract"

for binary in tayama-diagnose tayama-gate tayama-workflow; do
    path="$extract/$binary"
    [[ -f "$path" && ! -L "$path" ]] || fail "发布归档缺少普通文件 $binary"
    chmod 755 "$path"
done
for name in runner-cursor.sh runner-codex.sh; do
    runner="$extract/$name"
    [[ -f "$runner" && ! -L "$runner" ]] || fail "发布归档缺少普通文件 $name"
    chmod 755 "$runner"
done

output=${GITHUB_OUTPUT:?GITHUB_OUTPUT 未设置}
printf 'bin_dir=%s\nversion=%s\n' "$extract" "$version" >> "$output"
