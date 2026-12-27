package bilibili

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

func (c *Client) Metadata(ctx context.Context, bvid string) (VideoMetadata, error) {
	bvid = normalizeBV(bvid)
	if bvid == "" {
		return VideoMetadata{}, invalidURL("视频 BV 号无效")
	}
	endpoint, err := url.Parse(c.publicViewURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.Scheme != "https" {
		return VideoMetadata{}, ConfigError("B 站视频详情地址配置无效")
	}
	query := endpoint.Query()
	query.Set("bvid", bvid)
	endpoint.RawQuery = query.Encode()

	resp, err := c.doViewRequest(ctx, endpoint.String())
	if err != nil {
		return VideoMetadata{}, upstreamRequestError(ctx, err)
	}
	if resp.StatusCode == http.StatusPreconditionFailed {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resetErr := c.bootstrapPublicSession(ctx, true); resetErr == nil {
			resp, err = c.doViewRequest(ctx, endpoint.String())
			if err != nil {
				return VideoMetadata{}, upstreamRequestError(ctx, err)
			}
		} else {
			return VideoMetadata{}, newError(KindUpstream, "BILIBILI_VIEW_UNAVAILABLE",
				"B 站视频详情暂时不可用，请稍后重试", 502)
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VideoMetadata{}, viewStatusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maximumResponseBytes+1))
	if err != nil || len(body) > maximumResponseBytes {
		return VideoMetadata{}, newError(KindUpstream, "BILIBILI_VIEW_INVALID",
			"B 站视频详情返回格式异常，请稍后重试", 502)
	}
	var root map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err = decoder.Decode(&root); err != nil {
		return VideoMetadata{}, newError(KindUpstream, "BILIBILI_VIEW_INVALID",
			"B 站视频详情返回格式异常，请稍后重试", 502)
	}
	if code, ok := integerValue(root["code"]); ok && code != 0 {
		switch code {
		case -404, 62002, 62004:
			return VideoMetadata{}, newError(KindUpstream, "BILIBILI_SOURCE_NOT_FOUND",
				"未找到对应的哔哩哔哩视频，请检查链接", 404)
		case -412, -352:
			return VideoMetadata{}, newError(KindUpstream, "BILIBILI_VIEW_UNAVAILABLE",
				"B 站视频详情暂时不可用，请稍后重试", 502)
		}
		return VideoMetadata{}, newError(KindUpstream, "BILIBILI_VIEW_FAILED",
			"B 站视频详情暂时不可用，请稍后重试", 502)
	}
	metadata, ok := parseVideoMetadata(root)
	if !ok {
		return VideoMetadata{}, newError(KindUpstream, "BILIBILI_VIEW_INVALID",
			"B 站视频详情返回格式异常，请稍后重试", 502)
	}
	if metadata.BVID == "" {
		metadata.BVID = bvid
	}
	return metadata, nil
}

func (c *Client) doViewRequest(ctx context.Context, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, newError(KindInvalid, "BILIBILI_VIEW_REQUEST", "B 站视频详情请求无效", 400)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.bilibili.com/")
	req.Header.Set("User-Agent", defaultPublicSearchUA)
	return c.publicHTTP.Do(req)
}

func viewStatusError(status int) error {
	switch status {
	case http.StatusNotFound:
		return newError(KindUpstream, "BILIBILI_SOURCE_NOT_FOUND",
			"未找到对应的哔哩哔哩视频，请检查链接", 404)
	case http.StatusTooManyRequests:
		return newError(KindQuota, "BILIBILI_RATE_LIMITED",
			"B 站请求过于频繁，请稍后重试", 429)
	default:
		return newError(KindUpstream, "BILIBILI_VIEW_UNAVAILABLE",
			"B 站视频详情暂时不可用，请稍后重试", 502)
	}
}

func parseVideoMetadata(root map[string]any) (VideoMetadata, bool) {
	data := mapValue(root["data"])
	if len(data) == 0 {
		return VideoMetadata{}, false
	}
	metadata := VideoMetadata{
		BVID:        normalizeBV(textValue(data["bvid"])),
		Title:       firstText(data, "title", "name"),
		Description: firstText(data, "desc", "description", "intro"),
		Author:      firstText(data, "owner"),
		CoverURL:    normalizeCover(textValue(data["pic"])),
		DurationMS:  durationMilliseconds(data),
		Parts:       parsePageParts(recordsFromAny(data["pages"], 0)),
	}
	if metadata.Author == "" {
		metadata.Author = firstText(data, "author", "uname")
	}
	if season := mapValue(data["ugc_season"]); len(season) > 0 {
		metadata.CollectionTitle = firstText(season, "title", "name")
		metadata.Episodes = parseSeasonEpisodes(season, metadata.Author, metadata.CoverURL)
	}
	if len(metadata.Episodes) == 0 {
		metadata.Episodes = episodesFromParts(metadata)
	}
	return metadata, metadata.BVID != "" || metadata.Title != "" || len(metadata.Parts) > 0
}

func parsePageParts(records []map[string]any) []Part {
	parts := make([]Part, 0, len(records))
	for index, row := range records {
		page := int(intByKeys(row, "page", "page_no", "index", "episode"))
		if page <= 0 {
			page = index + 1
		}
		title := firstText(row, "part", "title", "name")
		if title == "" {
			title = "P" + strconv.Itoa(page)
		}
		parts = append(parts, Part{Page: page, Title: title, DurationMS: durationMilliseconds(row)})
	}
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].Page < parts[j].Page })
	return parts
}

