#!/usr/bin/env bash
# 把上游 FFmpeg 静态构建中转到本仓库的 GitHub Release（ffmpeg-static-deps）。
#
# 背景：osxexperts.net 与 BtbN/FFmpeg-Builds 都是「只保留最新构建」的滚动源，
# 上游一发版就删旧文件，CI 钉的上游 URL 会 404（0.3.5/0.3.9/0.4.0 三次踩坑）。
# 自托管后 CI 从本仓库 Release 拉取，URL 只有我们主动升级才会变。
#
# 这是一次性的**人工升级动作**，不是 CI 的一环：
#   1. 改下方「上游清单」的 URL 与哈希（哈希须与上游公布值核对——人工审计点）
#   2. 跑本脚本（需要 gh 已登录且有仓库写权限）
#   3. 同步更新 fetch-ffmpeg.sh（macOS）与 desktop-release.yml（Windows）的哈希
#
# 上传的是上游 zip 原件；消费端的哈希语义不变（macOS 校验解压后二进制、
# Windows 校验 zip 整包）。
set -euo pipefail

RELEASE_TAG="ffmpeg-static-deps"

# ---- 上游清单（人工审计点） -------------------------------------------------
# macOS：osxexperts.net（ffmpeg.org 官方下载页指向的 macOS 静态构建源），
# 文件名带版本号、旧版随发布滚动删除；公布的是解压后二进制的 SHA256。
ARM_FF_ZIP="https://www.osxexperts.net/ffmpeg91arm.zip"   # FFmpeg 9.1（2026-11-29）
ARM_FP_ZIP="https://www.osxexperts.net/ffprobe91arm.zip"
ARM_FF_SHA="f3cc9de031a39020b7285a62667b951949a0377483b7cbf708c7126234fda34f"
ARM_FP_SHA="a663dbfafcd144f441834bc4af50077ccb969b635775612e5eddb6574f2caed0"
INTEL_FF_ZIP="https://www.osxexperts.net/ffmpeg80intel.zip" # FFmpeg 8.0（Intel）
INTEL_FP_ZIP="https://www.osxexperts.net/ffprobe80intel.zip"
INTEL_FF_SHA="df3f1e3facdc1ae0ad0bd898cdfb072fbc9641bf47b11f172844525a05db8d11"
INTEL_FP_SHA="5228e651e2bd67bb55819b27f6138351587b16d2b87446007bf35b7cf930d891"
# Windows：BtbN/FFmpeg-Builds autobuild（zip 整包 SHA256），同为滚动删除旧 release。
WIN_ZIP="https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-11-17-12-40/ffmpeg-n8.1.3-35-gf1acb0a266-win64-gpl-8.1.zip"
WIN_SHA="5e50099d2ad086f193889452e98bce6f5ece36e852b2390769707c3afa39659b"
# ---------------------------------------------------------------------------

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fetch_zip() { # url out
  echo "下载 $(basename "$2") ..."
  curl -sSfL --retry 3 -o "$2" "$1"
}

# macOS：zip 无官方整包哈希，解包后按官方公布的二进制哈希核对
fetch_mac() { # kind arm|intel ff_zip fp_zip ff_sha fp_sha
  local kind="$2" ff_zip="$3" fp_zip="$4" ff_sha="$5" fp_sha="$6" dir="$tmp/$kind"
  fetch_zip "$ff_zip" "$dir-ffmpeg.zip"
  fetch_zip "$fp_zip" "$dir-ffprobe.zip"
  unzip -oq "$dir-ffmpeg.zip" -d "$dir/ff"
  unzip -oq "$dir-ffprobe.zip" -d "$dir/fp"
  echo "$ff_sha  $dir/ff/ffmpeg" | shasum -a 256 -c - >/dev/null \
    || { echo "ffmpeg（$kind）哈希不符：上游可能已原地换版，先人工核对再更新本脚本" >&2; exit 1; }
  echo "$fp_sha  $dir/fp/ffprobe" | shasum -a 256 -c - >/dev/null \
    || { echo "ffprobe（$kind）哈希不符：上游可能已原地换版，先人工核对再更新本脚本" >&2; exit 1; }
  echo "  $kind 哈希核对通过"
}

fetch_mac arm   arm   "$ARM_FF_ZIP"   "$ARM_FP_ZIP"   "$ARM_FF_SHA"   "$ARM_FP_SHA"
fetch_mac intel intel "$INTEL_FF_ZIP" "$INTEL_FP_ZIP" "$INTEL_FF_SHA" "$INTEL_FP_SHA"

# Windows：BtbN 官方发布 zip 整包哈希
fetch_zip "$WIN_ZIP" "$tmp/ffmpeg-win64.zip"
echo "$WIN_SHA  $tmp/ffmpeg-win64.zip" | shasum -a 256 -c - >/dev/null \
  || { echo "Windows zip 哈希不符：BtbN 资产可能已变更，先人工核对再更新本脚本" >&2; exit 1; }
echo "  win 哈希核对通过"

# ---- 上传到自托管 Release（保留旧资产：历史 tag 仍可复现） --------------------
if ! gh release view "$RELEASE_TAG" >/dev/null 2>&1; then
  gh release create "$RELEASE_TAG" \
    --title "FFmpeg 静态构建中转" \
    --notes "桌面壳内嵌 FFmpeg 的自托管中转（上游 osxexperts/BtbN 滚动删除旧构建）。\
升级入口：desktop/publish-ffmpeg.sh（人工审计后上传新版本）。" \
    --latest=false
fi
# gh release upload 不支持重命名，先按上游原文件名落位再传
cp "$tmp/arm-ffmpeg.zip"   "$tmp/$(basename "$ARM_FF_ZIP")"
cp "$tmp/arm-ffprobe.zip"  "$tmp/$(basename "$ARM_FP_ZIP")"
cp "$tmp/intel-ffmpeg.zip" "$tmp/$(basename "$INTEL_FF_ZIP")"
cp "$tmp/intel-ffprobe.zip" "$tmp/$(basename "$INTEL_FP_ZIP")"
gh release upload "$RELEASE_TAG" --clobber \
  "$tmp/$(basename "$ARM_FF_ZIP")" \
  "$tmp/$(basename "$ARM_FP_ZIP")" \
  "$tmp/$(basename "$INTEL_FF_ZIP")" \
  "$tmp/$(basename "$INTEL_FP_ZIP")" \
  "$tmp/ffmpeg-win64.zip"
echo "已上传 5 件资产到 Release $RELEASE_TAG（$(gh release view "$RELEASE_TAG" --json assets --jq '.assets | length' 2>/dev/null || echo '?') 件在库）"
echo "后续：fetch-ffmpeg.sh / desktop-release.yml 的哈希照旧，URL 指向本 Release 即可。"
