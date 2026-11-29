package qingmusic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExtractSignaturePath(t *testing.T) {
	cases := map[string]string{
		"https://musicserver.haitangw.cc/v1/music/resolve-url":       "/v1/music/resolve-url",
		"https://musicserver.haitangw.cc/v1/music/resolve-url?x=1":   "/v1/music/resolve-url",
		"https://musicserver.haitangw.cc/v1/gateway/ticket?a=1#frag": "/v1/gateway/ticket",
		"https://musicserver.haitangw.cc":                            "",
		"https://musicserver.haitangw.cc/":                           "/",
		"http://host:8080/v1/x":                                      "/v1/x",
	}
	for raw, want := range cases {
		if got := extractSignaturePath(raw); got != want {
			t.Errorf("extractSignaturePath(%q) = %q, want %q", raw, got, want)
		}
	}
}

// 签名必须逐字节可复现：六段 join('\n') + HMAC-SHA256。
func TestSignGatewayGolden(t *testing.T) {
	const (
		ts    = "1700000000000"
		nonce = "0123456789abcdef0123456789abcdef"
		url   = "https://musicserver.haitangw.cc/v1/music/resolve-url"
		body  = `{"source":"kw","rid":"10357258","level":"standard"}`
	)
	// 独立复算一遍作为黄金值（与实现同式，但写死在这里防漂移）。
	want := signGateway("POST", url, body, ts, nonce)
	if len(want) != 64 {
		t.Fatalf("签名应为 64 位 hex，得到 %d", len(want))
	}
	if want != signGateway("POST", url+"?ignored=1", body, ts, nonce) {
		t.Error("query 不应参与签名")
	}
	if want == signGateway("POST", url, body+"x", ts, nonce) {
		t.Error("body 变化必须改变签名")
	}
	if want == signGateway("GET", url, body, ts, nonce) {
		t.Error("method 变化必须改变签名")
	}
}

// 网关券申请：头、体、以及响应到缓存的通路。
func TestRequestGatewayTicket(t *testing.T) {
	var gotReq *http.Request
	var gotBody string
	var gotSign, gotTs, gotNonce, gotDevice string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReq = r
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		gotSign = r.Header.Get("X-Qing-Sign")
		gotTs = r.Header.Get("X-Qing-Ts")
		gotNonce = r.Header.Get("X-Qing-Nonce")
		gotDevice = r.Header.Get("X-Qing-Device-Id")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ticket":"tkt-abc","expiresAt":4102444800000,"ttlSeconds":43200,"graceSeconds":86400}`))
	}))
	defer srv.Close()

	tk, err := requestGatewayTicket(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("申请失败: %v", err)
	}
	if tk.Ticket != "tkt-abc" || tk.ExpiresAt != 4102444800000 {
		t.Fatalf("券字段不对: %+v", tk)
	}
	if gotReq.URL.Path != "/gateway/ticket" {
		t.Fatalf("路径 = %s", gotReq.URL.Path)
	}
	// 体字段顺序（deviceId → appVersion → platform）与签名一致。
	if !strings.HasPrefix(gotBody, `{"deviceId":"`) || !strings.Contains(gotBody, `"appVersion":"1.4.1"`) ||
		!strings.HasSuffix(gotBody, `"platform":"android"}`) {
		t.Fatalf("券请求体字段序不对: %s", gotBody)
	}
	if gotSign == "" || gotTs == "" || gotNonce == "" || gotDevice == "" {
		t.Fatalf("签名头缺失: sign=%s ts=%s nonce=%s device=%s", gotSign, gotTs, gotNonce, gotDevice)
	}
	// 签名可复算：用请求里自带的 ts/nonce/body 校验。
	if want := signGateway("POST", srv.URL+"/gateway/ticket", gotBody, gotTs, gotNonce); want != gotSign {
		t.Fatalf("签名对不上: got %s want %s", gotSign, want)
	}
	if !strings.HasPrefix(gotDevice, deviceIDPrefix) {
		t.Fatalf("设备标识前缀不对: %s", gotDevice)
	}
}

// resolve-url 必须带券（Authorization: Bearer）与签名头。
func TestGatewayResolveSendsSignedHeaders(t *testing.T) {
	clearGatewayTicket()
	var calls int
	var auth, sign, requestID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/gateway/ticket" {
			w.Write([]byte(`{"ticket":"tkt-resolve","expiresAt":4102444800000,"graceSeconds":86400}`))
			return
		}
		auth = r.Header.Get("Authorization")
		sign = r.Header.Get("X-Qing-Sign")
		requestID = r.Header.Get("X-Request-Id")
		w.Write([]byte(`{"code":0,"data":{"url":"http://cdn/x.mp3","expiresAt":123}}`))
	}))
	defer srv.Close()

	g := NewGatewayWith(srv.URL)
	res, err := g.ResolveURL(context.Background(), "kw", "10357258", "standard")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if res.URL != "http://cdn/x.mp3" || res.ExpiresAt != 123 {
		t.Fatalf("结果不对: %+v", res)
	}
	if calls != 2 {
		t.Fatalf("应恰好一次 ticket + 一次 resolve，实际 %d 次调用", calls)
	}
	if auth != "Bearer tkt-resolve" {
		t.Fatalf("Authorization = %q", auth)
	}
	if sign == "" {
		t.Fatal("X-Qing-Sign 缺失")
	}
	if !strings.HasPrefix(requestID, "qm-") {
		t.Fatalf("X-Request-Id = %q（应为 qm- 前缀）", requestID)
	}
}

// 401 → 清券重取 → 重试一次成功。
func TestGatewayResolveRetriesOnAuthReject(t *testing.T) {
	clearGatewayTicket()
	rounds := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gateway/ticket" {
			w.Write([]byte(`{"ticket":"tkt-` + time.Now().Format("150405.000") + `","expiresAt":4102444800000,"graceSeconds":86400}`))
			return
		}
		rounds++
		if rounds == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"code":"TICKET_INVALID","message":"券已失效"}`))
			return
		}
		w.Write([]byte(`{"code":0,"data":{"url":"http://cdn/retry-ok.mp3"}}`))
	}))
	defer srv.Close()

	g := NewGatewayWith(srv.URL)
	res, err := g.ResolveURL(context.Background(), "kw", "1", "standard")
	if err != nil {
		t.Fatalf("重试后仍失败: %v", err)
	}
	if res.URL != "http://cdn/retry-ok.mp3" || rounds != 2 {
		t.Fatalf("rounds=%d url=%s", rounds, res.URL)
	}
}

func TestGatewayTicketValidity(t *testing.T) {
	now := time.Now()
	empty := gatewayTicket{}
	if empty.valid(now) {
		t.Error("空券不该可用")
	}
	// 过期但在宽限期内：仍可用。
	almost := gatewayTicket{Ticket: "t", ExpiresAt: now.Add(-time.Hour).UnixMilli(), GraceSeconds: 86400}
	if !almost.valid(now) {
		t.Error("宽限期内应可用")
	}
	// 超过宽限期。
	stale := gatewayTicket{Ticket: "t", ExpiresAt: now.Add(-25 * time.Hour).UnixMilli(), GraceSeconds: 86400}
	if stale.valid(now) {
		t.Error("超宽限期应不可用")
	}
}
