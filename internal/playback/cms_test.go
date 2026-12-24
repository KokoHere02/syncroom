package playback

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"syncroom/internal/playback/playbackdb"
)

func TestParseMacCMSLines(t *testing.T) {
	video := macCMSVideo{
		ID:       "42",
		Name:     "测试动画",
		PlayFrom: "m3u8$$$backup",
		PlayURL: "第01集$https://cdn.example/a1.m3u8#第02集$https://cdn.example/a2.m3u8" +
			"$$$高清$https://media.example/b1.mp4#坏地址$ftp://bad.invalid/x.mp4",
	}
	lines := parseMacCMSLines(video)
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(lines))
	}
	if lines[0].Name != "m3u8" || len(lines[0].Episodes) != 2 || lines[0].Episodes[0].Name != "第01集" {
		t.Fatalf("first line = %+v", lines[0])
	}
	if lines[1].Name != "backup" || len(lines[1].Episodes) != 1 || inferCMSDelivery(lines[1].Episodes[0].URL) != "mp4" {
		t.Fatalf("second line = %+v", lines[1])
	}
	if inferCMSDelivery(lines[0].Episodes[0].URL) != "hls" || cmsURLHost(lines[0].Episodes[0].URL) != "cdn.example" {
		t.Fatal("unexpected delivery or host")
	}
	candidates := gatherCMSCandidates(lines, "", 1)
	if len(candidates) != 1 || candidates[0].rawURL != "https://cdn.example/a2.m3u8" || candidates[0].priority != 10 {
		t.Fatalf("candidates = %+v", candidates)
	}
	if max := cmsMaxEpisodes(lines, ""); max != 2 {
		t.Fatalf("max episodes = %d", max)
	}
	if got := cmsResourceTitle("测试动画", "第01集", false); got != "测试动画 · 第01集" {
		t.Fatalf("title = %q", got)
	}
	if got := cmsResourceTitle("测试动画", "正片", true); got != "测试动画" {
		t.Fatalf("single title = %q", got)
	}
}

func TestCleanCMSHTMLAndCover(t *testing.T) {
	raw := `<p>第一段</p><script>alert(1)</script><style>.x{}</style><b>第二段&amp;说明</b>`
	if got := cleanCMSHTML(raw); got != "第一段 第二段&说明" {
		t.Fatalf("cleanCMSHTML = %q", got)
	}
	if got := normalizeCMSCover("//img.example/cover.jpg"); got != "https://img.example/cover.jpg" {
		t.Fatalf("protocol-relative cover = %q", got)
	}
	if got := normalizeCMSCover("http://img.example/cover.jpg"); got != "https://img.example/cover.jpg" {
		t.Fatalf("http cover = %q", got)
	}
	for _, bad := range []string{
		"javascript:alert(1)",
		"ftp://img.example/c.jpg",
		"data:image/svg+xml,<svg/>",
		"https://user:pass@img.example/c.jpg",
		"https://img.example/c.jpg#fragment",
	} {
		if got := normalizeCMSCover(bad); got != "" {
			t.Fatalf("accepted cover %q as %q", bad, got)
		}
	}
	if got := truncateRunes("同幕测试", 2); got != "同幕" {
		t.Fatalf("truncateRunes = %q", got)
	}
}

