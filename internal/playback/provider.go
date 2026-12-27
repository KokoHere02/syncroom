package playback

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"syncroom/internal/bilibili"
)

type hostPolicyContextKey struct{}

func withHostPolicy(ctx context.Context, check func(string) bool) context.Context {
	if check == nil {
		return ctx
	}
	return context.WithValue(ctx, hostPolicyContextKey{}, check)
}

func hostPolicyFromContext(ctx context.Context) func(string) bool {
	check, _ := ctx.Value(hostPolicyContextKey{}).(func(string) bool)
	return check
}

type providerSpec struct {
	Label string
	Hosts []string
}

var providers = map[string]providerSpec{
	"cos":              {Label: "同幕 COS", Hosts: nil},
	"cs50":             {Label: "CS50", Hosts: []string{"cs50.harvard.edu", "cs50.net"}},
	"mit_ocw":          {Label: "MIT OCW", Hosts: []string{"ocw.mit.edu", "archive.org"}},
	"internet_archive": {Label: "Internet Archive", Hosts: []string{"archive.org"}},
	"blender":          {Label: "Blender Open Movies", Hosts: []string{"blender.org"}},
	"maccms":           {Label: "CMS 采集源", Hosts: nil},
	"learning":         {Label: "学习资源", Hosts: nil},
	"bilibili":         {Label: "哔哩哔哩", Hosts: nil},
}

func providerLabel(provider string) string {
	if spec, ok := providers[provider]; ok {
		return spec.Label
	}
	return provider
}

func hostAllowed(provider, host string) bool {
	if provider == "learning" || provider == "bilibili" {
		return strings.TrimSpace(host) != ""
	}
	spec, ok := providers[provider]
	if !ok {
		return false
	}
	return hostMatchesAny(host, spec.Hosts)
}

func hostMatchesAny(host string, allowed []string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return false
	}
	for _, suffix := range allowed {
		suffix = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(suffix)), "*.")
		suffix = strings.TrimPrefix(suffix, ".")
		if suffix != "" && (host == suffix || strings.HasSuffix(host, "."+suffix)) {
			return true
		}
	}
	return false
}

func (s *Service) hostAllowed(provider, host string) bool {
	if provider == "maccms" {
		if s == nil {
			return false
		}
		s.cmsHostsMu.RLock()
		hosts := s.cmsHosts
		s.cmsHostsMu.RUnlock()
		return hostMatchesAny(host, hosts)
	}
	return hostAllowed(provider, host)
}

func (s *Service) validateRemoteURL(raw string, checkHost func(string) bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, sourceFault("PLAYBACK_LOCATOR_INVALID", "播放来源地址无效", 400)
	}
	if u.Scheme != "https" && !(s.allowInsecure && u.Scheme == "http") {
		return nil, sourceFault("PLAYBACK_HTTPS_REQUIRED", "外部播放来源必须使用 HTTPS", 400)
	}
	if checkHost != nil && !checkHost(strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))) {
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		return nil, sourceFault("PLAYBACK_HOST_NOT_ALLOWED", "播放来源域名 "+host+" 不在允许的域名范围内", 400)
	}
	return u, nil
}

func (s *Service) resolveLocator(ctx context.Context, provider, locatorType, locator string) (string, error) {
	resolved, err := s.resolveLocatorMedia(ctx, provider, locatorType, locator)
	if err != nil {
		return "", err
	}
	return resolved.URL, nil
}

type resolvedLocatorMedia struct {
	URL         string
	Delivery    string
	ExpiresAtMS int64
}

func (s *Service) resolveLocatorMedia(ctx context.Context, provider, locatorType, locator string) (resolvedLocatorMedia, error) {
	if provider == "cos" {
		return resolvedLocatorMedia{URL: locator}, nil
	}
	ctx = withHostPolicy(ctx, func(host string) bool { return s.hostAllowed(provider, host) })
	switch locatorType {
	case "url":
		u, err := s.validateRemoteURL(locator, func(host string) bool { return s.hostAllowed(provider, host) })
		if err != nil {
			return resolvedLocatorMedia{}, err
		}
		return resolvedLocatorMedia{URL: u.String()}, nil
	case "external_id":
		switch provider {
		case "internet_archive":
			url, err := s.resolveInternetArchive(ctx, locator)
			return resolvedLocatorMedia{URL: url}, err
		case "bilibili":
			return s.resolveBilibiliLocator(ctx, locator)
		default:
			return resolvedLocatorMedia{}, sourceFault("PLAYBACK_LOCATOR_UNSUPPORTED", "该提供方暂只支持直接媒体地址", 400)
		}
	default:
		return resolvedLocatorMedia{}, sourceFault("PLAYBACK_LOCATOR_INVALID", "播放来源定位方式无效", 400)
	}
}

