package playback

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultCMSPlayerPageTimeout = 8 * time.Second
	cmsPlayerPageLimit          = 128 << 10
)

var (
	cmsPlayerVidDeclarationPattern = regexp.MustCompile(`(?i)\b(?:const|let|var)\s+vid\s*=\s*['"]([^'"]+)['"]`)
	cmsPlayerVidPropertyPattern    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])["']?vid["']?\s*[:=]\s*['"]([^'"]+)['"]`)
)

func cmsURLHasDirectMediaExtension(u *url.URL) bool {
	if u == nil {
		return false
	}
	path := strings.ToLower(u.Path)
	for _, extension := range []string{".mp4", ".m4v", ".mov", ".webm", ".flv", ".mkv"} {
		if strings.HasSuffix(path, extension) {
			return true
		}
	}
	return false
}

func (s *Service) resolveCMSCandidate(ctx context.Context, rawURL string, checkHost func(string) bool) (string, string, error) {
	u, err := s.validateRemoteURL(rawURL, checkHost)
	if err != nil {
		return "", "", err
	}
	locator := u.String()
	if inferCMSDelivery(locator) == "hls" {
		return locator, "hls", nil
	}
	if cmsURLHasDirectMediaExtension(u) {
		return locator, "mp4", nil
	}
	resolved, isHLS, err := s.resolveCMSPlayerPage(ctx, u, checkHost)
	if err != nil {
		return "", "", err
	}
	if !isHLS {
		return locator, "mp4", nil
	}
	return resolved, "hls", nil
}

func (s *Service) resolveCMSPlayerPage(ctx context.Context, pageURL *url.URL, checkHost func(string) bool) (string, bool, error) {
	timeout := s.cmsPlayerPageTimeout
	if timeout <= 0 {
		timeout = defaultCMSPlayerPageTimeout
	}
	pageCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pageCtx = withHostPolicy(pageCtx, checkHost)

	req, err := newPlaybackRequest(pageCtx, http.MethodGet, pageURL.String())
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/vnd.apple.mpegurl,*/*;q=0.8")
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		host := pageURL.Hostname()
		if errors.Is(err, context.DeadlineExceeded) {
			return "", false, sourceFault("PLAYBACK_PROBE_FAILED", "连接播放来源超时（"+host+"）", 502)
		}
		return "", false, probeClientError(ctx, err, "连接播放来源超时（"+host+"）", "无法连接播放来源（"+host+"）")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return "", false, sourceFault("PLAYBACK_PROBE_FAILED", "播放来源返回异常状态（HTTP "+strconv.Itoa(resp.StatusCode)+"）", 502)
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/vnd.apple.mpegurl") || strings.Contains(contentType, "application/x-mpegurl") {
		return pageURL.String(), true, nil
	}
	if strings.HasPrefix(contentType, "video/") {
		return "", false, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, cmsPlayerPageLimit+1))
	if err != nil {
		return "", false, sourceFault("PLAYBACK_PROBE_FAILED", "读取播放来源失败", 502)
	}
	if len(body) > cmsPlayerPageLimit {
		body = body[:cmsPlayerPageLimit]
	}
	text := string(body)
	trimmed := strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	if strings.HasPrefix(trimmed, "#EXTM3U") {
		return pageURL.String(), true, nil
	}
	if !strings.Contains(text, "<") {
		return "", false, nil
	}

	rawMediaURL := ""
	if match := cmsPlayerVidDeclarationPattern.FindStringSubmatch(text); len(match) > 1 {
		rawMediaURL = match[1]
	} else if match := cmsPlayerVidPropertyPattern.FindStringSubmatch(text); len(match) > 1 {
		rawMediaURL = match[1]
	}
	if rawMediaURL == "" {
		return "", false, nil
	}
	rawMediaURL = strings.TrimSpace(html.UnescapeString(rawMediaURL))
	rawMediaURL = strings.ReplaceAll(rawMediaURL, `\/`, `/`)
	rawMediaURL = strings.ReplaceAll(rawMediaURL, `\u0026`, "&")
	if rawMediaURL == "" {
		return "", false, nil
	}

	reference, err := url.Parse(rawMediaURL)
	if err != nil {
		return "", false, sourceFault("PLAYBACK_LOCATOR_INVALID", "播放器页面中的播放地址无效", 422)
	}
	resolved, err := s.validateRemoteURL(pageURL.ResolveReference(reference).String(), checkHost)
	if err != nil {
		return "", false, err
	}
	if inferCMSDelivery(resolved.String()) != "hls" {
		return "", false, nil
	}
	if len(resolved.String()) > 1024 {
		return "", false, sourceFault("PLAYBACK_LOCATOR_INVALID", "播放地址过长", 400)
	}
	return resolved.String(), true, nil
}
