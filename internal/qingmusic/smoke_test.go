//go:build smoke

// 真机冒烟：对真实网关/汽水端点的端到端验证。CI 不跑（go test -tags smoke）。
package qingmusic

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestSmokeGatewayTicketAndResolve(t *testing.T) {
	clearGatewayTicket()
	g := NewGateway()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1) 网关券
	tk, err := ensureGatewayTicket(ctx, g.HTTP, g.BaseURL)
	if err != nil {
		t.Fatalf("网关券申请失败: %v", err)
	}
	fmt.Printf("ticket ok: ttl 剩余 %.1fh\n", float64(tk.ExpiresAt-time.Now().UnixMilli())/3.6e6)

	// 2) 搜索拿真实 rid（kw）
	tracks, err := NewSearcher().Search(ctx, SourceKw, "晴天", 1)
	if err != nil {
		t.Fatalf("kw 搜索失败: %v", err)
	}
	if len(tracks) == 0 {
		t.Fatal("kw 搜索无结果")
	}
	rid := tracks[0].Rid
	fmt.Printf("kw search ok: %s - %s (rid=%s)\n", tracks[0].Name, tracks[0].Artist, rid)

	// 3) 解析直链
	res, err := g.ResolveURL(ctx, SourceKw, rid, "standard")
	if err != nil {
		t.Fatalf("resolve 失败: %v", err)
	}
	fmt.Printf("resolve ok: %s\n", res.URL[:min(90, len(res.URL))])

	// 4) 直链可达（HEAD）
	req, _ := http.NewRequestWithContext(ctx, http.MethodHead, res.URL, nil)
	for k, v := range res.Headers {
		req.Header.Set(k, v)
	}
	hres, err := g.HTTP.Do(req)
	if err != nil {
		t.Fatalf("直链请求失败: %v", err)
	}
	defer hres.Body.Close()
	fmt.Printf("direct link: HTTP %d content-type=%s length=%d\n", hres.StatusCode, hres.Header.Get("Content-Type"), hres.ContentLength)
	if hres.StatusCode != http.StatusOK {
		t.Fatalf("直链非 200: %d", hres.StatusCode)
	}
}

func TestSmokeQsSearch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tracks, err := NewSearcher().Search(ctx, SourceQs, "周杰伦", 1)
	if err != nil {
		// 上游风控（静态指纹被拒）时这里会失败——记录但不算冒烟失败，
		// 单独用 fmt 输出让运行者判断。
		fmt.Printf("qs search failed（字节侧风控所致，见 qishui.go 已知限制）: %v\n", err)
		return
	}
	fmt.Printf("qs search ok: %d 条\n", len(tracks))
	for i, tr := range tracks {
		if i >= 3 {
			break
		}
		fmt.Printf("  %s - %s (rid=%s)\n", tr.Name, tr.Artist, tr.Rid)
	}
	if len(tracks) > 0 {
		// 网关侧汽水解析（有效 rid）
		res, err := NewGateway().ResolveURL(ctx, SourceQs, tracks[0].Rid, "standard")
		if err != nil {
			t.Fatalf("qs resolve 失败: %v", err)
		}
		fmt.Printf("qs resolve ok: %s\n", res.URL[:min(90, len(res.URL))])
	}
}

func TestSmokeDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tracks, err := NewSearcher().Search(ctx, SourceKw, "晴天", 1)
	if err != nil {
		t.Fatalf("kw 搜索失败: %v", err)
	}
	dir := t.TempDir()
	if p := os.Getenv("SMOKE_DOWNLOAD_DIR"); p != "" {
		dir = p
	}
	d := NewDownloader()
	res, err := d.Download(ctx, tracks[0], DownloadOptions{
		Dir:     dir,
		Level:   LevelStandard,
		Sources: nil,
	})
	if err != nil {
		t.Fatalf("下载失败: %v", err)
	}
	fmt.Printf("download ok: %s (%d bytes, level=%s, real=%s, attempts=%d)\n",
		res.Path, res.Size, res.Level, res.RealExt, res.Attempts)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