func parseArchiveLocator(locator string) (identifier, file string, err error) {
	identifier, file, ok := strings.Cut(strings.TrimSpace(locator), "|")
	if !ok {
		if parts := strings.SplitN(strings.TrimSpace(locator), "/", 2); len(parts) == 2 {
			identifier, file = parts[0], parts[1]
		}
	}
	identifier, file = strings.TrimSpace(identifier), strings.TrimSpace(file)
	if identifier == "" || strings.ContainsAny(identifier, "/\\?#") || (file != "" && strings.ContainsAny(file, "?#")) {
		return "", "", sourceFault("PLAYBACK_LOCATOR_INVALID", "Internet Archive 标识格式应为 identifier|文件名", 400)
	}
	return identifier, file, nil
}

type archiveMetadata struct {
	Files []struct {
		Name   string `json:"name"`
		Format string `json:"format"`
		Length string `json:"length"`
		Source string `json:"source"`
		Width  string `json:"width"`
		Height string `json:"height"`
	} `json:"files"`
}

func (s *Service) resolveInternetArchive(ctx context.Context, locator string) (string, error) {
	identifier, file, err := parseArchiveLocator(locator)
	if err != nil {
		return "", err
	}
	if file != "" {
		return archiveDownloadURL(identifier, file), nil
	}
	metaURL := (&url.URL{Scheme: "https", Host: "archive.org", Path: path.Join("/metadata", identifier)}).String()
	req, err := newPlaybackRequest(ctx, http.MethodGet, metaURL)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", sourceFault("PLAYBACK_RESOLVE_FAILED", "无法读取 Internet Archive 条目信息", 502)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", sourceFault("PLAYBACK_RESOLVE_FAILED", "Internet Archive 条目不存在或暂时不可用", 502)
	}
	var meta archiveMetadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&meta); err != nil {
		return "", sourceFault("PLAYBACK_RESOLVE_FAILED", "Internet Archive 条目信息格式无效", 502)
	}
	best := ""
	var bestSize int64
	for _, item := range meta.Files {
		name := item.Name
		format := strings.ToLower(item.Format)
		if !(strings.HasSuffix(strings.ToLower(name), ".mp4") || strings.Contains(format, "mpeg4") || strings.Contains(format, "h.264")) {
			continue
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(item.Length), 10, 64)
		if best == "" || size > bestSize {
			best, bestSize = name, size
		}
	}
	if best == "" {
		return "", sourceFault("PLAYBACK_SOURCE_EMPTY", "Internet Archive 条目中没有可用的 MP4 文件", 404)
	}
	return archiveDownloadURL(identifier, best), nil
}

func archiveDownloadURL(identifier, file string) string {
	u := &url.URL{Scheme: "https", Host: "archive.org"}
	u.Path = "/download/" + identifier + "/" + strings.TrimPrefix(file, "/")
	return u.String()
}

func validateSourceInput(provider, delivery, locatorType, locator string) error {
	if _, ok := providers[provider]; !ok {
		return sourceFault("PLAYBACK_PROVIDER_INVALID", "不支持的播放来源提供方", 400)
	}
	if delivery != "mp4" && delivery != "hls" {
		return sourceFault("PLAYBACK_DELIVERY_INVALID", "播放来源格式只支持 MP4 或 HLS", 400)
	}
	locator = strings.TrimSpace(locator)
	if locator == "" || len(locator) > 1024 {
		return sourceFault("PLAYBACK_LOCATOR_INVALID", "播放来源定位信息无效", 400)
	}
	if provider == "cos" {
		if delivery != "mp4" || locatorType != "object_key" || strings.Contains(locator, "://") || strings.HasPrefix(locator, "/") {
			return sourceFault("PLAYBACK_LOCATOR_INVALID", "COS 来源必须使用 MP4 和对象键", 400)
		}
		return nil
	}
	if locatorType != "url" && locatorType != "external_id" {
		return sourceFault("PLAYBACK_LOCATOR_INVALID", "外部来源必须使用媒体地址或提供方条目标识", 400)
	}
	if locatorType == "external_id" && provider != "internet_archive" && provider != "bilibili" {
		return sourceFault("PLAYBACK_LOCATOR_UNSUPPORTED", "该提供方暂只支持直接媒体地址", 400)
	}
	if provider == "bilibili" {
		if locatorType != "external_id" {
			return sourceFault("PLAYBACK_LOCATOR_UNSUPPORTED", "哔哩哔哩来源必须使用稳定视频定位符", 400)
		}
		if _, err := bilibili.ParseLocator(locator); err != nil {
			return sourceFault("PLAYBACK_LOCATOR_INVALID", err.Error(), 400)
		}
	}
	if provider == "maccms" && locatorType != "url" {
		return sourceFault("PLAYBACK_LOCATOR_UNSUPPORTED", "CMS 来源必须使用直接媒体地址", 400)
	}
	return nil
}

func sourceFault(code, message string, status int) error {
	return &Fault{Code: code, Message: message, Status: status}
}

func asFault(err error) (*Fault, bool) {
	var f *Fault
	ok := errors.As(err, &f)
	return f, ok
}
