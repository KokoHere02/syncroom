package bilibili

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

const zzDefaultBrowserUA = defaultPublicSearchUA

func (c *Client) Resolve(ctx context.Context, reference Reference) (ResolvedMedia, error) {
	reference.BVID = normalizeBV(reference.BVID)
	if reference.BVID == "" {
		return ResolvedMedia{}, invalidURL("视频 BV 号无效")
	}
	if reference.Page < 1 || reference.Page > maximumBVPage {
		return ResolvedMedia{}, invalidURL("视频分 P 必须是 1 到 10000 的整数")
	}
	started := time.Now()
	key := reference.BVID + "|p=" + strconvItoa(reference.Page)
	nowMS := c.nowMS()
	if cached, ok := c.cache.get(key, nowMS); ok && cached.ExpiresAtMS-c.refreshMargin.Milliseconds() > nowMS {
		return cached, nil
	}
	lockValue, _ := c.resolveLocks.LoadOrStore(key, &sync.Mutex{})
	lock := lockValue.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
	nowMS = c.nowMS()
	if cached, ok := c.cache.get(key, nowMS); ok && cached.ExpiresAtMS-c.refreshMargin.Milliseconds() > nowMS {
		return cached, nil
	}
	media, err := c.resolveRemote(ctx, reference, nowMS)
	if err != nil {
		slog.Warn("bilibili resolve failed",
			"bvid", reference.BVID, "page", reference.Page, "status", statusOf(err),
			"latency_ms", time.Since(started).Milliseconds(), "error_type", errorKind(err))
		return ResolvedMedia{}, err
	}
	c.cache.put(key, media, media.ExpiresAtMS)
	slog.Info("bilibili resolved",
		"bvid", reference.BVID, "page", reference.Page, "status", 200,
		"latency_ms", time.Since(started).Milliseconds(), "delivery", media.Delivery)
	return media, nil
}

func strconvItoa(value int) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[position:])
}

func statusOf(err error) int {
	if typed, ok := AsError(err); ok {
		return typed.Status
	}
	return 502
}

func (c *Client) resolveRemote(ctx context.Context, reference Reference, nowMS int64) (ResolvedMedia, error) {
	target := (&url.URL{
		Scheme: "https", Host: "www.bilibili.com",
		Path: "/video/" + reference.BVID, RawQuery: "p=" + strconvItoa(reference.Page),
	}).String()
	root, err := c.callYaohu(ctx, c.resolvePath, url.Values{"url": {target}})
	if err != nil {
		return ResolvedMedia{}, err
	}
	data := mapValue(root["data"])
	if text, ok := root["data"].(string); ok {
		var decoded any
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		if decoder.Decode(&decoded) == nil {
			data = mapValue(decoded)
		}
	}
	if len(data) == 0 {
		data = root
	}
	if value, ok := data["data"]; ok {
		if nested := mapValue(value); len(nested) > 0 {
			data = nested
		}
	}
	if headersRequired(data) || headersRequired(root) {
		return ResolvedMedia{}, newError(KindUnsupported, "BILIBILI_HEADERS_REQUIRED",
			"该视频直链需要额外请求头或登录凭据，当前版本不绕过此类限制", 422)
	}
	selected, ok := selectPlayableURL(data, reference.Page)
	if !ok {
		return ResolvedMedia{}, unsupported("")
	}
	expiresAt, expiryErr := resolveExpiry(data, root, nowMS, c.linkTTL)
	if expiryErr != nil {
		return ResolvedMedia{}, expiryErr
	}
	item := searchRecord(data)
	media := ResolvedMedia{
		BVID: reference.BVID, Page: reference.Page,
		Title: item.Title, Description: item.Description, Author: item.Author, CoverURL: item.CoverURL,
		DurationMS: item.DurationMS, Parts: parseParts(data),
		Delivery: selected.delivery, URL: selected.url,
		QualityLabel: qualityLabel(data, selected.url), ExpiresAtMS: expiresAt, HeadersRequired: false,
	}
	if media.Title == "" {
		media.Title = firstText(root, "title", "name")
	}
	return media, nil
}

