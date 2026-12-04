package ffbin

// 设置页一键下载：从本仓库自托管 Release（ffmpeg-static-deps）抓取当前平台的
// FFmpeg 静态构建，哈希校验后落位到应用托管目录 <dataDir>/bin。上游钉值与
// desktop/publish-ffmpeg.sh、desktop/ffmpeg-deps.env 同源（见 manifestFor）：
//   - macOS（osxexperts）：ffmpeg 与 ffprobe 各一个 zip，哈希=解压后二进制；
//     落位前 ad-hoc 签名（未签名二进制在新版 macOS 会被 Gatekeeper 拒绝执行）
//   - Windows（BtbN）：单个 zip，哈希=整包

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// dlAsset 一件待下载资产。两段哈希按上游公布口径二选一：
// darwin（osxexperts）只公布解压后二进制哈希 → ZipSHA 空、BinSHA 必填；
// windows（BtbN）公布 zip 整包哈希 → ZipSHA 必填、BinSHA 空。
type dlAsset struct {
	URL    string
	ZipSHA string // zip 整包哈希（下载后校验；空=跳过）
	BinSHA string // 解压后二进制哈希（落位前校验；空=跳过）
}

// depsBase 自托管 Release 资产基址（资产由 publish-ffmpeg.sh 人工审计后上传）。
const depsBase = "https://github.com/yann0917/voxbox/releases/download/ffmpeg-static-deps"

// manifestFor 当前平台的下载清单；不支持的平台返回 nil（CanDownload=false，
// 前端给系统包管理器指引）。升级版本只改这里（人工审计点：哈希须与上游公布值
// 核对，与 desktop/ffmpeg-deps.env 保持一致）。
func manifestFor(goos, goarch string) []dlAsset {
	switch {
	case goos == "darwin" && goarch == "arm64":
		return []dlAsset{
			{URL: depsBase + "/ffmpeg91arm.zip", BinSHA: "f3cc9de031a39020b7285a62667b951949a0377483b7cbf708c7126234fda34f"},
			{URL: depsBase + "/ffprobe91arm.zip", BinSHA: "a663dbfafcd144f441834bc4af50077ccb969b635775612e5eddb6574f2caed0"},
		}
	case goos == "darwin" && goarch == "amd64":
		return []dlAsset{
			{URL: depsBase + "/ffmpeg80intel.zip", BinSHA: "df3f1e3facdc1ae0ad0bd898cdfb072fbc9641bf47b11f172844525a05db8d11"},
			{URL: depsBase + "/ffprobe80intel.zip", BinSHA: "5228e651e2bd67bb55819b27f6138351587b16d2b87446007bf35b7cf930d891"},
		}
	case goos == "windows" && goarch == "amd64":
		return []dlAsset{
			{URL: depsBase + "/ffmpeg-n8.1.3-35-gf1acb0a266-win64-gpl-8.1.zip",
				ZipSHA: "5e50099d2ad086f193889452e98bce6f5ece36e852b2390769707c3afa39659b"},
		}
	default:
		return nil
	}
}

// ErrBusy 已有下载在进行。
var ErrBusy = errors.New("已有 FFmpeg 在下载")

// Prog 下载进度快照（WS 事件与 GET 载荷共用）。
type Prog struct {
	Status          string `json:"status"` // idle|downloading|verifying|failed
	DownloadedBytes int64  `json:"downloaded_bytes"`
	TotalBytes      int64  `json:"total_bytes"`
	Error           string `json:"error,omitempty"`
}

// Downloader 托管下载器：全局单飞行。进度经 notifier 推 WS，前端免轮询。
type Downloader struct {
	mu       sync.Mutex
	dataDir  string
	baseURL  string // 资产基址（测试注入 httptest）
	prog     Prog
	cancel   context.CancelFunc
	notifier func(Prog)
}

// NewDownloader 构造（服务启动期调用一次）。
func NewDownloader(dataDir string) *Downloader {
	return &Downloader{dataDir: dataDir, baseURL: depsBase, prog: Prog{Status: "idle"}}
}

// SetNotifier 注册进度回调（server 启动期接线到 WS Hub）。回调在锁内同步执行，
// 实现方须非阻塞（Hub.broadcast 满足）。
func (d *Downloader) SetNotifier(fn func(Prog)) {
	d.mu.Lock()
	d.notifier = fn
	d.mu.Unlock()
}

// State 进度快照。
func (d *Downloader) State() Prog {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.prog
}

// emit 进度发射（调用方持锁）。
func (d *Downloader) emit() {
	if d.notifier != nil {
		d.notifier(d.prog)
	}
}

// reportProgress 进度写入与发射（下载 goroutine 专用；整体进度=已完成资产锚点+当前件字节）。
func (d *Downloader) reportProgress(base, downloaded int64) {
	d.mu.Lock()
	d.prog.DownloadedBytes = base + downloaded
	d.mu.Unlock()
	if d.notifier != nil {
		d.notifier(d.prog)
	}
}