func episodesFromParts(metadata VideoMetadata) []Episode {
	episodes := make([]Episode, 0, len(metadata.Parts))
	for _, part := range metadata.Parts {
		episodes = append(episodes, Episode{
			BVID:       metadata.BVID,
			Page:       part.Page,
			Title:      part.Title,
			VideoTitle: metadata.Title,
			DurationMS: part.DurationMS,
			Author:     metadata.Author,
			CoverURL:   metadata.CoverURL,
		})
	}
	return episodes
}

func parseSeasonEpisodes(season map[string]any, fallbackAuthor, fallbackCover string) []Episode {
	sections := recordsFromAny(season["sections"], 0)
	episodes := make([]Episode, 0)
	seen := map[string]struct{}{}
	for _, section := range sections {
		for _, row := range recordsFromAny(section["episodes"], 0) {
			bvid := normalizeBV(textValue(firstValue(row, "bvid", "bv", "bvid_str")))
			if bvid == "" {
				continue
			}
			arc := mapValue(row["arc"])
			videoTitle := firstText(row, "title", "name")
			if videoTitle == "" {
				videoTitle = firstText(arc, "title", "name")
			}
			author := firstText(arc, "author")
			if author == "" {
				author = firstText(row, "author")
			}
			if author == "" {
				author = fallbackAuthor
			}
			cover := normalizeCover(textValue(firstValue(arc, "pic", "cover")))
			if cover == "" {
				cover = normalizeCover(textValue(firstValue(row, "cover", "pic")))
			}
			if cover == "" {
				cover = fallbackCover
			}
			totalDuration := durationMilliseconds(arc)
			if totalDuration <= 0 {
				totalDuration = durationMilliseconds(row)
			}
			parts := parsePageParts(recordsFromAny(row["pages"], 0))
			if len(parts) == 0 {
				pageNumber := 1
				partTitle := ""
				if pageValue, ok := row["page"].(map[string]any); ok {
					if page := int(intByKeys(pageValue, "page")); page > 0 {
						pageNumber = page
					}
					partTitle = firstText(pageValue, "part", "title")
				} else if page := int(intByKeys(row, "page")); page > 0 {
					pageNumber = page
				}
				parts = []Part{{Page: pageNumber, Title: partTitle, DurationMS: totalDuration}}
			} else if len(parts) == 1 && parts[0].DurationMS <= 0 {
				parts[0].DurationMS = totalDuration
			}
			for _, part := range parts {
				key := bvid + "|p=" + strconv.Itoa(part.Page)
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
				episodes = append(episodes, Episode{
					BVID:       bvid,
					Page:       part.Page,
					Title:      part.Title,
					VideoTitle: videoTitle,
					DurationMS: part.DurationMS,
					Author:     author,
					CoverURL:   cover,
				})
			}
		}
	}
	return episodes
}