func resolveExpiry(data, root map[string]any, nowMS int64, fallbackTTL time.Duration) (int64, error) {
	explicit := int64(0)
	for _, container := range []map[string]any{data, root} {
		for _, key := range []string{"expires_at_ms", "expire_at_ms", "expiresAtMs"} {
			if value := intByKeys(container, key); value > 0 {
				explicit = value
			}
		}
	}
	if explicit == 0 {
		for _, container := range []map[string]any{data, root} {
			for _, key := range []string{"expires_at", "expire_at", "expire", "deadline"} {
				if value := intByKeys(container, key); value > 0 {
					if value < 1_000_000_000_000 {
						explicit = value * 1000
					} else {
						explicit = value
					}
				}
			}
		}
	}
	if explicit == 0 {
		for _, container := range []map[string]any{data, root} {
			for _, key := range []string{"expires_in", "ttl", "expire_seconds"} {
				if value := intByKeys(container, key); value > 0 {
					explicit = nowMS + value*1000
				}
			}
		}
	}
	maximum := nowMS + int64((6*time.Hour)/time.Millisecond)
	if explicit == 0 {
		explicit = nowMS + fallbackTTL.Milliseconds()
	}
	if explicit <= nowMS+1000 {
		return 0, newError(KindUnsupported, "BILIBILI_MEDIA_EXPIRED",
			"哔哩哔哩解析服务返回的播放地址已过期，请重新解析", 422)
	}
	if explicit > maximum {
		explicit = maximum
	}
	return explicit, nil
}

func headersRequired(data map[string]any) bool {
	for _, key := range []string{"headers_required", "header_required", "need_headers", "need_cookie", "cookie_required"} {
		if boolValue(data[key]) {
			return true
		}
	}
	for _, key := range []string{"headers", "request_headers"} {
		if headers := mapValue(data[key]); len(headers) > 0 {
			return true
		}
	}
	return false
}

type mediaCandidate struct {
	url      string
	delivery string
}

func selectPlayableURL(data map[string]any, page int) (mediaCandidate, bool) {
	if records := playablePageRecords(data); len(records) > 0 {
		for index, record := range records {
			recordPage := int(intByKeys(record, "page", "page_no", "index", "episode"))
			if recordPage <= 0 {
				recordPage = index + 1
			}
			if recordPage == page {
				return selectPlayableMedia(record)
			}
		}
		return mediaCandidate{}, false
	}
	return selectPlayableMedia(data)
}

func playablePageRecords(data map[string]any) []map[string]any {
	for _, key := range []string{"videos", "parts", "pages", "episodes"} {
		records := recordsFromAny(data[key], 0)
		if len(records) == 0 {
			continue
		}
		if key == "videos" {
			return records
		}
		for _, record := range records {
			if _, ok := selectPlayableMedia(record); ok {
				return records
			}
		}
	}
	return nil
}

func selectPlayableMedia(data map[string]any) (mediaCandidate, bool) {
	candidates := make([]mediaCandidate, 0, 8)
	collectMediaCandidates(data, "", 0, &candidates)
	var mp4, hls mediaCandidate
	for _, candidate := range candidates {
		normalized, delivery, ok := validateMediaURL(candidate.url)
		if !ok {
			continue
		}
		if candidate.delivery != "" && candidate.delivery != delivery {
			if candidate.delivery == "dash" {
				continue
			}
		}
		item := mediaCandidate{url: normalized, delivery: delivery}
		if delivery == DeliveryMP4 && mp4.url == "" {
			mp4 = item
		}
		if delivery == DeliveryHLS && hls.url == "" {
			hls = item
		}
	}
	if mp4.url != "" {
		return mp4, true
	}
	if hls.url != "" {
		return hls, true
	}
	return mediaCandidate{}, false
}

