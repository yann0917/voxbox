// 网关请求签名与网关券。
//
// /music/resolve-url 要求签名头 + 网关券，缺任一会返回
// {"code":"APP_UPGRADE_REQUIRED","reason":"sign:missing ticket:missing"}：
//
//	签名消息 = [appId, ts, nonce, METHOD, extractSignaturePath(url), sha256hex(body)].join("\n")
//	X-Qing-Sign = HMAC-SHA256(消息, 签名密钥) hex
//	券 = POST {base}/gateway/ticket  {"deviceId","appVersion","platform"} → {ticket, expiresAt, graceSeconds}
//	Authorization: Bearer <ticket>（券可用时）
package qingmusic

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// marshalNoEscape 与 JS JSON.stringify 对齐（不转义 HTML 字符）。
// 请求体原文参与签名（sha256），多转义一个字符签名就对不上。
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// Encode 会补一个换行，签名与传输都不要它。
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// 网关侧的固定标识（appId / 版本 / 包名 / 签名密钥）。
const (
	gatewayAppID    = "qingmusic-android"
	gatewaySecret   = "qm-gw-7c1f4e9a2b8d5360e1a7c4f9b2d8036c"
	gatewayAppVer   = "1.4.1"
	gatewayVerCode  = "25"
	gatewayAppPkg   = "com.qingmusic.changqing"
	ticketPath      = "/gateway/ticket"
	ticketPlatform  = "android"
	deviceIDPrefix  = "qingmusic-android-"
	ticketFetchTTL  = 15 * time.Second
	graceSecondsKey = 86400 // 默认宽限期
)

// extractSignaturePath 取 URL 的 path 部分（签名只认 path，不带 scheme/host/参数）。
//
//	https://host/v1/music/resolve-url?a=1#x → /v1/music/resolve-url
//	无 path（纯主机名）返回 ""。
func extractSignaturePath(rawURL string) string {
	s := rawURL
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	i := strings.Index(s, "/")
	if i < 0 {
		return ""
	}
	s = s[i:]
	if h := strings.Index(s, "#"); h >= 0 {
		s = s[:h]
	}
	if q := strings.Index(s, "?"); q >= 0 {
		s = s[:q]
	}
	return s
}

// nonceHex 生成 32 位随机 hex。
func nonceHex() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x%s", time.Now().UnixNano(), strings.Repeat("0", 16))[:32]
	}
	return hex.EncodeToString(b)
}

