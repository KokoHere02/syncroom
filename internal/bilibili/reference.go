package bilibili

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const maximumBVPage = 10000

func ParseReference(raw string) (Reference, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Reference{}, invalidURL("")
	}
	if bvid := normalizeBV(raw); bvid != "" && !strings.Contains(raw, "://") {
		return Reference{BVID: bvid, Page: 1}, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Scheme != "https" || !bilibiliHost(parsed.Hostname()) {
		return Reference{}, invalidURL("")
	}
	bvid := normalizeBV(parsed.Path)
	if bvid == "" {
		return Reference{}, invalidURL("链接中没有有效的 BV 号")
	}
	page := 1
	if rawPage := strings.TrimSpace(parsed.Query().Get("p")); rawPage != "" {
		value, parseErr := strconv.Atoi(rawPage)
		if parseErr != nil || value < 1 || value > maximumBVPage {
			return Reference{}, invalidURL("视频分 P 必须是 1 到 10000 的整数")
		}
		page = value
	}
	return Reference{BVID: bvid, Page: page}, nil
}

func bilibiliHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, root := range []string{"bilibili.com", "b23.tv"} {
		if host == root || strings.HasSuffix(host, "."+root) {
			return true
		}
	}
	return false
}

func ExternalID(reference Reference) string {
	return "bv:" + normalizeBV(reference.BVID) + ":p:" + strconvItoa(reference.Page)
}

func ParseExternalID(raw string) (Reference, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 4 || !strings.EqualFold(parts[0], "bv") || !strings.EqualFold(parts[2], "p") {
		return Reference{}, invalidURL("学习资源的 B 站标识无效")
	}
	bvid := normalizeBV(parts[1])
	page, err := strconv.Atoi(parts[3])
	if bvid == "" || err != nil || page < 1 || page > maximumBVPage {
		return Reference{}, invalidURL("学习资源的 B 站标识无效")
	}
	return Reference{BVID: bvid, Page: page}, nil
}

func Locator(reference Reference) string {
	return normalizeBV(reference.BVID) + "|p=" + strconvItoa(reference.Page)
}

func ParseLocator(raw string) (Reference, error) {
	raw = strings.TrimSpace(raw)
	bvidPart, pagePart, ok := strings.Cut(raw, "|")
	bvid := normalizeBV(bvidPart)
	page := 0
	if ok && strings.HasPrefix(strings.ToLower(pagePart), "p=") {
		parsed, err := strconv.Atoi(strings.TrimSpace(pagePart[2:]))
		if err == nil {
			page = parsed
		}
	}
	if bvid == "" || page < 1 || page > maximumBVPage {
		return Reference{}, invalidURL("B 站播放定位符无效")
	}
	return Reference{BVID: bvid, Page: page}, nil
}

func isShortLink(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Scheme == "https" && parsed.User == nil &&
		(parsed.Hostname() == "b23.tv" || strings.HasSuffix(strings.ToLower(parsed.Hostname()), ".b23.tv"))
}

func (c *Client) ResolveInput(ctx context.Context, raw string) (ResolvedMedia, error) {
	reference, err := ParseReference(raw)
	if err == nil {
		return c.Resolve(ctx, reference)
	}
	if !isShortLink(raw) {
		return ResolvedMedia{}, err
	}
	expanded, expandErr := c.expandShortLink(ctx, raw)
	if expandErr != nil {
		return ResolvedMedia{}, expandErr
	}
	reference, err = ParseReference(expanded)
	if err != nil {
		return ResolvedMedia{}, err
	}
	return c.Resolve(ctx, reference)
}

func (c *Client) expandShortLink(ctx context.Context, raw string) (string, error) {
	initial, err := url.Parse(raw)
	if err != nil || initial.Scheme != "https" || initial.User != nil || !bilibiliHost(initial.Hostname()) {
		return "", invalidURL("")
	}
	client := *c.http
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return invalidURL("短链接跳转次数过多")
		}
		target := req.URL
		if target.Scheme != "https" || target.User != nil || !bilibiliHost(target.Hostname()) {
			return invalidURL("短链接跳转到了不受支持的地址")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, initial.String(), nil)
	if err != nil {
		return "", invalidURL("")
	}
	req.Header.Set("User-Agent", zzDefaultBrowserUA)
	resp, err := client.Do(req)
	if err != nil {
		if typed, ok := AsError(err); ok {
			return "", typed
		}
		return "", upstreamRequestError(ctx, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
	if resp.Request == nil || resp.Request.URL == nil {
		return "", invalidURL("短链接没有返回有效的视频地址")
	}
	final := resp.Request.URL
	if !bilibiliHost(final.Hostname()) {
		return "", invalidURL("短链接跳转到了不受支持的地址")
	}
	return final.String(), nil
}