func collectMediaCandidates(value any, key string, depth int, out *[]mediaCandidate) {
	if depth > 10 || len(*out) >= 256 {
		return
	}
	switch item := value.(type) {
	case map[string]any:
		for childKey, child := range item {
			lower := strings.ToLower(childKey)
			if lower == "headers" || lower == "request_headers" || lower == "cookie" || lower == "cookies" {
				continue
			}
			collectMediaCandidates(child, lower, depth+1, out)
		}
	case []any:
		for _, child := range item {
			collectMediaCandidates(child, key, depth+1, out)
		}
	case string:
		text := strings.TrimSpace(item)
		if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			var decoded any
			decoder := json.NewDecoder(strings.NewReader(text))
			decoder.UseNumber()
			if decoder.Decode(&decoded) == nil {
				collectMediaCandidates(decoded, key, depth+1, out)
				return
			}
		}
		hint := mediaKeyHint(key)
		if hint == "dash" {
			return
		}
		if strings.Contains(text, "://") || strings.HasPrefix(text, "//") {
			if hint == "" && !looksLikeMediaPath(text) {
				return
			}
			*out = append(*out, mediaCandidate{url: text, delivery: hint})
		}
	}
}

func mediaKeyHint(key string) string {
	lower := strings.ToLower(key)
	switch {
	case strings.Contains(lower, "dash"):
		return "dash"
	case strings.Contains(lower, "m3u8"), strings.Contains(lower, "hls"):
		return DeliveryHLS
	case strings.Contains(lower, "mp4"), lower == "play_url", lower == "video_url",
		lower == "video", lower == "url", lower == "urls", lower == "play_urls",
		lower == "backup_url", lower == "backup_urls", lower == "base_url", lower == "baseurl":
		return ""
	default:
		return ""
	}
}

func looksLikeMediaPath(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	lower := strings.ToLower(parsed.Path)
	return strings.HasSuffix(lower, ".mp4") || strings.HasSuffix(lower, ".m3u8") ||
		strings.HasSuffix(lower, ".flv") || strings.Contains(lower, "/video/")
}

func validateMediaURL(raw string) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
		return "", "", false
	}
	if isPrivateMediaHost(parsed.Hostname()) {
		return "", "", false
	}
	lowerPath := strings.ToLower(parsed.Path)
	delivery := ""
	switch {
	case strings.HasSuffix(lowerPath, ".mp4"):
		delivery = DeliveryMP4
	case strings.HasSuffix(lowerPath, ".m3u8"):
		delivery = DeliveryHLS
	default:
		return "", "", false
	}
	if lowerPath == "" || lowerPath == "/" {
		return "", "", false
	}
	return parsed.String(), delivery, true
}

func isPrivateMediaHost(host string) bool {
	host = strings.Trim(strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), ".")), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast()
}

func qualityLabel(data map[string]any, mediaURL string) string {
	for _, key := range []string{"quality_label", "quality", "resolution", "definition"} {
		value := strings.TrimSpace(textValue(data[key]))
		if value != "" && len(value) <= 32 {
			return value
		}
	}
	return "自动"
}

func parseParts(data map[string]any) []Part {
	records := findRecordList(data, "parts", "pages", "episodes", "list")
	parts := make([]Part, 0, len(records))
	for index, row := range records {
		page := int(intByKeys(row, "page", "page_no", "index", "episode"))
		if page <= 0 {
			page = index + 1
		}
		title := firstText(row, "part", "title", "name")
		if title == "" {
			title = "P" + strconvItoa(page)
		}
		parts = append(parts, Part{Page: page, Title: title, DurationMS: durationMilliseconds(row)})
	}
	return parts
}

func isMediaPath(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	extension := strings.ToLower(path.Ext(parsed.Path))
	return extension == ".mp4" || extension == ".m3u8"
}