// Start 开始下载到托管目录。已在下载/已就绪时拒绝。
func (d *Downloader) Start() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.prog.Status == "downloading" || d.prog.Status == "verifying" {
		return ErrBusy
	}
	assets := manifestFor(runtime.GOOS, runtime.GOARCH)
	if assets == nil {
		return fmt.Errorf("当前平台（%s/%s）没有可下载的构建，请用系统包管理器安装 FFmpeg", runtime.GOOS, runtime.GOARCH)
	}
	if dirHasFFmpeg(ManagedDir(d.dataDir)) && dirHasFFprobe(ManagedDir(d.dataDir)) {
		return fmt.Errorf("FFmpeg 已就绪，无需下载")
	}
	return d.startWith(assets)
}

// startWith 按给定清单启动下载（Start 的平台无关内核，测试注入 httptest 清单用）。
// 调用方须已持锁做完单飞行检查。
func (d *Downloader) startWith(assets []dlAsset) error {
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.prog = Prog{Status: "downloading"}
	d.emit()
	go d.run(ctx, assets)
	return nil
}

// Stop 停止在途下载：半程产物作废（临时目录整删，下次重下）。
func (d *Downloader) Stop() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.prog.Status != "downloading" && d.prog.Status != "verifying" {
		return fmt.Errorf("没有进行中的下载")
	}
	d.cancel()
	return nil
}

// run 下载主循环：探明总量 → 逐件下载校验 → 解压落位 → ad-hoc 签名（darwin）。
// 取消回 idle；失败落 failed（可重试，重试即整段重下——资产最大 ~100MB，不值得留半程续传）。
func (d *Downloader) run(ctx context.Context, assets []dlAsset) {
	// 安全网：终态写入点已各自落定时不覆盖；cancel 在此保证必被调用（context 泄漏防御）。
	defer func() {
		d.mu.Lock()
		if d.cancel != nil {
			d.cancel()
			d.cancel = nil
		}
		if d.prog.Status == "downloading" || d.prog.Status == "verifying" {
			d.prog = Prog{Status: "failed", Error: "下载中断"}
			d.emit()
		}
		d.mu.Unlock()
	}()
	dir := ManagedDir(d.dataDir)
	if err := os.MkdirAll(d.dataDir, 0o755); err != nil {
		d.fail("创建数据目录失败: " + err.Error())
		return
	}
	tmp, err := os.MkdirTemp(d.dataDir, "ffmpeg-dl-")
	if err != nil {
		d.fail("创建临时目录失败: " + err.Error())
		return
	}
	defer os.RemoveAll(tmp)

	// 预探 Content-Length 求总量（失败不致命：总量未知时前端显示已收字节）
	var total int64
	for _, a := range assets {
		if n, err := contentLength(ctx, a.URL); err == nil {
			total += n
		}
	}
	d.mu.Lock()
	d.prog.TotalBytes = total
	d.mu.Unlock()

	var base int64 // 已完成资产的累计字节（进度锚点）
	for _, a := range assets {
		dst, err := d.fetch(ctx, tmp, a, base)
		if err != nil {
			if ctx.Err() != nil {
				d.mu.Lock()
				d.prog = Prog{Status: "idle", TotalBytes: total}
				d.emit()
				d.mu.Unlock()
				return
			}
			d.fail(err.Error())
			return
		}
		base += fileSize(dst)
		d.mu.Lock()
		d.prog.DownloadedBytes = base
		d.mu.Unlock()
	}
	d.mu.Lock()
	d.prog.Status = "verifying"
	d.emit()
	d.mu.Unlock()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		d.fail("创建目录失败: " + err.Error())
		return
	}
	if runtime.GOOS == "windows" {
		if err := extractWinBinaries(filepath.Join(tmp, filepath.Base(assets[0].URL)), dir); err != nil {
			d.fail(err.Error())
			return
		}
	} else {
		// darwin：第 i 件资产对应第 i 个二进制（清单顺序=ffmpeg, ffprobe）
		kinds := []string{"ffmpeg", "ffprobe"}
		for i := range assets {
			if i >= len(kinds) {
				break
			}
			if err := installDarwin(filepath.Join(tmp, filepath.Base(assets[i].URL)), filepath.Join(dir, binName(kinds[i])), kinds[i], assets[i].BinSHA); err != nil {
				d.fail(err.Error())
				return
			}
		}
	}
	d.mu.Lock()
	d.prog = Prog{Status: "idle", DownloadedBytes: total, TotalBytes: total}
	d.emit()
	d.mu.Unlock()
}

// fail 失败终态。
func (d *Downloader) fail(msg string) {
	d.mu.Lock()
	d.prog = Prog{Status: "failed", Error: msg}
	d.emit()
	d.mu.Unlock()
}