// sha256Hex 对请求体原文取 SHA-256。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// signGateway 签名计算：六段 join('\n') 后 HMAC-SHA256。
func signGateway(method, rawURL, body, ts, nonce string) string {
	parts := []string{
		gatewayAppID,
		ts,
		nonce,
		strings.ToUpper(method),
		extractSignaturePath(rawURL),
		sha256Hex(body),
	}
	mac := hmac.New(sha256.New, []byte(gatewaySecret))
	mac.Write([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(mac.Sum(nil))
}

// gatewaySignedHeaders 构造带签名的请求头集合。
func gatewaySignedHeaders(method, rawURL, body string, deviceID string) (http.Header, error) {
	if deviceID == "" {
		var err error
		deviceID, err = getOrCreateDeviceID()
		if err != nil {
			return nil, err
		}
	}
	ts := fmt.Sprintf("%d", time.Now().UnixMilli())
	nonce := nonceHex()
	h := http.Header{}
	h.Set("X-Qing-App-Id", gatewayAppID)
	h.Set("X-Qing-App-Version", gatewayAppVer)
	h.Set("X-Qing-App-Version-Code", gatewayVerCode)
	h.Set("X-Qing-App-Package", gatewayAppPkg)
	h.Set("X-Qing-Device-Id", deviceID)
	h.Set("X-Qing-Ts", ts)
	h.Set("X-Qing-Nonce", nonce)
	h.Set("X-Qing-Sign", signGateway(method, rawURL, body, ts, nonce))
	return h, nil
}

// ---------------------------------------------------------------- 设备标识

// deviceIDPath 持久化位置（与音源配置同目录）。空表示进程内存态。
func deviceIDPath() string {
	if p := os.Getenv("QM_CONFIG"); p != "" {
		return filepath.Join(filepath.Dir(p), "device-id")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "qingmusic", "device-id")
}

var (
	deviceIDOnce  sync.Once
	deviceIDValue string
)

// getOrCreateDeviceID 持久设备标识，格式 qingmusic-android-<32hex>。
// 首次生成后落盘（路径见 deviceIDPath）；落盘失败用进程内存态兜底。
func getOrCreateDeviceID() (string, error) {
	deviceIDOnce.Do(func() {
		if p := deviceIDPath(); p != "" {
			if data, err := os.ReadFile(p); err == nil {
				if s := strings.TrimSpace(string(data)); s != "" {
					deviceIDValue = s
					return
				}
			}
		}
		b := make([]byte, 16)
		if _, err := rand.Read(b); err == nil {
			deviceIDValue = deviceIDPrefix + hex.EncodeToString(b)
		} else {
			deviceIDValue = deviceIDPrefix + fmt.Sprintf("%x%d", time.Now().UnixNano(), os.Getpid())
			if len(deviceIDValue) > len(deviceIDPrefix)+32 {
				deviceIDValue = deviceIDValue[:len(deviceIDPrefix)+32]
			}
		}
		if p := deviceIDPath(); p != "" {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				_ = os.WriteFile(p, []byte(deviceIDValue), 0o600)
			}
		}
	})
	if deviceIDValue == "" {
		return "", fmt.Errorf("qingmusic: 设备标识生成失败")
	}
	return deviceIDValue, nil
}

// ---------------------------------------------------------------- 网关券

// gatewayTicket 一张网关券。
type gatewayTicket struct {
	Ticket       string
	ExpiresAt    int64 // 毫秒
	GraceSeconds int64
}

// valid 券是否仍可随请求带上：ticket 非空 && expiresAt > 0 &&
// now <= expiresAt + grace*1000（宽限期内继续用）。
func (t gatewayTicket) valid(now time.Time) bool {
	if t.Ticket == "" || t.ExpiresAt <= 0 {
		return false
	}
	grace := t.GraceSeconds
	if grace <= 0 {
		grace = graceSecondsKey
	}
	return !now.After(time.UnixMilli(t.ExpiresAt).Add(time.Duration(grace) * time.Second))
}

// ticketCache 进程级共享：一个进程一张券。
var ticketCache struct {
	sync.Mutex
	ticket gatewayTicket
}

func cachedGatewayTicket() gatewayTicket {
	ticketCache.Lock()
	defer ticketCache.Unlock()
	return ticketCache.ticket
}

func saveGatewayTicket(t gatewayTicket) {
	ticketCache.Lock()
	ticketCache.ticket = t
	ticketCache.Unlock()
}

// clearGatewayTicket 清缓存（券被拒后重取前调用）。
func clearGatewayTicket() {
	ticketCache.Lock()
	ticketCache.ticket = gatewayTicket{}
	ticketCache.Unlock()
}

type ticketRequest struct {
	DeviceID   string `json:"deviceId"`
	AppVersion string `json:"appVersion"`
	Platform   string `json:"platform"`
}

type ticketResponse struct {
	Code         *json.RawMessage `json:"code"`
	Ticket       string           `json:"ticket"`
	ExpiresAt    json.Number      `json:"expiresAt"`
	TTLSeconds   json.Number      `json:"ttlSeconds"`
	GraceSeconds json.Number      `json:"graceSeconds"`
	Message      string           `json:"message"`
	Error        *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// requestGatewayTicket 申请网关券。
//
//	POST {base}/gateway/ticket
//	body: {"deviceId","appVersion","platform"}
//	头:    网关签名头（无 Authorization）
func requestGatewayTicket(ctx context.Context, httpc *http.Client, baseURL string) (gatewayTicket, error) {
	deviceID, err := getOrCreateDeviceID()
	if err != nil {
		return gatewayTicket{}, err
	}
	body, err := marshalNoEscape(ticketRequest{DeviceID: deviceID, AppVersion: gatewayAppVer, Platform: ticketPlatform})
	if err != nil {
		return gatewayTicket{}, err
	}
	url := strings.TrimRight(baseURL, "/") + ticketPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return gatewayTicket{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	headers, err := gatewaySignedHeaders(http.MethodPost, url, string(body), deviceID)
	if err != nil {
		return gatewayTicket{}, err
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}

	if httpc == nil {
		httpc = NewHTTPClient(ticketFetchTTL)
	}
	res, err := httpc.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return gatewayTicket{}, &GatewayError{Code: "GATEWAY_TIMEOUT", Message: "网关券申请超时"}
		}
		return gatewayTicket{}, &GatewayError{Code: "NETWORK_UNREACHABLE", Message: "无法连接网关券服务"}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return gatewayTicket{}, &GatewayError{Code: "GATEWAY_REQUEST_FAILED", Message: "网关券响应读取失败", HTTPStatus: res.StatusCode}
	}
	var out ticketResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return gatewayTicket{}, &GatewayError{Code: "INVALID_GATEWAY_RESPONSE", Message: "网关券返回了无效数据", HTTPStatus: res.StatusCode}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 || !codeIsOK(out.Code) {
		msg := "网关券申请失败"
		if out.Message != "" {
			msg = out.Message
		} else if out.Error != nil && out.Error.Message != "" {
			msg = out.Error.Message
		}
		return gatewayTicket{}, &GatewayError{Code: "GATEWAY_REQUEST_FAILED", Message: msg, HTTPStatus: res.StatusCode}
	}
	if out.Ticket == "" {
		return gatewayTicket{}, &GatewayError{Code: "INVALID_GATEWAY_RESPONSE", Message: "网关券服务未返回券", HTTPStatus: res.StatusCode}
	}
	t := gatewayTicket{Ticket: out.Ticket}
	if n, err := out.ExpiresAt.Int64(); err == nil {
		t.ExpiresAt = n
	}
	if n, err := out.GraceSeconds.Int64(); err == nil && n > 0 {
		t.GraceSeconds = n
	}
	return t, nil
}

// codeIsOK 响应里的 code 校验（缺省、0、"0" 都算成功）。
func codeIsOK(raw *json.RawMessage) bool {
	if raw == nil {
		return true
	}
	s := strings.Trim(string(*raw), `"`)
	return s == "" || s == "0"
}

// ensureGatewayTicket 取一张可用券：缓存有效直接用；失效就重取并回存。
// 申请失败时返回错误（调用方据此给出可读的失败信息）。
func ensureGatewayTicket(ctx context.Context, httpc *http.Client, baseURL string) (gatewayTicket, error) {
	if t := cachedGatewayTicket(); t.valid(time.Now()) {
		return t, nil
	}
	t, err := requestGatewayTicket(ctx, httpc, baseURL)
	if err != nil {
		return gatewayTicket{}, err
	}
	saveGatewayTicket(t)
	return t, nil
}
