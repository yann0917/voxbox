package ffbin

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// testProbe 注入探测点并返回还原函数：dirs=常见安装位置（测试内指向临时目录），
// version=版本探测的固定返回值。能力探测默认全不可用（保持「按顺序取第一个」的既有预期）。
func testProbe(t *testing.T, dirs []string, version string) func() {
	t.Helper()
	oldLook, oldVer, oldKnown := lookPath, runVersion, knownDirsFn
	oldProbe, oldGlob := probeSubtitles, optGlobPatternsFn
	lookPath = func(name string) (string, error) { return "", exec.ErrNotFound }
	runVersion = func(string) (string, error) { return version, nil }
	knownDirsFn = func() []string { return dirs }
	probeSubtitles = func(string) bool { return false }
	optGlobPatternsFn = func() []string { return nil }
	return func() {
		lookPath, runVersion, knownDirsFn = oldLook, oldVer, oldKnown
		probeSubtitles, optGlobPatternsFn = oldProbe, oldGlob
	}
}

// mkBin 在 dir 下造空可执行文件（探测只看存在性）。
func mkBin(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, binName(n)), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApplyChain(t *testing.T) {
	restore := testProbe(t, nil, "9.9-test")
	defer restore()

	root := t.TempDir()
	custom := filepath.Join(root, "custom")
	managed := filepath.Join(root, "data", "bin")

	// 全链无命中 → missing，进程 PATH 恢复原始快照
	info := Apply(Config{DataDir: filepath.Join(root, "data")})
	if info.Status != StatusMissing {
		t.Fatalf("空环境应 missing，got %s", info.Status)
	}
	if os.Getenv(pathEnvKey()) != basePath {
		t.Fatalf("missing 时应恢复原始 PATH")
	}

	// 托管目录命中：managed 优先级最低，但环境无系统安装时应被找到
	mkBin(t, managed, "ffmpeg", "ffprobe")
	info = Apply(Config{DataDir: filepath.Join(root, "data")})
	if info.Status != StatusOK || info.Source != SourceManaged || info.Dir != managed {
		t.Fatalf("托管目录应命中 ok/managed，got %s/%s/%s", info.Status, info.Source, info.Dir)
	}
	if info.Version != "9.9-test" {
		t.Fatalf("版本探测未生效: %q", info.Version)
	}
	if info.CanDownload != (manifestFor(runtime.GOOS, runtime.GOARCH) != nil) {
		t.Fatalf("CanDownload 应与平台清单一致")
	}
	if os.Getenv(pathEnvKey()) != basePath+string(os.PathListSeparator)+managed &&
		filepath.SplitList(os.Getenv(pathEnvKey()))[0] != managed {
		t.Fatalf("托管目录应前置进进程 PATH，got %s", os.Getenv(pathEnvKey()))
	}

	// 自定义目录最高优先级（只有 ffmpeg → partial）
	mkBin(t, custom, "ffmpeg")
	info = Apply(Config{CustomDir: custom, DataDir: filepath.Join(root, "data")})
	if info.Status != StatusPartial || info.Source != SourceCustom || info.FFprobe != "" {
		t.Fatalf("自定义目录缺 ffprobe 应 partial/custom，got %s/%s/%q", info.Status, info.Source, info.FFprobe)
	}
	mkBin(t, custom, "ffprobe")
	info = Apply(Config{CustomDir: custom, DataDir: filepath.Join(root, "data")})
	if info.Status != StatusOK || info.Source != SourceCustom {
		t.Fatalf("自定义目录齐备应 ok/custom，got %s/%s", info.Status, info.Source)
	}

	// 自定义目录失效（不存在）→ 回落托管目录，CustomDir 字段保留原配置
	info = Apply(Config{CustomDir: filepath.Join(root, "gone"), DataDir: filepath.Join(root, "data")})
	if info.Status != StatusOK || info.Source != SourceManaged || info.CustomDir != filepath.Join(root, "gone") {
		t.Fatalf("失效自定义目录应回落托管目录，got %s/%s", info.Status, info.Source)
	}
}

