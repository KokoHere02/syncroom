package learningaudit

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

const maxResourcePageBytes = 2 << 20
const defaultHTTPTimeout = 25 * time.Second

var (
	downloadLinkPattern = regexp.MustCompile(`(?i)\bdata-downloadlink\s*=\s*["']([^"']+)["']`)
	mediaURLAttribute   = regexp.MustCompile(`(?i)\b(?:href|src)\s*=\s*["']([^"']+)["']`)
)

// NormalizeMP4URL accepts only absolute HTTPS MP4 URLs. Plain HTTP links
// without query parameters are upgraded so browsers do not block mixed content.
func NormalizeMP4URL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	return normalizeMP4Reference(nil, parsed)
}

func normalizeMP4Reference(base *url.URL, reference *url.URL) string {
	if reference == nil {
		return ""
	}
	resolved := reference
	if base != nil {
		resolved = base.ResolveReference(reference)
	}
	if resolved.Hostname() == "" || resolved.User != nil {
		return ""
	}
	if !strings.EqualFold(path.Ext(resolved.Path), ".mp4") {
		return ""
	}
	switch strings.ToLower(resolved.Scheme) {
	case "https":
	case "http":
		if resolved.RawQuery != "" {
			return ""
		}
		resolved.Scheme = "https"
		if resolved.Port() == "80" {
			resolved.Host = resolved.Hostname()
		}
	default:
		return ""
	}
	resolved.Fragment = ""
	return resolved.String()
}

func ExtractMP4URLFromHTML(pageURL *url.URL, body []byte) string {
	if pageURL == nil {
		return ""
	}
	content := string(body)
	candidates := make([]string, 0, 8)
	for _, match := range downloadLinkPattern.FindAllStringSubmatch(content, -1) {
		if len(match) > 1 {
			candidates = append(candidates, html.UnescapeString(match[1]))
		}
	}
	for _, match := range mediaURLAttribute.FindAllStringSubmatch(content, -1) {
		if len(match) > 1 {
			candidates = append(candidates, html.UnescapeString(match[1]))
		}
	}
	for _, candidate := range candidates {
		reference, err := url.Parse(strings.TrimSpace(candidate))
		if err != nil {
			continue
		}
		if resolved := normalizeMP4Reference(pageURL, reference); resolved != "" {
			return resolved
		}
	}
	return ""
}

func CanResolveMITOCWPage(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return false
	}
	return hostMatches(parsed.String(), "ocw.mit.edu")
}

func ResolveMITOCWMP4(ctx context.Context, client *http.Client, raw string) (string, error) {
	if !CanResolveMITOCWPage(raw) {
		return "", nil
	}
	if client == nil {
		client = NewHTTPClient(defaultHTTPTimeout)
	}
	pageURL, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL.String(), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "text/html,application/xhtml+xml")
	request.Header.Set("User-Agent", "SyncroomLearningAudit/1.0")

	pageClient := *client
	pageClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "https" || !CanResolveMITOCWPage(req.URL.String()) {
			return errors.New("unexpected OCW redirect")
		}
		return nil
	}
	response, err := pageClient.Do(request)
	if err != nil && ctx.Err() == nil {
		response, err = pageClient.Do(request)
	}
	if err != nil {
		return "", fmt.Errorf("读取 MIT OCW 视频页失败: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
		return "", nil
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("MIT OCW 视频页返回 HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResourcePageBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取 MIT OCW 视频页失败: %w", err)
	}
	if len(body) > maxResourcePageBytes {
		return "", errors.New("MIT OCW 视频页内容过大")
	}
	return ExtractMP4URLFromHTML(pageURL, body), nil
}
