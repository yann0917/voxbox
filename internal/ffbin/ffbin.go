// Package ffbin FFmpeg/ffprobe 可执行文件的运行期解析与设置页一键下载。
//
// 桌面安装包不内嵌 FFmpeg（安装包瘦身），运行期按链解析：
//
//	自定义目录(config ffmpeg_dir) → 系统 PATH → 常见安装位置 → 应用托管目录(<dataDir>/bin)
//
// 命中目录后前置进进程 PATH——全部既有 exec.LookPath("ffmpeg") 调用点零改动命中
// （与桌面壳内嵌时代同一手法）。macOS 图形启动继承的 PATH 不含 brew 等前缀，
// 常见安装位置探测补齐这一缺口；托管目录由设置页从自托管 Release 下载落位，
// 哈希校验见 download.go。
package ffbin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Status 解析结果三态：ok=ffmpeg+ffprobe 齐备；partial=只有 ffmpeg（剪辑类工具仍不可用，
// 依赖 ffprobe 探测）；missing=两者皆无。
type Status string

const (
	StatusOK      Status = "ok"
	StatusPartial Status = "partial"
	StatusMissing Status = "missing"
)

// Source 命中来源：system=系统 PATH 或常见安装位置；custom=用户指定目录；
// managed=设置页下载到应用托管目录。
type Source string

const (
	SourceSystem  Source = "system"
	SourceCustom  Source = "custom"
	SourceManaged Source = "managed"
)

// Info 解析结果快照（GET /api/ffmpeg 载荷，字段名与前端 FFmpegInfo 对齐）。
type Info struct {
	Status      Status `json:"status"`
	Source      Source `json:"source,omitempty"`
	Dir         string `json:"dir,omitempty"`      // 命中目录（缺失时为空）
	FFmpeg      string `json:"ffmpeg,omitempty"`   // 绝对路径
	FFprobe     string `json:"ffprobe,omitempty"`  // 绝对路径；partial 时为空
	Version     string `json:"version,omitempty"`  // ffmpeg -version 首行版本号
	CustomDir   string `json:"custom_dir"`         // 已配置的自定义目录（""=未配置）
	ManagedDir  string `json:"managed_dir"`        // 应用托管目录（<dataDir>/bin）
	Platform    string `json:"platform"`           // darwin-arm64 等，未支持平台前端据此给指引
	CanDownload bool   `json:"can_download"`       // 当前平台有可下载清单
	Download    *Prog  `json:"download,omitempty"` // 在途下载状态（server 层附加；nil=无需展示）
}

// Config 解析输入。
type Config struct {
	CustomDir string // 自定义目录（""=未配置）
	DataDir   string // 数据目录（托管目录挂 <dataDir>/bin）
}

// 可注入探测点（测试替换；与 audiotool 的 lookPath 同一手法）。
var (
	lookPath    = exec.LookPath
	runVersion  = defaultRunVersion
	knownDirsFn = knownDirs
)

// binName 平台可执行名（windows 带 .exe 后缀）。
func binName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

// knownDirs 常见安装位置：覆盖图形启动继承不到的 PATH 前缀（macOS brew 两个前缀
// + MacPorts；Windows winget/choco/scoop 的 shim 目录）。
func knownDirs() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin"}
	case "windows":
		dirs := []string{}
		if v := os.Getenv("LOCALAPPDATA"); v != "" {
			dirs = append(dirs, filepath.Join(v, "Microsoft", "WinGet", "Links"))
		}
		if v := os.Getenv("USERPROFILE"); v != "" {
			dirs = append(dirs,
				filepath.Join(v, "scoop", "shims"),
				filepath.Join(v, "scoop", "apps", "ffmpeg", "current"),
			)
		}
		dirs = append(dirs, `C:\ProgramData\chocolatey\bin`)
		return dirs
	default: // linux 服务器走 PATH 即可，/usr/local/bin 兜底手装
		return []string{"/usr/local/bin"}
	}
}

// ManagedDir 应用托管目录：设置页下载的 FFmpeg 落位处。
func ManagedDir(dataDir string) string { return filepath.Join(dataDir, "bin") }

// defaultRunVersion 探测版本：ffmpeg -version 首行第二列（如 "ffmpeg version 9.1 ..."）。
func defaultRunVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-version").Output()
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(out), "\n")
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 3 || fields[0] != "ffmpeg" || fields[1] != "version" {
		return "", fmt.Errorf("无法识别的 -version 输出: %s", strings.TrimSpace(line))
	}
	return fields[2], nil
}

// findInDir 目录内找可执行文件：存在即命中（执行位/LookPath 校验由调用方按需补）。
func findInDir(dir, base string) string {
	p := filepath.Join(dir, binName(base))
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	return ""
}

// dirHasFFmpeg 目录内是否有 ffmpeg。
func dirHasFFmpeg(dir string) bool { return findInDir(dir, "ffmpeg") != "" }

// basePath 进程原始 PATH（首次 Apply 前快照一次）；重解析一律以它为底，避免
// 多次注入后旧目录残留。
var basePathOnce sync.Once

var basePath string

// 可注入能力探测（测试替换）：探测目标二进制是否带 subtitles 滤镜（libass）。
// 烧录是唯一有编译选项依赖的功能，其他剪辑能力各构建无差别——用它做候选择优
// 的判据，多套 FFmpeg 共存时自动避开精简构建。
var probeSubtitles = defaultProbeSubtitles

func defaultProbeSubtitles(path string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-hide_banner", "-filters").Output()
	return err == nil && strings.Contains(string(out), " subtitles")
}