func TestInjectRestoresBase(t *testing.T) {
	restore := testProbe(t, nil, "v")
	defer restore()
	root := t.TempDir()
	managed := ManagedDir(filepath.Join(root, "data"))
	mkBin(t, managed, "ffmpeg", "ffprobe")

	cfg := Config{DataDir: filepath.Join(root, "data")}
	Apply(cfg) // 注入 managed
	Apply(cfg) // 重解析：PATH 应不叠加
	got := filepath.SplitList(os.Getenv(pathEnvKey()))
	count := 0
	for _, e := range got {
		if e == managed {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("重复解析后 PATH 中托管目录应只出现一次，got %d 次: %v", count, got)
	}
	if got[0] != managed {
		t.Fatalf("托管目录应排首位，got %v", got)
	}
}

func TestApplyPrefersCapable(t *testing.T) {
	restore := testProbe(t, nil, "9.1")
	defer restore()

	root := t.TempDir()
	coreBin := filepath.Join(root, "core", "bin")
	fullBin := filepath.Join(root, "opt", "ffmpeg-full", "bin")
	mkBin(t, coreBin, "ffmpeg", "ffprobe")
	mkBin(t, fullBin, "ffmpeg", "ffprobe")

	// PATH 命中精简版（core），opt glob 命中完整版（full）；只有 full 带 subtitles 滤镜
	oldLook, oldGlob, oldProbe := lookPath, optGlobPatternsFn, probeSubtitles
	lookPath = func(name string) (string, error) {
		if name == binName("ffmpeg") {
			return filepath.Join(coreBin, binName("ffmpeg")), nil
		}
		return "", exec.ErrNotFound
	}
	optGlobPatternsFn = func() []string { return []string{filepath.Join(root, "opt", "*", "bin")} }
	probeSubtitles = func(path string) bool { return strings.HasPrefix(path, fullBin) }
	defer func() { lookPath, optGlobPatternsFn, probeSubtitles = oldLook, oldGlob, oldProbe }()

	info := Apply(Config{DataDir: filepath.Join(root, "data")})
	if info.Status != StatusOK || info.Dir != fullBin || info.Source != SourceSystem {
		t.Fatalf("应择优完整版目录，got %s/%s/%s", info.Status, info.Source, info.Dir)
	}
	if got := filepath.SplitList(os.Getenv(pathEnvKey())); len(got) == 0 || got[0] != fullBin {
		t.Fatalf("完整版目录应前置进 PATH，got %v", got)
	}

	// 全部候选都不带滤镜 → 按顺序取第一个（PATH 命中的 core）
	probeSubtitles = func(string) bool { return false }
	info = Apply(Config{DataDir: filepath.Join(root, "data")})
	if info.Dir != coreBin {
		t.Fatalf("无可用滤镜时应取第一个候选，got %s", info.Dir)
	}
}

func TestApplyManagedPrefersCapableOverSystem(t *testing.T) {
	restore := testProbe(t, nil, "v")
	defer restore()
	root := t.TempDir()
	coreBin := filepath.Join(root, "core", "bin")
	mkBin(t, coreBin, "ffmpeg", "ffprobe")
	managed := ManagedDir(filepath.Join(root, "data"))
	mkBin(t, managed, "ffmpeg", "ffprobe")

	oldLook, oldProbe := lookPath, probeSubtitles
	lookPath = func(name string) (string, error) {
		if name == binName("ffmpeg") {
			return filepath.Join(coreBin, binName("ffmpeg")), nil
		}
		return "", exec.ErrNotFound
	}
	probeSubtitles = func(path string) bool { return strings.HasPrefix(path, managed) }
	defer func() { lookPath, probeSubtitles = oldLook, oldProbe }()

	info := Apply(Config{DataDir: filepath.Join(root, "data")})
	if info.Dir != managed || info.Source != SourceManaged {
		t.Fatalf("托管目录带滤镜时应胜过精简系统安装，got %s/%s", info.Dir, info.Source)
	}
}

func TestValidateCustomDir(t *testing.T) {
	if err := ValidateCustomDir(""); err != nil {
		t.Fatalf("空串=清除配置，应放行: %v", err)
	}
	if err := ValidateCustomDir("relative/path"); err == nil {
		t.Fatalf("相对路径应拒绝")
	}
	if err := ValidateCustomDir(filepath.Join(t.TempDir(), "empty")); err == nil {
		t.Fatalf("无 ffmpeg 的目录应拒绝")
	}
	d := t.TempDir()
	mkBin(t, d, "ffmpeg")
	if err := ValidateCustomDir(d); err != nil {
		t.Fatalf("含 ffmpeg 的目录应放行: %v", err)
	}
}

func TestManifestFor(t *testing.T) {
	// darwin 口径：二进制哈希必填、无整包哈希；windows 相反
	if m := manifestFor("darwin", "arm64"); m == nil || len(m) != 2 || m[0].URL == "" || m[0].BinSHA == "" || m[0].ZipSHA != "" {
		t.Fatalf("darwin/arm64 应有两件资产（BinSHA 口径）: %v", m)
	}
	if m := manifestFor("darwin", "amd64"); m == nil || len(m) != 2 {
		t.Fatalf("darwin/amd64 应有两件资产: %v", m)
	}
	if m := manifestFor("windows", "amd64"); m == nil || len(m) != 1 || m[0].ZipSHA == "" || m[0].BinSHA != "" {
		t.Fatalf("windows/amd64 应有一件整包（ZipSHA 口径）: %v", m)
	}
	if m := manifestFor("linux", "amd64"); m != nil {
		t.Fatalf("linux 无清单，got %v", m)
	}
}

func TestDownloaderSingleFlight(t *testing.T) {
	d := NewDownloader(filepath.Join(t.TempDir(), "data"))
	if _, err := os.Stat(ManagedDir(d.dataDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("构造不应建托管目录")
	}
	// 未在下载时 Stop 应拒绝
	if err := d.Stop(); err == nil {
		t.Fatalf("空闲时 Stop 应拒绝")
	}
	// State 初始 idle
	if st := d.State(); st.Status != "idle" {
		t.Fatalf("初始状态应 idle，got %s", st.Status)
	}
}
