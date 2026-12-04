package service

// FFmpeg 运行期解析：New 时引导（PATH 注入，全部 exec.LookPath 调用点零改动命中），
// 设置页经此读状态 / 保存自定义目录 / 取托管下载器。

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/yann0917/voxbox/internal/config"
	"github.com/yann0917/voxbox/internal/ffbin"
)

// ffProbeTTL 解析结果缓存：Apply 每次做 -version 探测（一次子进程），设置卡与
// 各页横幅的读取不应逐请求打满。下载完成/保存自定义目录时主动失效。
const ffProbeTTL = 5 * time.Second

type ffmpegCache struct {
	at   time.Time
	info ffbin.Info
}

// initFFmpeg 构造下载器并做首次解析（PATH 注入随首查生效）。
func (s *Service) initFFmpeg() {
	s.ffdl = ffbin.NewDownloader(s.dataDir)
	s.FFmpegInfo()
}

// FFmpegDownloader FFmpeg 托管下载器（server 启动期把进度回调接线到 WS Hub）。
func (s *Service) FFmpegDownloader() *ffbin.Downloader { return s.ffdl }

// FFmpegInfo 解析状态（短 TTL 缓存）。
func (s *Service) FFmpegInfo() ffbin.Info {
	s.ffMu.Lock()
	defer s.ffMu.Unlock()
	if s.ffCache != nil && time.Since(s.ffCache.at) < ffProbeTTL {
		return s.ffCache.info
	}
	cfg := s.cfg.Load()
	info := ffbin.Apply(ffbin.Config{CustomDir: cfg.FFmpegDir, DataDir: s.dataDir})
	s.ffCache = &ffmpegCache{at: time.Now(), info: info}
	return info
}

// InvalidateFFmpegCache 解析缓存失效（下载完成 / 自定义目录变更 / 配置文件热更新后
// 调用；server 层在下载回调里接线）。
func (s *Service) InvalidateFFmpegCache() {
	s.ffMu.Lock()
	s.ffCache = nil
	s.ffMu.Unlock()
}

// SaveFFmpegDir 保存自定义 FFmpeg 目录（config.yaml ffmpeg_dir 键），保存即时生效
// （PATH 注入随重解析完成，无重启概念）。空串=清除，回到自动解析。
func (s *Service) SaveFFmpegDir(dir string) (ffbin.Info, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		dir = filepath.Clean(dir)
	}
	if err := ffbin.ValidateCustomDir(dir); err != nil {
		return ffbin.Info{}, err
	}
	if err := config.Set("ffmpeg_dir", dir); err != nil {
		return ffbin.Info{}, err
	}
	nc := *s.cfg.Load()
	nc.FFmpegDir = dir
	s.cfg.Store(&nc)
	s.InvalidateFFmpegCache()
	return s.FFmpegInfo(), nil
}
