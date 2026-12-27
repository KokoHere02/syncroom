package bilibili

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultBaseURL            = "https://api.yaohud.cn"
	defaultSearchPath         = "/api/v5/bilibili"
	defaultResolvePath        = "/api/v6/video/bili"
	defaultPublicSearchURL    = "https://api.bilibili.com/x/web-interface/search/type"
	defaultPublicViewURL      = "https://api.bilibili.com/x/web-interface/view"
	defaultPublicSearchUA     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"
	defaultRequestInterval    = 550 * time.Millisecond
	defaultLinkTTL            = 20 * time.Minute
	defaultRefreshMargin      = 5 * time.Minute
	defaultMinimumRefreshTime = 30 * time.Second
	maximumResponseBytes      = 4 << 20
	maximumSearchPage         = 5
	searchPageSize            = 20
)

type Options struct {
	BaseURL               string
	APIKey                string
	SearchPath            string
	ResolvePath           string
	PublicSearchURL       string
	PublicViewURL         string
	HTTPClient            *http.Client
	Now                   func() time.Time
	RequestInterval       time.Duration
	LinkTTL               time.Duration
	RefreshMargin         time.Duration
	CacheSize             int
	DisablePublicFallback bool
}

type Client struct {
	baseURL         *url.URL
	apiKey          string
	searchPath      string
	resolvePath     string
	publicSearchURL string
	publicViewURL   string
	publicFallback  bool
	http            *http.Client
	publicHTTP      *http.Client
	publicMu        sync.Mutex
	publicReady     bool
	now             func() time.Time
	requestInterval time.Duration
	linkTTL         time.Duration
	refreshMargin   time.Duration
	cache           *mediaCache
	rateMu          sync.Mutex
	lastRequestAt   time.Time
	resolveLocks    sync.Map
}

func NewFromEnv() *Client {
	interval := defaultRequestInterval
	if raw := strings.TrimSpace(os.Getenv("YAOHU_REQUEST_INTERVAL_MS")); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 0 && value <= 5000 {
			interval = time.Duration(value) * time.Millisecond
		}
	}
	ttl := durationFromEnv("YAOHU_LINK_TTL_SECONDS", defaultLinkTTL)
	margin := durationFromEnv("YAOHU_REFRESH_MARGIN_SECONDS", defaultRefreshMargin)
	return New(Options{
		BaseURL:         os.Getenv("YAOHU_API_BASE"),
		APIKey:          os.Getenv("YAOHU_API_KEY"),
		PublicSearchURL: os.Getenv("BILIBILI_PUBLIC_SEARCH_URL"),
		PublicViewURL:   os.Getenv("BILIBILI_PUBLIC_VIEW_URL"),
		RequestInterval: interval,
		LinkTTL:         ttl,
		RefreshMargin:   margin,
	})
}

func durationFromEnv(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 || seconds > 86400 {
		return fallback
	}
	return time.Duration(seconds) * time.Second
}

func New(options Options) *Client {
	baseRaw := strings.TrimSpace(options.BaseURL)
	if baseRaw == "" {
		baseRaw = defaultBaseURL
	}
	base, err := url.Parse(baseRaw)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		base = &url.URL{Scheme: "https", Host: "api.yaohud.cn"}
	}
	searchPath := strings.TrimSpace(options.SearchPath)
	if searchPath == "" {
		searchPath = defaultSearchPath
	}
	resolvePath := strings.TrimSpace(options.ResolvePath)
	if resolvePath == "" {
		resolvePath = defaultResolvePath
	}
	publicURL := strings.TrimSpace(options.PublicSearchURL)
	if publicURL == "" {
		publicURL = defaultPublicSearchURL
	}
	viewURL := strings.TrimSpace(options.PublicViewURL)
	if viewURL == "" {
		viewURL = defaultPublicViewURL
	}
	useFallback := !options.DisablePublicFallback && !strings.EqualFold(publicURL, "off")
	now := options.Now
	if now == nil {
		now = time.Now
	}
	interval := options.RequestInterval
	if interval < 0 {
		interval = 0
	} else if interval == 0 {
		interval = defaultRequestInterval
	}
	ttl := options.LinkTTL
	if ttl <= 0 {
		ttl = defaultLinkTTL
	}
	margin := options.RefreshMargin
	if margin <= 0 {
		margin = defaultRefreshMargin
	}
	if margin >= ttl {
		margin = ttl / 4
	}
	httpClient := options.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	publicHTTP := *httpClient
	if jar, jarErr := cookiejar.New(nil); jarErr == nil {
		publicHTTP.Jar = jar
	}
	return &Client{
		baseURL:         base,
		apiKey:          strings.TrimSpace(options.APIKey),
		searchPath:      searchPath,
		resolvePath:     resolvePath,
		publicSearchURL: publicURL,
		publicViewURL:   viewURL,
		publicFallback:  useFallback,
		http:            httpClient,
		publicHTTP:      &publicHTTP,
		now:             now,
		requestInterval: interval,
		linkTTL:         ttl,
		refreshMargin:   margin,
		cache:           newMediaCache(options.CacheSize),
	}
}