// dirHasFFprobe 目录内是否有 ffprobe。
func dirHasFFprobe(dir string) bool { return findInDir(dir, "ffprobe") != "" }

// fetchClient 下载专用客户端：连接复用 + 60s 响应头超时（body 不限总时长），
// 遵循环境代理。
var fetchClient = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 60 * time.Second},
}

// contentLength HEAD 探明资产大小。
func contentLength(ctx context.Context, url string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := fetchClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength < 0 {
		return 0, fmt.Errorf("无 Content-Length")
	}
	return resp.ContentLength, nil
}

// fetch 下载一件资产到 tmp 并校验哈希，返回落盘路径。瞬时错误重试 3 次；
// 哈希不符不重试（确定性错误，重下也一样）。
func (d *Downloader) fetch(ctx context.Context, tmp string, a dlAsset, base int64) (string, error) {
	dst := filepath.Join(tmp, filepath.Base(a.URL))
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(700 * time.Millisecond):
			}
		}
		err := fetchOne(ctx, dst, a.URL, func(n int64) { d.reportProgress(base, n) })
		if err == nil {
			if a.ZipSHA != "" {
				if got := sha256File(dst); got != a.ZipSHA {
					return "", fmt.Errorf("zip 哈希校验不符（got %s / want %s）：资产可能已变更，请更新版本清单", got, a.ZipSHA)
				}
			}
			return dst, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		lastErr = err
	}
	return "", lastErr
}

// fetchOne 单次流式下载落盘。
func fetchOne(ctx context.Context, dst, url string, onRead func(int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := fetchClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	buf := make([]byte, 128<<10)
	var n int64
	for {
		if ctx.Err() != nil {
			f.Close()
			os.Remove(dst)
			return ctx.Err()
		}
		r, rerr := resp.Body.Read(buf)
		if r > 0 {
			if _, werr := f.Write(buf[:r]); werr != nil {
				f.Close()
				os.Remove(dst)
				return werr
			}
			n += int64(r)
			if onRead != nil {
				onRead(n)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(dst)
			return rerr
		}
	}
	return f.Close()
}

// fileSize 文件大小（哈希校验后的落盘件，进度锚点用）。
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// sha256File 文件哈希。
func sha256File(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// extractWinBinaries Windows 整包 zip → 提取 ffmpeg.exe/ffprobe.exe 到 dir。
func extractWinBinaries(zipPath, dir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开 zip 失败: %w", err)
	}
	defer r.Close()
	found := map[string]bool{}
	for _, f := range r.File {
		base := filepath.Base(f.Name)
		if base != "ffmpeg.exe" && base != "ffprobe.exe" || found[base] {
			continue
		}
		if err := extractZipEntry(f, filepath.Join(dir, base)); err != nil {
			return err
		}
		found[base] = true
	}
	for _, name := range []string{"ffmpeg.exe", "ffprobe.exe"} {
		if !found[name] {
			return fmt.Errorf("zip 内未找到 %s", name)
		}
	}
	return nil
}

// installDarwin mac 单二进制 zip → 解压核对哈希 → 落位 → ad-hoc 签名。
func installDarwin(zipPath, dst, kind, wantSHA string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开 zip 失败: %w", err)
	}
	defer r.Close()
	var entry *zip.File
	for _, f := range r.File {
		if filepath.Base(f.Name) == kind && !f.FileInfo().IsDir() {
			entry = f
			break
		}
	}
	if entry == nil {
		return fmt.Errorf("zip 内未找到 %s", kind)
	}
	tmpBin := dst + ".tmp"
	if err := extractZipEntry(entry, tmpBin); err != nil {
		return err
	}
	if got := sha256File(tmpBin); got != wantSHA {
		os.Remove(tmpBin)
		return fmt.Errorf("%s 哈希校验不符（got %s / want %s）", kind, got, wantSHA)
	}
	_ = os.Chmod(tmpBin, 0o755)
	// ad-hoc 签名：未签名二进制在新版 macOS 上会被 Gatekeeper 拒绝执行
	// （codesign 随系统自带；签名失败不致命，运行期由系统报错兜底）
	_ = exec.Command("codesign", "--force", "--sign", "-", tmpBin).Run()
	if err := os.Rename(tmpBin, dst); err != nil {
		os.Remove(tmpBin)
		return fmt.Errorf("落位失败: %w", err)
	}
	return nil
}

// extractZipEntry 解压单个 zip 条目到 dst（流式，防大文件驻内存）。
func extractZipEntry(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("读取 %s 失败: %w", f.Name, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("写入 %s 失败: %w", dst, err)
	}
	_, err = io.Copy(out, rc)
	closeErr := out.Close()
	if err != nil {
		os.Remove(dst)
		return fmt.Errorf("解压 %s 失败: %w", f.Name, err)
	}
	if closeErr != nil {
		os.Remove(dst)
		return closeErr
	}
	return nil
}
