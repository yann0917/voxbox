package qingmusic

// 汽水音乐搜索：把关键词变成 rid。
//
// 播放/下载不在这里——汽水直链由解析网关服务端解析（resolve-url source=qs）。
//
// 请求形态：
//
//	GET https://api.qishui.com/luna/search/track?<设备指纹>&_rticket=<ms>&q=…&cursor=…&count=20&aid=386088
//	编码用 JS 的 encodeURIComponent 语义（空格 %20 而非 +，星号等不转义），
//	参数顺序按本文件各表的书写序。
//	头：User-Agent com.luna.music/… + content-type application/json
//
// 响应 {status_code:0, data:[{items:[{entity:{track_wrapper:{track}}}, …]}]}。
//
// 已知限制：字节侧对该端点做风控，指纹被拒时返回 200 + 空体——此时按
// 上游错误处理，不影响其他音源。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// QsSearchAPI 与 music.json lines[].searchApi 对应的名字。
const QsSearchAPI = "searchQsMusic"

// qsAPIBase 是 var：与 Searcher.Endpoints 同理，httptest 离线测试要能顶掉真实端点。
var (
	qsAPIBase   = "https://api.qishui.com/luna"
	qsSearchURI = "/search/track"
	qsPageSize  = 20
	qsAid       = "386088"
)

// 指纹里的设备标识（静态值）。
const (
	qsDeviceID = "2204957404565290"
	qsIID      = "2204957404569386"
	qsCDID     = "46556f98-1720-4248-83da-62b74b60b46a"
)

// qsUserAgent 请求头 UA。
const qsUserAgent = "com.luna.music/100198030 (Linux; U; Android 15; zh_CN_#Hans; ABR-AL80; Build/V417IR;tt-ok/3.12.13.19)"

// qsDeviceParams 设备指纹，顺序敏感。其中 diversion_category_level_one/two
// 是预编码值，序列化时会再编码一次 '%'（上游同款行为）。
var qsDeviceParams = [][2]string{
	{"device_platform", "android"},
	{"os", "android"},
	{"ssmix", "a"},
	{"cdid", qsCDID},
	{"channel", "xiaomi_8478_64"},
	{"aid", "8478"},
	{"app_name", "luna"},
	{"version_code", "100198030"},
	{"version_name", "19.8.0"},
	{"manifest_version_code", "100198030"},
	{"update_version_code", "100198030"},
	{"resolution", "1080*1920"},
	{"dpi", "480"},
	{"device_type", "ABR-AL80"},
	{"device_brand", "HUAWEI"},
	{"language", "zh"},
	{"os_api", "35"},
	{"os_version", "15"},
	{"ac", "wifi"},
	{"device_model", "ABR-AL80"},
	{"save_power", "0"},
	{"font_size", "1.00"},
	{"luna_first_launch_apk_type", "normal_apk"},
	{"diversion_channel_name", "xiaomi_8478_64"},
	{"is_car_play", "0"},
	{"battery", "0.99"},
	{"network_speed", "10156"},
	{"hybrid_version_code", "100198030"},
	{"tz_name", "Asia/Shanghai"},
	{"tz_offset", "28800"},
	{"luna_register_time", "1784311292"},
	{"diversion_category_level_two", "Xiaomi%E5%95%86%E5%BA%97-%E8%87%AA%E7%84%B6"},
	{"package", "com.luna.music"},
	{"charge", "0"},
	{"luna_apk_type", "normal_apk"},
	{"output_device_type", "Phone"},
	{"volume", "1.00"},
	{"brightness", "0.08"},
	{"need_personal_recommend", "1"},
	{"is_teen_mode", "0"},
	{"sim_region", "cn"},
	{"diversion_category_level_one", "%E5%8E%82%E5%95%86%E5%95%86%E5%BA%97-%E8%87%AA%E7%84%B6"},
	{"android_device_type", "default"},
	{"iid", qsIID},
	{"device_id", qsDeviceID},
}

// encodeURIComponent 按 JS 语义编码：A-Za-z0-9 与 -_.!~*'() 不转义。
func encodeURIComponent(s string) string {
	const safe = "-_.!~*'()"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case strings.IndexByte(safe, c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return b.String()
}

// qsSearchQuery 构造完整 query（设备指纹 → _rticket → 业务参数，顺序敏感）。
// page 从 1 起；cursor = (page-1)*20。
func qsSearchQuery(keyword string, page int, now time.Time) string {
	pairs := make([][2]string, 0, len(qsDeviceParams)+5)
	pairs = append(pairs, qsDeviceParams...)
	pairs = append(pairs,
		[2]string{"_rticket", strconv.FormatInt(now.UnixMilli(), 10)},
		[2]string{"q", keyword},
		[2]string{"cursor", strconv.Itoa((page - 1) * qsPageSize)},
		[2]string{"count", strconv.Itoa(qsPageSize)},
		[2]string{"aid", qsAid},
	)
	parts := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		parts = append(parts, encodeURIComponent(kv[0])+"="+encodeURIComponent(kv[1]))
	}
	return strings.Join(parts, "&")
}

// qsSearchURL 完整请求 URL。
func qsSearchURL(keyword string, page int, now time.Time) string {
	return qsAPIBase + qsSearchURI + "?" + qsSearchQuery(keyword, page, now)
}

// errQsBlocked 上游风控软拦（HTTP 200 + 空 body）时返回的业务错误。
// 空响应多为瞬态，searchQs 会据此重试一次。
var errQsBlocked = errors.New("qingmusic: 汽水音乐搜索暂时不可用，请稍后重试")