// ffCandidate 一个候选目录及其内定位到的二进制。
type ffCandidate struct {
	dir, ff, fp string
}

// optGlobPatternsFn 可注入：brew「未链接 keg」的 opt 目录通配（ffmpeg-full 等完整
// 构建装在这里而不在 /opt/homebrew/bin，PATH 与常规目录都探测不到）。
var optGlobPatternsFn = optGlobPatterns

func optGlobPatterns() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return []string{"/opt/homebrew/opt/*/bin", "/usr/local/opt/*/bin"}
}

// autoCandidates 自动解析的候选集（有序）：系统 PATH → 常见安装位置 → brew opt
// 目录（glob 展开）→ 应用托管目录。同目录去重；目录内无 ffmpeg 的直接跳过。
func autoCandidates(managed string) []ffCandidate {
	out := make([]ffCandidate, 0, 4)
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" || seen[dir] {
			return
		}
		ff := findInDir(dir, "ffmpeg")
		if ff == "" {
			return
		}
		seen[dir] = true
		fp := findInDir(dir, "ffprobe")
		if fp == "" {
			// 个别发行版 ffmpeg/ffprobe 拆包，目录内没有再回落 PATH
			fp, _ = lookPath(binName("ffprobe"))
		}
		out = append(out, ffCandidate{dir: dir, ff: ff, fp: fp})
	}
	if p, err := lookPath(binName("ffmpeg")); err == nil {
		add(filepath.Dir(p))
	}
	for _, d := range knownDirsFn() {
		add(d)
	}
	for _, pat := range optGlobPatternsFn() {
		if matches, err := filepath.Glob(pat); err == nil {
			for _, d := range matches {
				add(d)
			}
		}
	}
	add(managed)
	return out
}

// pickCapable 候选择优：第一个带 subtitles 滤镜的候选胜出（顺序即优先级）；
// 全都不带时按顺序取第一个（保持「能用就好」的兜底）。
func pickCapable(cands []ffCandidate) *ffCandidate {
	if len(cands) == 0 {
		return nil
	}
	for i := range cands {
		if probeSubtitles(cands[i].ff) {
			return &cands[i]
		}
	}
	return &cands[0]
}

// Apply 解析并生效：按链找到 FFmpeg 后把命中目录前置进进程 PATH（全部既有
// exec.LookPath 调用点零改动命中）；找不到则恢复原始 PATH。自动解析按能力择优
// （见 probeSubtitles）；自定义目录是用户显式选择，不做择优直接采用。每次全量
// 重探测，调用方（service 层）负责短 TTL 缓存。
func Apply(cfg Config) Info {
	basePathOnce.Do(func() { basePath = os.Getenv(pathEnvKey()) })
	managed := ManagedDir(cfg.DataDir)
	info := Info{
		CustomDir:   cfg.CustomDir,
		ManagedDir:  managed,
		Platform:    runtime.GOOS + "-" + runtime.GOARCH,
		CanDownload: manifestFor(runtime.GOOS, runtime.GOARCH) != nil,
	}

	var dir, ff, fp string
	var source Source
	switch {
	case cfg.CustomDir != "" && dirHasFFmpeg(cfg.CustomDir):
		dir, source = cfg.CustomDir, SourceCustom
		ff = findInDir(dir, "ffmpeg")
		fp = findInDir(dir, "ffprobe")
	default:
		if pick := pickCapable(autoCandidates(managed)); pick != nil {
			dir, ff, fp = pick.dir, pick.ff, pick.fp
			source = SourceSystem
			if dir == managed {
				source = SourceManaged
			}
		}
	}

	switch {
	case ff != "" && fp != "":
		info.Status = StatusOK
	case ff != "":
		info.Status = StatusPartial
	default:
		info.Status = StatusMissing
	}
	if ff != "" {
		info.Dir, info.Source, info.FFmpeg, info.FFprobe = dir, source, ff, fp
		if v, err := runVersion(ff); err == nil {
			info.Version = v
		}
	}

	inject(dir)
	return info
}

// pathEnvKey Windows 的环境变量名大小写不敏感但进程块按键名存储，沿用系统惯例
// 的 "Path" 写回，避免与既有键拼出重复条目。
func pathEnvKey() string {
	if runtime.GOOS == "windows" {
		return "Path"
	}
	return "PATH"
}

// inject 重建进程 PATH：命中目录前置，底座永远是启动期快照的原始 PATH（重解析
// 时冲掉上一次的注入，不叠加）；未命中则原样恢复。
func inject(dir string) {
	if dir == "" {
		_ = os.Setenv(pathEnvKey(), basePath)
		return
	}
	entries := make([]string, 0, len(filepath.SplitList(basePath))+1)
	entries = append(entries, dir)
	for _, e := range filepath.SplitList(basePath) {
		if e != dir {
			entries = append(entries, e)
		}
	}
	_ = os.Setenv(pathEnvKey(), strings.Join(entries, string(os.PathListSeparator)))
}

// ValidateCustomDir 校验自定义目录：绝对路径且目录内有 ffmpeg 可执行文件。
// ffprobe 缺失不挡保存（状态卡以 partial 呈现，剪辑类工具会在任务期报缺）。
func ValidateCustomDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil // 清空=回到自动解析
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("须为绝对路径，如 %s", exampleDir())
	}
	if !dirHasFFmpeg(dir) {
		return fmt.Errorf("目录下未找到 %s，请确认填的是 FFmpeg 所在目录", binName("ffmpeg"))
	}
	return nil
}

func exampleDir() string {
	if runtime.GOOS == "windows" {
		return `C:\ffmpeg\bin`
	}
	return "/opt/homebrew/bin"
}