func TestResolveCMSCandidateExtractsAllowedPlayerHLS(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/play/allowed":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><script>
				const ad = "https://evil.example/ad.m3u8";
				const vid = '` + "http://" + r.Host + `/play/allowed/index.m3u8';
			</script></html>`))
		case "/play/disallowed":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><script>const vid = 'https://evil.example/play/index.m3u8';</script></html>`))
		case "/play/unrelated":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><script>const ad = 'https://evil.example/ad.m3u8';</script></html>`))
		case "/manifest":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:4.0,\nseg.ts\n#EXT-X-ENDLIST\n"))
		case "/direct.mp4":
			w.Header().Set("Content-Type", "video/mp4")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service := testService(server)
	policy := func(host string) bool { return host == "127.0.0.1" || host == "localhost" }
	ctx := context.Background()

	locator, delivery, err := service.resolveCMSCandidate(ctx, server.URL+"/play/allowed", policy)
	if err != nil || locator != server.URL+"/play/allowed/index.m3u8" || delivery != "hls" {
		t.Fatalf("resolved allowed page = %q %q %v", locator, delivery, err)
	}
	if _, _, err := service.resolveCMSCandidate(ctx, server.URL+"/play/disallowed", policy); !hasCode(err, "PLAYBACK_HOST_NOT_ALLOWED") {
		t.Fatalf("disallowed vid host error = %v", err)
	}
	locator, delivery, err = service.resolveCMSCandidate(ctx, server.URL+"/play/unrelated", policy)
	if err != nil || locator != server.URL+"/play/unrelated" || delivery != "mp4" {
		t.Fatalf("unrelated page = %q %q %v", locator, delivery, err)
	}
	locator, delivery, err = service.resolveCMSCandidate(ctx, server.URL+"/manifest", policy)
	if err != nil || locator != server.URL+"/manifest" || delivery != "hls" {
		t.Fatalf("extensionless manifest = %q %q %v", locator, delivery, err)
	}
	before := hits.Load()
	locator, delivery, err = service.resolveCMSCandidate(ctx, server.URL+"/direct.mp4", policy)
	if err != nil || locator != server.URL+"/direct.mp4" || delivery != "mp4" || hits.Load() != before {
		t.Fatalf("direct mp4 = %q %q %v hits=%d", locator, delivery, err, hits.Load()-before)
	}
}

func TestServiceCMSHostAllowlist(t *testing.T) {
	service := &Service{}
	service.setCMSHosts([]string{"cms.example.com", "cdn.example.com"})
	for _, host := range []string{"cms.example.com", "a.cdn.example.com", "CDN.EXAMPLE.COM."} {
		if !service.hostAllowed("maccms", host) {
			t.Fatalf("expected CMS host %q to be allowed", host)
		}
	}
	for _, host := range []string{"evilcms.example.com", "example.com", "example.com.evil.test", "archive.org"} {
		if service.hostAllowed("maccms", host) {
			t.Fatalf("expected CMS host %q to be rejected", host)
		}
	}
	if hostAllowed("maccms", "cms.example.com") {
		t.Fatal("static maccms host policy should stay closed")
	}
}

func TestConfigureCMSKeepsMediaHostsWithoutSearchEndpoint(t *testing.T) {
	t.Setenv("PLAYBACK_CMS_BASE_URL", "")
	t.Setenv("PLAYBACK_CMS_MEDIA_HOSTS", "media.example.com,*.cdn.example.com")
	service := &Service{}
	service.configureCMS()
	if service.legacyCMSBaseURL != nil {
		t.Fatal("search endpoint should remain disabled")
	}
	for _, host := range []string{"media.example.com", "a.cdn.example.com"} {
		if !service.hostAllowed("maccms", host) {
			t.Fatalf("expected media host %q to remain allowlisted", host)
		}
	}
}

func TestCMSFetchAndItem(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api.php/provide/vod/" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("ac") {
		case "videolist":
			if r.URL.Query().Get("wd") != "测试" && r.URL.Query().Get("ids") != "42" {
				t.Errorf("unexpected query: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"code": 1, "msg": "数据列表", "page": "1", "pagecount": 3, "total": "21",
				"list": [{
					"vod_id": 42, "vod_name": "测试动画", "vod_pic": "//img.example/cover.jpg",
					"vod_content": "<p>简介 &amp; 说明</p>", "type_name": "动漫", "vod_year": "2026",
					"vod_remarks": "更新至2集", "vod_play_from": "m3u8$$$backup",
					"vod_play_url": "第01集$https://cdn.example/v1.m3u8#第02集$https://cdn.example/v2.m3u8$$$HD$https://cdn2.example/v1.mp4"
				}]
			}`))
		default:
			t.Errorf("unexpected action: %s", r.URL.RawQuery)
		}
	}))
	defer server.Close()
	service := testService(server)
	source := playbackdb.PlaybackCmsSource{
		ID: "11111111-1111-4111-8111-111111111111", Name: "测试采集源",
		BaseUrl: server.URL + "/api.php/provide/vod/",
	}
	response, err := service.fetchCMS(context.Background(), source, url.Values{
		"ac": {"videolist"}, "wd": {"测试"}, "pg": {"1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if int(response.PageCount) != 3 || int(response.Total) != 21 || len(response.List) != 1 {
		t.Fatalf("response = %+v", response)
	}
	work := cmsWorkFromVideo(response.List[0], source, 300)
	if work.ID != "42" || work.SourceID != source.ID || work.SourceName != "测试采集源" ||
		work.Title != "测试动画" || work.CoverURL != "https://img.example/cover.jpg" || work.Description != "简介 & 说明" {
		t.Fatalf("work = %+v", work)
	}
	item := cmsItemFromVideo(response.List[0], source)
	if item.Work.SourceID != source.ID || len(item.Lines) != 2 ||
		item.Lines[0].EpisodeCount != 2 || item.Lines[0].Episodes[1].Delivery != "hls" ||
		item.Lines[1].Episodes[0].Delivery != "mp4" {
		t.Fatalf("item = %+v", item)
	}
	raw, _ := json.Marshal(item)
	if strings.Contains(string(raw), "cdn.example/v1.m3u8") || strings.Contains(string(raw), "cdn2.example/v1.mp4") {
		t.Fatalf("CMS item leaked playable URL: %s", raw)
	}

	empty := &Service{}
	if result, err := empty.SearchCMS(context.Background(), "测试", 1, ""); err != nil ||
		result.Configured || len(result.Items) != 0 || len(result.FailedSources) != 0 {
		t.Fatalf("unconfigured search = %+v, %v", result, err)
	}
}

func TestCMSSourceValidationAndHosts(t *testing.T) {
	normalized, _, err := normalizeCMSBaseURL("HTTPS://Example.COM/api.php/provide/vod/?ac=list", false)
	if err != nil || normalized != "https://example.com/api.php/provide/vod/?ac=list" {
		t.Fatalf("normalized = %q, err = %v", normalized, err)
	}
	for _, raw := range []string{
		"http://example.com/api.php/provide/vod/",
		"https://user:pass@example.com/api.php/provide/vod/",
		"https://example.com/api.php/provide/vod/#fragment",
		"ftp://example.com/api.php/provide/vod/",
	} {
		if _, _, err := normalizeCMSBaseURL(raw, false); !hasCode(err, "PLAYBACK_CMS_SOURCE_INVALID") {
			t.Fatalf("accepted invalid CMS base URL %q: %v", raw, err)
		}
	}
	in, err := validateCMSSourceInput(CMSSourceInput{
		Name: "  备用源 ", BaseURL: "https://cms.example.com/api.php/provide/vod/",
		MediaHosts: []string{"*.cdn.example.com,video.example.com", "cdn.example.com"}, Priority: 20,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if in.Name != "备用源" || in.Priority != 20 ||
		strings.Join(in.MediaHosts, ",") != "cdn.example.com,video.example.com" {
		t.Fatalf("validated source = %+v", in)
	}
	if _, err := validateCMSSourceInput(CMSSourceInput{
		Name: "坏域名", BaseURL: "https://cms.example.com/", MediaHosts: []string{"https://cdn.example.com/a"},
	}, false); !hasCode(err, "PLAYBACK_CMS_SOURCE_INVALID") {
		t.Fatalf("invalid media host error = %v", err)
	}
	if _, err := validateCMSSourceInput(CMSSourceInput{
		Name: "坏通配符", BaseURL: "https://cms.example.com/", MediaHosts: []string{"*cdn.example.com"},
	}, false); !hasCode(err, "PLAYBACK_CMS_SOURCE_INVALID") {
		t.Fatalf("invalid wildcard host error = %v", err)
	}
	source := playbackdb.PlaybackCmsSource{
		BaseUrl: "https://cms.example.com/api.php/provide/vod/", MediaHosts: "cdn.example.com,video.example.com",
	}
	for _, host := range []string{"cms.example.com", "api.cms.example.com", "a.cdn.example.com", "video.example.com"} {
		if !cmsSourceAllowsHost(source, host) {
			t.Fatalf("expected host %q to be allowed", host)
		}
	}
	for _, host := range []string{"evil.example.com", "example.com.evil.test", "example.com"} {
		if cmsSourceAllowsHost(source, host) {
			t.Fatalf("expected host %q to be rejected", host)
		}
	}
}

func TestNormalizeLearnedCMSHost(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "vip.ffzy-play9.com", want: "vip.ffzy-play9.com", ok: true},
		{raw: " CDN.Example.COM. ", want: "cdn.example.com", ok: true},
		{raw: "xn--bcher-kva.example", want: "xn--bcher-kva.example", ok: true},
		{raw: "127.0.0.1", ok: false},
		{raw: "localhost", ok: false},
		{raw: "*.example.com", ok: false},
		{raw: "bad_host.example.com", ok: false},
		{raw: "-bad.example.com", ok: false},
		{raw: "bad-.example.com", ok: false},
		{raw: "bad..example.com", ok: false},
		{raw: "https://example.com", ok: false},
	} {
		got, ok := normalizeLearnedCMSHost(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("normalizeLearnedCMSHost(%q) = %q, %v; want %q, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCMSHostPolicyStrictAndAutoLearnWithoutDatabase(t *testing.T) {
	service := &Service{}
	source := playbackdb.PlaybackCmsSource{
		ID:         "11111111-1111-4111-8111-111111111111",
		BaseUrl:    "https://cms.example.com/api.php/provide/vod/",
		MediaHosts: "cdn.example.com", AutoLearnHosts: false,
	}
	policy, err := service.newCMSHostPolicy(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"cms.example.com", "api.cms.example.com", "a.cdn.example.com"} {
		if !policy.Allows(context.Background(), host) {
			t.Fatalf("expected host %q to be allowed by base policy", host)
		}
	}
	if policy.Allows(context.Background(), "vip.ffzy-play9.example.com") {
		t.Fatal("strict policy unexpectedly allowed an unlisted media host")
	}
	source.AutoLearnHosts = true
	policy, err = service.newCMSHostPolicy(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if policy.Allows(context.Background(), "vip.ffzy-play9.example.com") {
		t.Fatal("policy without database unexpectedly learned a media host")
	}
}

func TestDurationsWithinTolerance(t *testing.T) {
	if !durationsWithinTolerance(120000, 121500) || !durationsWithinTolerance(120000, 118000) {
		t.Fatal("expected durations within 2 seconds to match")
	}
	if durationsWithinTolerance(120000, 122500) || durationsWithinTolerance(0, 120000) {
		t.Fatal("expected mismatched durations to be rejected")
	}
}

func TestValidateSourceReport(t *testing.T) {
	valid := SourceReportInput{ReportID: "a1b88741-51ad-424d-892e-2adf65129a11", ErrorCode: "hls_manifest_load", Stage: "MANIFEST"}
	normalized, err := validateSourceReport(valid)
	if err != nil || normalized.ErrorCode != "HLS_MANIFEST_LOAD" || normalized.Stage != "manifest" {
		t.Fatalf("normalized = %+v, err = %v", normalized, err)
	}
	for _, bad := range []SourceReportInput{
		{ReportID: "bad", ErrorCode: "HLS_NETWORK", Stage: "manifest"},
		{ReportID: valid.ReportID, ErrorCode: "AUTOPLAY_BLOCKED", Stage: "playback"},
		{ReportID: valid.ReportID, ErrorCode: "HLS_NETWORK", Stage: "decode"},
	} {
		if _, err := validateSourceReport(bad); !hasCode(err, "PLAYBACK_REPORT_INVALID") {
			t.Fatalf("accepted invalid report %+v: %v", bad, err)
		}
	}
}

func TestImportCMSRequiresInputBeforeDatabase(t *testing.T) {
	service := testService(httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	if _, err := service.ImportCMS(context.Background(), "actor", CMSImportInput{VodID: "bad id", EpisodeIndices: []int{0}}); !hasCode(err, "PLAYBACK_CMS_INPUT") {
		t.Fatalf("invalid vod id error = %v", err)
	}
	if _, err := service.ImportCMS(context.Background(), "actor", CMSImportInput{VodID: "42"}); !hasCode(err, "PLAYBACK_CMS_INPUT") {
		t.Fatalf("empty selection error = %v", err)
	}
	if _, err := service.ImportCMS(context.Background(), "actor", CMSImportInput{VodID: "42", EpisodeIndices: []int{0}}); !hasCode(err, "PLAYBACK_CMS_NOT_CONFIGURED") {
		t.Fatalf("unconfigured import error = %v", err)
	}
}

func TestSessionJSONIncludesCandidateSources(t *testing.T) {
	session := Session{
		ResourceID: "resource", Kind: "external", Provider: "maccms", Delivery: "hls",
		URL: "https://cdn.example/a.m3u8", SourceID: "line-a", ExpiresAt: 1,
		Sources: []SessionSource{
			{ID: "line-a", Provider: "maccms", Delivery: "hls", VariantLabel: "主线路", URL: "https://cdn.example/a.m3u8", Priority: 10},
			{ID: "line-b", Provider: "maccms", Delivery: "hls", VariantLabel: "备用", URL: "https://cdn.example/b.m3u8", Priority: 20},
		},
	}
	raw, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"sources":[`) || !strings.Contains(text, `"source_id":"line-a"`) || !strings.Contains(text, "b.m3u8") {
		t.Fatalf("session json = %s", text)
	}
	if strings.Contains(text, "locator") {
		t.Fatalf("session json leaked internal field: %s", text)
	}
}
