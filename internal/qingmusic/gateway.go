package qingmusic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Gateway 是音乐解析网关客户端（对应内置的「服务线路」）。
//
//	POST {baseUrl}/gateway/ticket      → 申请网关券
//	POST {baseUrl}/music/resolve-url   → 拿播放直链（带签名头 + 券）
//	GET  {baseUrl}/music/health        → music-gateway 健康检查
//	GET  {baseUrl}/health              → auth 后端健康检查（同一主机）
type Gateway struct {
	BaseURL string
	HTTP    *http.Client

	// ticket 当前实例持有的券（进程级缓存见 ticket.go；这里只是避免每请求都读锁）。
	ticket string
	// retryOnAuth 券被拒（401）时清缓存重取再试一次；只试一次。
	retryOnAuth bool
}

// RequestID 生成 X-Request-Id（qm- 前缀随机串）。
func RequestID() string {
	return "qm-" + nonceHex()[:8] + "-" + nonceHex()[:12]
}

// NewGateway 默认用主线路。
func NewGateway() *Gateway {
	return &Gateway{BaseURL: ServiceLines[0].BaseURL, HTTP: NewHTTPClient(15 * time.Second), retryOnAuth: true}
}

// NewGatewayWith 指定线路（baseURL 传 ServiceLines[i].BaseURL）。
func NewGatewayWith(baseURL string) *Gateway {
	return &Gateway{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: NewHTTPClient(15 * time.Second), retryOnAuth: true}
}

// Health 探测线路：GET {base}/music/health
func (g *Gateway) Health(ctx context.Context) (map[string]any, error) {
	return g.getJSON(ctx, MusicHealthPath)
}

// AuthHealth 探测账号后端：GET {base}/health
func (g *Gateway) AuthHealth(ctx context.Context) (map[string]any, error) {
	return g.getJSON(ctx, AuthHealthPath)
}

func (g *Gateway) getJSON(ctx context.Context, path string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := g.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &GatewayError{Code: "GATEWAY_TIMEOUT", Message: "播放地址解析超时"}
		}
		return nil, &GatewayError{Code: "NETWORK_UNREACHABLE", Message: "无法连接播放地址解析服务", HTTPStatus: 0}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &GatewayError{Code: "INVALID_GATEWAY_RESPONSE", Message: "解析服务返回了无效数据", HTTPStatus: res.StatusCode}
	}
	return out, nil
}

// ResolveURL 换真实播放直链。
//
//	POST {baseUrl}/music/resolve-url
//	Content-Type: application/json
//	Accept: application/json
//	X-Request-Id: {requestId}
//	X-Qing-*: 网关签名头八件套（见 ticket.go）
//	Authorization: Bearer <网关券>
//	{"source":"kg","rid":"...","level":"lossless"}
func (g *Gateway) ResolveURL(ctx context.Context, source, rid, level string) (*Resolved, error) {
	if level == "" {
		level = LevelStandard
	}
	r, err := g.resolve(ctx, source, rid, level)
	if err == nil {
		return r, nil
	}
	// 券被服务端拒绝（过期/吊销）→ 清缓存重取一张，再试一次。
	var ge *GatewayError
	if g.retryOnAuth && errors.As(err, &ge) && ge.HTTPStatus == http.StatusUnauthorized {
		g.retryOnAuth = false
		clearGatewayTicket()
		return g.resolve(ctx, source, rid, level)
	}
	return nil, err
}

func (g *Gateway) resolve(ctx context.Context, source, rid, level string) (*Resolved, error) {
	t, err := ensureGatewayTicket(ctx, g.HTTP, g.BaseURL)
	if err != nil {
		return nil, err
	}
	g.ticket = t.Ticket
	requestID := RequestID()
	body, err := marshalNoEscape(resolveRequest{Source: source, Rid: rid, Level: level})
	if err != nil {
		return nil, err
	}
	url := g.BaseURL + ResolvePath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Request-Id", requestID)
	signed, err := gatewaySignedHeaders(http.MethodPost, url, string(body), "")
	if err != nil {
		return nil, err
	}
	for k, vs := range signed {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if g.ticket != "" {
		req.Header.Set("Authorization", "Bearer "+g.ticket)
	}

	res, err := g.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &GatewayError{Code: "GATEWAY_TIMEOUT", Message: "播放地址解析超时"}
		}
		return nil, &GatewayError{Code: "NETWORK_UNREACHABLE", Message: "无法连接播放地址解析服务"}
	}
	defer res.Body.Close()

	traceID := res.Header.Get("x-trace-id")
	if traceID == "" {
		traceID = requestID
	}

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, &GatewayError{Code: "GATEWAY_REQUEST_FAILED", Message: "播放地址解析响应读取失败", TraceID: traceID, HTTPStatus: res.StatusCode}
	}

	var out resolveResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &GatewayError{Code: "INVALID_GATEWAY_RESPONSE", Message: "解析服务返回了无效数据", TraceID: traceID, HTTPStatus: res.StatusCode}
	}
	if out.TraceID != "" {
		traceID = out.TraceID
	}

	codeOK := codeIsOK(out.Code)
	if res.StatusCode < 200 || res.StatusCode >= 300 || !codeOK {
		msg := "播放地址解析失败"
		if out.Error != nil && out.Error.Message != "" {
			msg = out.Error.Message
		}
		return nil, &GatewayError{Code: "GATEWAY_REQUEST_FAILED", Message: msg, TraceID: traceID, HTTPStatus: res.StatusCode}
	}

	if out.Data == nil || out.Data.URL == "" {
		return nil, &GatewayError{Code: "INVALID_GATEWAY_RESPONSE", Message: "解析服务未返回播放地址", TraceID: traceID, HTTPStatus: res.StatusCode}
	}

	r := &Resolved{
		URL:             out.Data.URL,
		Headers:         out.Data.Headers,
		PlaybackHeaders: out.Data.PlaybackHeaders,
		TraceID:         traceID,
	}
	if n, err := strconv.ParseInt(out.Data.ExpiresAt.String(), 10, 64); err == nil {
		r.ExpiresAt = n
	}
	return r, nil
}

// PickFastestLine 并发探测所有线路，返回第一个健康的（失败则返回主线路）。
func PickFastestLine(ctx context.Context) (ServiceLine, error) {
	type result struct {
		line ServiceLine
		err  error
	}
	ch := make(chan result, len(ServiceLines))
	for _, l := range ServiceLines {
		go func(l ServiceLine) {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, err := NewGatewayWith(l.BaseURL).Health(c)
			ch <- result{l, err}
		}(l)
	}
	var lastErr error
	for i := 0; i < len(ServiceLines); i++ {
		r := <-ch
		if r.err == nil {
			return r.line, nil
		}
		lastErr = r.err
	}
	return ServiceLines[0], lastErr
}
