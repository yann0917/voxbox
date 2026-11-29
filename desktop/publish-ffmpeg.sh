#!/usr/bin/env bash
# 把上游 FFmpeg 静态构建中转到本仓库的 GitHub Release（ffmpeg-static-deps）。
#
# 背景：osxexperts.net 与 BtbN/FFmpeg-Builds 都是「只保留最新构建」的滚动源，
# 上游一发版就删旧文件，CI 钉的上游 URL 会 404（0.3.5/0.3.9/0.4.0 三次踩坑）。
# 自托管后 CI 从本仓库 Release 拉取，URL 只有我们主动升级才会变。
#
# 上游清单在 desktop/ffmpeg-deps.env（与 sync-ffmpeg-deps 工作流共用）。
# 本脚本是一次性的**人工升级动作**，不是 CI 的一环；本机连不上 GitHub 资产
# CDN 时可在 GitHub Actions 里跑（workflow sync-ffmpeg-deps，同款逻辑）：
#   1. 改 ffmpeg-deps.env 的 URL 与哈希（哈希须与上游公布值核对——人工审计点）
#   2. 本机跑本脚本，或 Actions 里 dispatch sync-ffmpeg-deps
#   3. 同步更新 fetch-ffmpeg.sh（macOS）与 desktop-release.yml（Windows）的哈希
set -euo pipefail

cd "$(dirname "$0")/.."
source desktop/ffmpeg-deps.env

RELEASE_TAG="ffmpeg-static-deps"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d' ' -f1
  else
    sha256sum "$1" | cut -d' ' -f1
  fi
}

verify() { # got want what
  [ "$1" = "$2" ] || { echo "$3 哈希不符（got $1 / want $2）：上游可能已原地换版，先人工核对再更新 ffmpeg-deps.env" >&2; exit 1; }
}

# macOS：zip 无官方整包哈希，解包后按官方公布的二进制哈希核对
fetch_mac() { # kind ff_zip fp_zip ff_sha fp_sha
  local kind="$1"
  local dir="$tmp/$kind"
  echo "下载 $kind FFmpeg/ffprobe ..."
  curl -sSfL --retry 3 -o "$dir-ffmpeg.zip" "$2"
  curl -sSfL --retry 3 -o "$dir-ffprobe.zip" "$3"
  mkdir -p "$dir/ff" "$dir/fp"
  unzip -oq "$dir-ffmpeg.zip" -d "$dir/ff"
  unzip -oq "$dir-ffprobe.zip" -d "$dir/fp"
  verify "$(sha256_file "$dir/ff/ffmpeg")" "$4" "ffmpeg（$kind）"
  verify "$(sha256_file "$dir/fp/ffprobe")" "$5" "ffprobe（$kind）"
  cp "$dir-ffmpeg.zip" "$tmp/$(basename "$2")"
  cp "$dir-ffprobe.zip" "$tmp/$(basename "$3")"
  echo "  $kind 哈希核对通过"
}

fetch_mac arm   "$ARM_FF_ZIP"   "$ARM_FP_ZIP"   "$ARM_FF_SHA"   "$ARM_FP_SHA"
fetch_mac intel "$INTEL_FF_ZIP" "$INTEL_FP_ZIP" "$INTEL_FF_SHA" "$INTEL_FP_SHA"

# Windows：BtbN 官方发布 zip 整包哈希
echo "下载 Windows zip ..."
curl -sSfL --retry 3 -o "$tmp/$(basename "$WIN_ZIP")" "$WIN_ZIP"
verify "$(sha256_file "$tmp/$(basename "$WIN_ZIP")")" "$WIN_SHA" "Windows zip"
echo "  win 哈希核对通过"

# ---- 上传到自托管 Release（保留旧资产：历史 tag 仍可复现） --------------------
if ! gh release view "$RELEASE_TAG" >/dev/null 2>&1; then
  gh release create "$RELEASE_TAG" \
    --title "FFmpeg 静态构建中转" \
    --notes "桌面壳内嵌 FFmpeg 的自托管中转（上游 osxexperts/BtbN 滚动删除旧构建）。\
升级入口：desktop/publish-ffmpeg.sh 或 Actions 的 sync-ffmpeg-deps（人工审计后上传新版本）。" \
    --latest=false
fi
gh release upload "$RELEASE_TAG" --clobber \
  "$tmp/$(basename "$ARM_FF_ZIP")" \
  "$tmp/$(basename "$ARM_FP_ZIP")" \
  "$tmp/$(basename "$INTEL_FF_ZIP")" \
  "$tmp/$(basename "$INTEL_FP_ZIP")" \
  "$tmp/$(basename "$WIN_ZIP")"
echo "已上传 5 件资产到 Release $RELEASE_TAG"
echo "后续：fetch-ffmpeg.sh / desktop-release.yml 的哈希照旧（本清单升级时才需要重钉）。"
