package ffbin

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// zipBytes 造一个含 entries（名→内容）的 zip。
func zipBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range entries {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serveAssets httptest 按路径回资产（HEAD 探大小 + GET 下载），返回基址。
func serveAssets(t *testing.T, files map[string][]byte) string {
	t.Helper()
	mux := http.NewServeMux()
	for name, body := range files {
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", itoa(len(body)))
			if r.Method == http.MethodHead {
				return
			}
			_, _ = w.Write(body)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func shaOf(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// waitFor 轮询等待下载终态（idle），超时 fail。
func waitForIdle(t *testing.T, d *Downloader, timeout time.Duration) Prog {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := d.State()
		if st.Status == "idle" || st.Status == "failed" {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("下载未在 %v 内收敛，状态: %+v", timeout, d.State())
	return Prog{}
}

func TestDownloadInstall(t *testing.T) {
	binBody := "#!/bin/sh\n"
	zip1 := zipBytes(t, map[string]string{"ffmpeg": binBody})
	zip2 := zipBytes(t, map[string]string{"ffprobe": binBody})
	base := serveAssets(t, map[string][]byte{"ffmpeg.zip": zip1, "ffprobe.zip": zip2})

	restore := testProbe(t, nil, "v")
	defer restore()
	dataDir := filepath.Join(t.TempDir(), "data")
	d := NewDownloader(dataDir)
	d.baseURL = base

	var events []Prog
	d.SetNotifier(func(p Prog) { events = append(events, p) })

	d.mu.Lock()
	err := d.startWith([]dlAsset{
		{URL: base + "/ffmpeg.zip", BinSHA: shaOf([]byte(binBody))},
		{URL: base + "/ffprobe.zip", BinSHA: shaOf([]byte(binBody))},
	})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	st := waitForIdle(t, d, 5*time.Second)
	if st.Error != "" {
		t.Fatalf("下载应成功: %s", st.Error)
	}
	dir := ManagedDir(dataDir)
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		fi, err := os.Stat(filepath.Join(dir, binName(name)))
		if err != nil {
			t.Fatalf("%s 未落位: %v", name, err)
		}
		if fi.Mode()&0o111 == 0 {
			t.Fatalf("%s 应有执行位", name)
		}
	}
	// Apply 解析后托管目录应命中（PATH 注入后整体链路闭环）
	info := Apply(Config{DataDir: dataDir})
	if info.Status != StatusOK || info.Source != SourceManaged {
		t.Fatalf("下载后解析应 ok/managed，got %s/%s", info.Status, info.Source)
	}
	if len(events) == 0 {
		t.Fatalf("进度事件未发射")
	}
}

func TestDownloadSHAMismatch(t *testing.T) {
	binBody := "payload"
	zip1 := zipBytes(t, map[string]string{"ffmpeg": binBody})
	base := serveAssets(t, map[string][]byte{"ffmpeg.zip": zip1})
	dataDir := filepath.Join(t.TempDir(), "data")
	d := NewDownloader(dataDir)
	d.baseURL = base

	// 二进制哈希不符（darwin 口径）：下载成功但落位前校验拦截
	d.mu.Lock()
	err := d.startWith([]dlAsset{{URL: base + "/ffmpeg.zip", BinSHA: "deadbeef"}})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	st := waitForIdle(t, d, 5*time.Second)
	if st.Status != "failed" || st.Error == "" {
		t.Fatalf("哈希不符应 failed 带原因，got %+v", st)
	}
	// 失败后可重试（单飞行已释放），正确哈希即成功
	d.mu.Lock()
	err = d.startWith([]dlAsset{{URL: base + "/ffmpeg.zip", BinSHA: shaOf([]byte(binBody))}})
	d.mu.Unlock()
	if err != nil {
		t.Fatalf("failed 后应可重试: %v", err)
	}
	waitForIdle(t, d, 5*time.Second)

	// zip 整包哈希不符（windows 口径）：下载阶段即拦截
	d.mu.Lock()
	err = d.startWith([]dlAsset{{URL: base + "/ffmpeg.zip", ZipSHA: "deadbeef"}})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	st = waitForIdle(t, d, 5*time.Second)
	if st.Status != "failed" {
		t.Fatalf("zip 哈希不符应 failed，got %+v", st)
	}
}

func TestInstallDarwinBinInSubdir(t *testing.T) {
	// 条目带目录前缀时按 base 名匹配
	binBody := "bin-body"
	zip1 := zipBytes(t, map[string]string{"sub/dir/ffmpeg": binBody})
	base := serveAssets(t, map[string][]byte{"ffmpeg.zip": zip1})
	dataDir := filepath.Join(t.TempDir(), "data")
	d := NewDownloader(dataDir)
	d.baseURL = base
	d.mu.Lock()
	err := d.startWith([]dlAsset{{URL: base + "/ffmpeg.zip", BinSHA: shaOf([]byte(binBody))}})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	st := waitForIdle(t, d, 5*time.Second)
	if st.Error != "" {
		t.Fatalf("子目录条目应可提取: %s", st.Error)
	}
	if _, err := os.Stat(filepath.Join(ManagedDir(dataDir), binName("ffmpeg"))); err != nil {
		t.Fatalf("ffmpeg 未落位: %v", err)
	}
}

func TestExtractWinBinaries(t *testing.T) {
	// BtbN win 整包结构：exe 藏在 <版本目录>/bin/ 下，zip 里还有 ffplay 等干扰项
	zip1 := zipBytes(t, map[string]string{
		"ffmpeg-n8.1.3-win64-gpl/bin/ffmpeg.exe":  "ff-body",
		"ffmpeg-n8.1.3-win64-gpl/bin/ffprobe.exe": "fp-body",
		"ffmpeg-n8.1.3-win64-gpl/bin/ffplay.exe":  "decoy",
		"ffmpeg-n8.1.3-win64-gpl/doc/README.txt":  "doc",
	})
	winZip := filepath.Join(t.TempDir(), "ffmpeg-win64.zip")
	if err := os.WriteFile(winZip, zip1, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := extractWinBinaries(winZip, dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"ffmpeg.exe": "ff-body", "ffprobe.exe": "fp-body"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s 未提取: %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("%s 内容不符", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ffplay.exe")); err == nil {
		t.Fatalf("ffplay 是干扰项，不应提取")
	}
}
