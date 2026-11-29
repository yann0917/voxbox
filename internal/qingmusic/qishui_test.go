package qingmusic

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// query 构造：指纹顺序、_rticket 位置、业务参数、编码语义。
func TestQsSearchQuery(t *testing.T) {
	now := time.Unix(1795953600, 0) // 2026-11-29 21:20:00 CST
	q := qsSearchQuery("周杰伦 晴天", 1, now)
	parts := strings.Split(q, "&")
	if len(parts) != len(qsDeviceParams)+5 {
		t.Fatalf("参数个数 = %d, 期望 %d", len(parts), len(qsDeviceParams)+5)
	}
	// 指纹打头、顺序固定。
	if !strings.HasPrefix(parts[0], "device_platform=android") {
		t.Fatalf("首参 = %s", parts[0])
	}
	if parts[len(qsDeviceParams)] != "_rticket=1795953600000" {
		t.Fatalf("_rticket = %s", parts[len(qsDeviceParams)])
	}
	// 业务参数尾随，顺序 q → cursor → count → aid。
	tail := parts[len(parts)-4:]
	if tail[0] != "q="+encodeURIComponent("周杰伦 晴天") ||
		tail[1] != "cursor=0" || // page=1 → cursor 0
		tail[2] != "count=20" || tail[3] != "aid=386088" {
		t.Fatalf("业务参数尾不对: %v", tail)
	}
	// JS encodeURIComponent 语义：空格 %20（不是 +），星号不转义。
	// 指纹里预编码的 '%' 会被 encodeURIComponent 再编一次（%25），上游同款行为。
	if strings.Contains(q, "+") {
		t.Error("空格不应编码成 +")
	}
	if !strings.Contains(q, "resolution=1080*1920") {
		t.Errorf("星号不应转义: %s", q)
	}
	if !strings.Contains(q, "diversion_category_level_one=%25E5%258E%2582%25E5%2595%2586%25E5%2595%2586%25E5%25BA%2597-%25E8%2587%25AA%25E7%2584%25B6") {
		t.Errorf("预编码值应二次编码: %s", q)
	}
	// page=3 → cursor=40
	q3 := qsSearchQuery("x", 3, now)
	if !strings.Contains(q3, "cursor=40") {
		t.Errorf("page=3 cursor 应为 40: %s", q3)
	}
}

func TestEncodeURIComponent(t *testing.T) {
	cases := map[string]string{
		"周杰伦":       "%E5%91%A8%E6%9D%B0%E4%BC%A6",
		"a b":       "a%20b",
		"a+b":       "a%2Bb",
		"1080*1920": "1080*1920",
		"ok!~*'()":  "ok!~*'()",
	}
	for in, want := range cases {
		if got := encodeURIComponent(in); got != want {
			t.Errorf("encodeURIComponent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseQsSearchResponse(t *testing.T) {
	body := []byte(`{"status_code":0,"data":[
		{"type":"music","has_more":true,"items":[
			{"entity":{"track_wrapper":{"track":{
				"id":7350960968123456789,
				"name":"晴天",
				"duration":269296,
				"artists":[{"name":"周杰伦"}],
				"album":{"name":"叶惠美","url_cover":"http://p3.example.com/cover.jpg"}
			}}}},
			{"entity":{"track":{"id":"7360000000000000001","name":"七里香","title":"x","duration_ms":250000}}},
			{"entity":{"track_wrapper":{"track":{"id":0}}}},
			{"entity":null}
		]}
	]}`)
	tracks, err := parseQsSearchResponse(body)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("应取到 2 首，得到 %d", len(tracks))
	}
	first := tracks[0]
	if first.Source != SourceQs || first.Name != "晴天" || first.Artist != "周杰伦" {
		t.Fatalf("字段不对: %+v", first)
	}
	// 64 位 rid 不能溢出。
	if first.Rid != "7350960968123456789" {
		t.Fatalf("rid = %s（64 位精度丢失）", first.Rid)
	}
	if first.Duration != 269296 {
		t.Fatalf("duration = %d", first.Duration)
	}
	if first.Album != "叶惠美" || first.Pic != "http://p3.example.com/cover.jpg" {
		t.Fatalf("album/pic 不对: %+v", first)
	}
	if tracks[1].Duration != 250000 || tracks[1].Name != "七里香" {
		t.Fatalf("第二条不对: %+v", tracks[1])
	}
}

func TestParseQsSearchResponseError(t *testing.T) {
	if _, err := parseQsSearchResponse([]byte(`{"status_code":20001,"status_msg":"审核中"}`)); err == nil {
		t.Fatal("非 0 status_code 应报错")
	}
	// 风控软拦（200+空体）要报业务错误，不能落进 JSON 解析错误里误导排查。
	_, err := parseQsSearchResponse(nil)
	if err == nil || !errors.Is(err, errQsBlocked) {
		t.Fatalf("空 body 应返回 errQsBlocked，得到 %v", err)
	}
}

// 空响应重试一次：第一次空 body，第二次正常返回。
func TestSearchQsRetriesOnBlocked(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			return // 200 + 空体
		}
		w.Write([]byte(`{"status_code":0,"data":[{"items":[{"entity":{"track":{"id":"7","name":"n"}}}]}]}`))
	}))
	defer srv.Close()

	oldBase := qsAPIBase
	qsAPIBase = srv.URL
	defer func() { qsAPIBase = oldBase }()

	tracks, err := NewSearcher().Search(context.Background(), SourceQs, "hello", 1)
	if err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	if calls != 2 || len(tracks) != 1 || tracks[0].Rid != "7" {
		t.Fatalf("calls=%d tracks=%+v", calls, tracks)
	}
}

// 搜索全链路（httptest 顶掉汽水端点）：URL 形态 + 头 + 解析。
func TestSearchQsEndToEnd(t *testing.T) {
	var gotURL *url.URL
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL
		gotUA = r.Header.Get("User-Agent")
		w.Write([]byte(`{"status_code":0,"data":[{"items":[{"entity":{"track":{"id":"42","name":"x","artists":[{"name":"y"}]}}}]}]}`))
	}))
	defer srv.Close()

	oldBase := qsAPIBase
	qsAPIBase = srv.URL
	defer func() { qsAPIBase = oldBase }()

	s := NewSearcher()
	if !s.HasAPI(SearchAPIQs) {
		t.Fatal("searchQsMusic 应已注册")
	}
	tracks, err := s.Search(context.Background(), SourceQs, "hello", 1)
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Rid != "42" {
		t.Fatalf("结果不对: %+v", tracks)
	}
	if !strings.HasPrefix(gotURL.Path, "/search/track") {
		t.Fatalf("路径 = %s", gotURL.Path)
	}
	// 业务参数在 query 尾部（指纹里也有一个 aid=8478，Business 覆盖在后）。
	if !strings.HasSuffix(gotURL.RawQuery, "&q=hello&cursor=0&count=20&aid=386088") {
		t.Fatalf("query 尾不对: %s", gotURL.RawQuery)
	}
	if !strings.HasPrefix(gotUA, "com.luna.music/") {
		t.Fatalf("UA = %s", gotUA)
	}
}

// 空关键词不发请求。
func TestSearchQsEmptyKeyword(t *testing.T) {
	s := NewSearcher()
	if _, err := s.Search(context.Background(), SourceQs, "  ", 1); err != nil {
		t.Fatalf("空关键词应静默返回: %v", err)
	}
}
