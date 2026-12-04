package server

// FFmpeg 运行期端点：状态查询、自定义目录、一键下载/停止。
// 状态查询登录即可（各页横幅共用）；写入操作仅 admin（与 data-dir 同门槛）。

import (
	"github.com/gin-gonic/gin"
)

func (s *Server) getFFmpeg(c *gin.Context) {
	info := s.svc.FFmpegInfo()
	st := s.svc.FFmpegDownloader().State()
	if st.Status != "idle" {
		info.Download = &st
	}
	ok(c, info)
}

type putFFmpegReq struct {
	Dir string `json:"dir"`
}

// putFFmpeg 保存自定义 FFmpeg 目录（空串=清除回到自动解析），保存即时生效。
func (s *Server) putFFmpeg(c *gin.Context) {
	var req putFFmpegReq
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, CodeBadRequest, "参数错误")
		return
	}
	info, err := s.svc.SaveFFmpegDir(req.Dir)
	if err != nil {
		fail(c, CodeBadRequest, err.Error())
		return
	}
	ok(c, gin.H{"ok": true, "info": info})
}

// startFFmpegDownload 一键下载当前平台构建到应用托管目录。
func (s *Server) startFFmpegDownload(c *gin.Context) {
	if err := s.svc.FFmpegDownloader().Start(); err != nil {
		fail(c, CodeBadRequest, err.Error())
		return
	}
	ok(c, gin.H{"ok": true})
}

// stopFFmpegDownload 停止在途下载。
func (s *Server) stopFFmpegDownload(c *gin.Context) {
	if err := s.svc.FFmpegDownloader().Stop(); err != nil {
		fail(c, CodeBadRequest, err.Error())
		return
	}
	ok(c, gin.H{"ok": true})
}