// searchQsMusic 汽水搜索实现；空关键词不发请求（返回空结果）。
func (s *Searcher) searchQs(ctx context.Context, keyword string, page int) ([]Track, error) {
	if strings.TrimSpace(keyword) == "" {
		return nil, nil
	}
	// 风控软拦（200+空体）多为瞬态：命中后重建请求（换新 _rticket）再试一次。
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, qsSearchURL(keyword, page, time.Now()), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", qsUserAgent)
		req.Header.Set("content-type", "application/json; charset=UTF-8")
		// Accept-Encoding 不显式设：Go Transport 会自动带 gzip 并透明解压。

		body, err := s.do(ctx, req)
		if err != nil {
			return nil, err
		}
		tracks, err := parseQsSearchResponse(body)
		if err == nil || attempt > 0 || !errors.Is(err, errQsBlocked) || ctx.Err() != nil {
			return tracks, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
	}
}

// qsSearchWire 汽水搜索响应的线上结构。
type qsSearchWire struct {
	StatusCode int             `json:"status_code"`
	StatusMsg  string          `json:"status_msg"`
	Message    string          `json:"message"`
	Data       json.RawMessage `json:"data"`
}

// qsGroup 汽水搜索响应的一组结果（data[] 元素）。
type qsGroup struct {
	HasMore bool            `json:"has_more"`
	Items   []qsSearchItem  `json:"items"`
	Extra   json.RawMessage `json:"extra"`
}

// qsSearchItem items[] 元素：track 藏在 entity 里，路径不止一条。
type qsSearchItem struct {
	Entity *qsEntity `json:"entity"`
	Track  *qsTrack  `json:"track"`
}

type qsEntity struct {
	Track       *qsTrack `json:"track"`
	TrackStruct *struct {
		Track *qsTrack `json:"track"`
	} `json:"track_wrapper"`
}

type qsTrack struct {
	ID       json.Number `json:"id"`
	Name     string      `json:"name"`
	Title    string      `json:"title"`
	Duration json.Number `json:"duration"`
	DurMs    json.Number `json:"duration_ms"`
	Artists  []struct {
		Name string `json:"name"`
	} `json:"artists"`
	AuthorInfo *struct {
		Name string `json:"name"`
	} `json:"author_info"`
	Album *struct {
		Name     string `json:"name"`
		URLCover string `json:"url_cover"`
	} `json:"album"`
	CoverURL string `json:"cover_url"`
}

// trackOf 取出 track 对象，兼容三条存放路径：
// entity.track_wrapper.track → entity.track → item.track。
func (it qsSearchItem) trackOf() *qsTrack {
	if it.Entity != nil {
		if it.Entity.TrackStruct != nil && it.Entity.TrackStruct.Track != nil {
			return it.Entity.TrackStruct.Track
		}
		if it.Entity.Track != nil {
			return it.Entity.Track
		}
	}
	return it.Track
}

// parseQsSearchResponse 线上结构 → Track 列表。
func parseQsSearchResponse(body []byte) ([]Track, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		// 上游风控的软拦形态：HTTP 200 + 空 body。按业务失败报，
		// 而不是落到 JSON 解析错误里误导排查。
		return nil, errQsBlocked
	}
	var wire qsSearchWire
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("qingmusic: qs 响应解析失败: %w", err)
	}
	if wire.StatusCode != 0 {
		msg := wire.StatusMsg
		if msg == "" {
			msg = wire.Message
		}
		if msg == "" {
			msg = "汽水音乐搜索失败"
		}
		return nil, fmt.Errorf("qingmusic: %s", msg)
	}
	// data 是 [{items:[…]}, …]，也兼容 data 直接是 items 数组的形态，两种都收。
	var groups []qsGroup
	if err := json.Unmarshal(wire.Data, &groups); err != nil {
		// data 直接就是 items 数组
		var items []qsSearchItem
		if err2 := json.Unmarshal(wire.Data, &items); err2 != nil {
			return nil, fmt.Errorf("qingmusic: qs 响应解析失败: %w", err)
		}
		return qsItemsToTracks(items), nil
	}
	var all []qsSearchItem
	for _, g := range groups {
		all = append(all, g.Items...)
	}
	return qsItemsToTracks(all), nil
}

func qsItemsToTracks(items []qsSearchItem) []Track {
	tracks := make([]Track, 0, len(items))
	for _, it := range items {
		tr := it.trackOf()
		if tr == nil {
			continue
		}
		rid := tr.ID.String()
		if rid == "" || rid == "0" {
			continue
		}
		track := Track{
			Source: SourceQs,
			Rid:    rid,
			Name:   tr.Name,
			Album:  qsAlbumName(tr),
			Pic:    qsPic(tr),
		}
		if track.Name == "" {
			track.Name = tr.Title
		}
		track.Artist = qsArtists(tr)
		// json.Number.Float64 返回 (float64, error)，用 num() 统一兜。
		if d, ok := num(tr.Duration); ok && d > 0 {
			track.Duration = int64(d)
		} else if d, ok := num(tr.DurMs); ok {
			track.Duration = int64(d)
		}
		tracks = append(tracks, track)
	}
	return tracks
}

func qsAlbumName(tr *qsTrack) string {
	if tr.Album != nil {
		return tr.Album.Name
	}
	return ""
}

func qsArtists(tr *qsTrack) string {
	parts := make([]string, 0, len(tr.Artists))
	for _, a := range tr.Artists {
		if a.Name != "" {
			parts = append(parts, a.Name)
		}
	}
	if len(parts) == 0 && tr.AuthorInfo != nil && tr.AuthorInfo.Name != "" {
		parts = append(parts, tr.AuthorInfo.Name)
	}
	return strings.Join(parts, "、")
}

func qsPic(tr *qsTrack) string {
	if tr.Album != nil && tr.Album.URLCover != "" {
		return tr.Album.URLCover
	}
	return tr.CoverURL
}