func (c *Client) nowMS() int64 {
	if c == nil || c.now == nil {
		return time.Now().UnixMilli()
	}
	return c.now().UnixMilli()
}

func (c *Client) waitForRequest(ctx context.Context) error {
	if c == nil {
		return ConfigError("")
	}
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if !c.lastRequestAt.IsZero() && c.requestInterval > 0 {
		wait := c.requestInterval - time.Since(c.lastRequestAt)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return mapContextError(ctx.Err())
			case <-timer.C:
			}
		}
	}
	c.lastRequestAt = time.Now()
	return nil
}

func mapContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return newError(KindTimeout, "BILIBILI_TIMEOUT", "哔哩哔哩解析服务响应超时，请稍后重试", 504)
	}
	return newError(KindBusy, "BILIBILI_CANCELED", "哔哩哔哩解析已取消", 499)
}

func (c *Client) yaohuURL(path string, params url.Values) (string, error) {
	if c == nil || c.apiKey == "" {
		return "", ConfigError("")
	}
	if c.baseURL == nil || c.baseURL.Hostname() == "" {
		return "", ConfigError("哔哩哔哩解析服务地址配置无效")
	}
	if c.baseURL.Scheme != "https" && !isLoopbackHost(c.baseURL.Hostname()) {
		return "", ConfigError("哔哩哔哩解析服务地址必须使用 HTTPS")
	}
	query := url.Values{}
	for key, values := range params {
		for _, value := range values {
			query.Add(key, value)
		}
	}
	query.Set("key", c.apiKey)
	copyURL := *c.baseURL
	copyURL.Path = strings.TrimRight(copyURL.Path, "/") + "/" + strings.TrimLeft(path, "/")
	copyURL.RawQuery = query.Encode()
	return copyURL.String(), nil
}

func (c *Client) callYaohu(ctx context.Context, path string, params url.Values) (map[string]any, error) {
	requestURL, err := c.yaohuURL(path, params)
	if err != nil {
		return nil, err
	}
	if err = c.waitForRequest(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, ConfigError("哔哩哔哩解析服务请求配置无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "SyncRoom/1.0")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, upstreamRequestError(ctx, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maximumResponseBytes+1))
	if err != nil {
		return nil, upstreamRequestError(ctx, err)
	}
	if len(body) > maximumResponseBytes {
		return nil, newError(KindUpstream, "BILIBILI_RESPONSE_TOO_LARGE", "哔哩哔哩解析服务返回了过大的响应", 502)
	}
	var root map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err = decoder.Decode(&root); err != nil {
		return nil, newError(KindUpstream, "BILIBILI_RESPONSE_INVALID", "哔哩哔哩解析服务返回格式异常，请稍后重试", 502)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, envelopeError(root, resp.StatusCode)
	}
	if code, ok := integerValue(root["code"]); ok && code != 0 && code != 200 {
		return nil, envelopeError(root, int(code))
	}
	return root, nil
}

func upstreamRequestError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return mapContextError(context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return mapContextError(context.DeadlineExceeded)
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return newError(KindTimeout, "BILIBILI_TIMEOUT", "连接哔哩哔哩解析服务超时，请稍后重试", 504)
	}
	return newError(KindUpstream, "BILIBILI_UPSTREAM_UNAVAILABLE", "暂时无法连接哔哩哔哩解析服务，请稍后重试", 502)
}

func envelopeError(root map[string]any, status int) error {
	code, _ := integerValue(root["code"])
	message := strings.TrimSpace(textValue(root["msg"]))
	lower := strings.ToLower(message)
	switch {
	case status == http.StatusTooManyRequests || containsAny(lower, "额度", "次数", "上限", "配额", "频繁", "qps", "limit"):
		return newError(KindQuota, "BILIBILI_QUOTA_EXCEEDED", "哔哩哔哩解析服务今日额度或频率已达上限，请稍后重试", 429)
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		containsAny(lower, "密钥", "key不正确", "key错误", "鉴权", "token"):
		return newError(KindConfig, "BILIBILI_CREDENTIAL_INVALID", "哔哩哔哩解析服务密钥无效或已过期，请联系管理员检查配置", 503)
	case status == http.StatusNotFound || code == 404:
		return newError(KindUpstream, "BILIBILI_SOURCE_NOT_FOUND", "未找到对应的哔哩哔哩视频，请检查链接", 404)
	case status == http.StatusBadRequest:
		return newError(KindUpstream, "BILIBILI_UPSTREAM_REJECTED", "哔哩哔哩解析服务拒绝了该视频请求", 422)
	default:
		return newError(KindUpstream, "BILIBILI_UPSTREAM_FAILED", "哔哩哔哩解析服务暂时不可用，请稍后重试", 502)
	}
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func integerValue(value any) (int64, bool) {
	switch item := value.(type) {
	case json.Number:
		parsed, err := item.Int64()
		if err == nil {
			return parsed, true
		}
		floating, err := item.Float64()
		if err == nil && !math.IsNaN(floating) && !math.IsInf(floating, 0) {
			return int64(floating), true
		}
	case float64:
		if !math.IsNaN(item) && !math.IsInf(item, 0) {
			return int64(item), true
		}
	case int:
		return int64(item), true
	case int64:
		return item, true
	case string:
		if parsed, err := strconv.ParseInt(strings.TrimSpace(item), 10, 64); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func textValue(value any) string {
	switch item := value.(type) {
	case string:
		return item
	case json.Number:
		return item.String()
	case float64:
		return strconv.FormatFloat(item, 'f', -1, 64)
	case int:
		return strconv.Itoa(item)
	case int64:
		return strconv.FormatInt(item, 10)
	default:
		return ""
	}
}

func boolValue(value any) bool {
	switch item := value.(type) {
	case bool:
		return item
	case string:
		lower := strings.ToLower(strings.TrimSpace(item))
		return lower == "1" || lower == "true" || lower == "yes"
	case json.Number:
		number, _ := item.Int64()
		return number != 0
	case float64:
		return item != 0
	default:
		return false
	}
}

func (c *Client) Search(ctx context.Context, keyword string, page int) (SearchPage, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return SearchPage{}, newError(KindInvalid, "BILIBILI_QUERY_EMPTY", "请输入要搜索的课程关键词", 400)
	}
	if page < 1 {
		page = 1
	}
	if page > maximumSearchPage {
		return SearchPage{Items: []SearchItem{}, Page: page}, nil
	}
	requestedCount := page * searchPageSize
	if requestedCount > maximumSearchPage*searchPageSize {
		requestedCount = maximumSearchPage * searchPageSize
	}
	root, err := c.callYaohu(ctx, c.searchPath, url.Values{
		"msg": {keyword},
		"g":   {strconv.Itoa(requestedCount)},
	})
	if err != nil {
		return SearchPage{}, err
	}
	data := mapValue(root["data"])
	all := parseSearchItems(data, root)
	total, _ := integerValue(data["total"])
	if total == 0 {
		total = int64(len(all))
	}
	offset := (page - 1) * searchPageSize
	end := offset + searchPageSize
	if offset > len(all) {
		offset = len(all)
	}
	if end > len(all) {
		end = len(all)
	}
	items := make([]SearchItem, 0, end-offset)
	items = append(items, all[offset:end]...)
	if c.publicFallback && needsMetadata(items) {
		enriched, enrichErr := c.publicSearch(ctx, keyword, page)
		if enrichErr == nil {
			items = mergeSearchItems(items, enriched)
			items = withoutMissingBVID(items)
			if len(items) > searchPageSize {
				items = items[:searchPageSize]
			}
		} else {
			slog.Warn("bilibili metadata fallback unavailable", "error_type", errorKind(enrichErr))
		}
	}
	return SearchPage{
		Items:   items,
		Page:    page,
		HasMore: int64(page*searchPageSize) < total,
		Total:   int(total),
	}, nil
}

func withoutMissingBVID(items []SearchItem) []SearchItem {
	out := make([]SearchItem, 0, len(items))
	for _, item := range items {
		if normalizeBV(item.BVID) != "" && item.Title != "" {
			out = append(out, item)
		}
	}
	return out
}

func errorKind(err error) string {
	if typed, ok := AsError(err); ok {
		return typed.Kind + ":" + typed.Code
	}
	return "unexpected"
}

func needsMetadata(items []SearchItem) bool {
	if len(items) == 0 {
		return true
	}
	for _, item := range items {
		if item.BVID == "" {
			return true
		}
	}
	return false
}

func (c *Client) publicSearch(ctx context.Context, keyword string, page int) ([]SearchItem, error) {
	endpoint, err := url.Parse(c.publicSearchURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.Scheme != "https" {
		return nil, ConfigError("公开搜索补全地址配置无效")
	}
	query := endpoint.Query()
	query.Set("search_type", "video")
	query.Set("keyword", keyword)
	query.Set("page", strconv.Itoa(page))
	query.Set("page_size", strconv.Itoa(searchPageSize))
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, newError(KindInvalid, "BILIBILI_FALLBACK_REQUEST", "公开搜索补全请求无效", 400)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://search.bilibili.com/")
	req.Header.Set("User-Agent", defaultPublicSearchUA)
	_ = c.bootstrapPublicSession(ctx, false)
	resp, err := c.publicHTTP.Do(req)
	if err != nil {
		return nil, upstreamRequestError(ctx, err)
	}
	if resp.StatusCode == http.StatusPreconditionFailed {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resetErr := c.bootstrapPublicSession(ctx, true); resetErr == nil {
			resp, err = c.publicHTTP.Do(req.Clone(ctx))
			if err != nil {
				return nil, upstreamRequestError(ctx, err)
			}
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newError(KindUpstream, "BILIBILI_FALLBACK_REJECTED", "B 站公开搜索暂时不可用，请稍后重试", 502)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maximumResponseBytes+1))
	if err != nil || len(body) > maximumResponseBytes {
		return nil, newError(KindUpstream, "BILIBILI_FALLBACK_INVALID", "公开搜索补全响应无效", 502)
	}
	var root map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err = decoder.Decode(&root); err != nil {
		return nil, newError(KindUpstream, "BILIBILI_FALLBACK_INVALID", "公开搜索补全响应无效", 502)
	}
	if code, ok := integerValue(root["code"]); ok && code != 0 {
		return nil, newError(KindUpstream, "BILIBILI_FALLBACK_REJECTED", "公开搜索补全暂不可用", 502)
	}
	data := mapValue(root["data"])
	return parsePublicSearchResults(data), nil
}

func (c *Client) bootstrapPublicSession(ctx context.Context, force bool) error {
	c.publicMu.Lock()
	defer c.publicMu.Unlock()
	if c.publicReady && !force {
		return nil
	}
	endpoint, err := url.Parse(c.publicSearchURL)
	if err != nil || endpoint.Hostname() == "" {
		return newError(KindConfig, "BILIBILI_FALLBACK_INVALID", "公开搜索补全地址配置无效", 503)
	}
	home := &url.URL{Scheme: "https", Host: "www.bilibili.com", Path: "/"}
	host := strings.ToLower(endpoint.Hostname())
	if host != "bilibili.com" && !strings.HasSuffix(host, ".bilibili.com") {
		home = &url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host, Path: "/"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, home.String(), nil)
	if err != nil {
		return newError(KindConfig, "BILIBILI_FALLBACK_INVALID", "公开搜索会话初始化失败", 503)
	}
	request.Header.Set("Accept", "text/html,application/xhtml+xml")
	request.Header.Set("User-Agent", defaultPublicSearchUA)
	response, err := c.publicHTTP.Do(request)
	if err != nil {
		return upstreamRequestError(ctx, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	_ = response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 400 {
		return newError(KindUpstream, "BILIBILI_FALLBACK_REJECTED", "B 站公开搜索会话初始化失败", 502)
	}
	c.publicReady = true
	return nil
}
