package bilibili

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseReference(t *testing.T) {
	valid := map[string]Reference{
		"BV1xx411c7mD": {"BV1xx411c7mD", 1},
		"https://www.bilibili.com/video/BV1xx411c7mD?p=3&spm_id_from=test": {"BV1xx411c7mD", 3},
		"https://m.bilibili.com/video/BV1xx411c7mD/":                       {"BV1xx411c7mD", 1},
	}
	for raw, want := range valid {
		got, err := ParseReference(raw)
		if err != nil || got != want {
			t.Fatalf("ParseReference(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"", "BV123", "https://example.com/video/BV1xx411c7mD",
		"http://www.bilibili.com/video/BV1xx411c7mD",
		"https://www.bilibili.com/video/BV1xx411c7mD?p=0",
		"https://user@www.bilibili.com/video/BV1xx411c7mD",
	} {
		if _, err := ParseReference(raw); err == nil {
			t.Fatalf("ParseReference(%q) accepted invalid input", raw)
		}
	}
	reference := Reference{BVID: "BV1xx411c7mD", Page: 2}
	if got, err := ParseExternalID(ExternalID(reference)); err != nil || got != reference {
		t.Fatalf("external id round trip = %+v, %v", got, err)
	}
	if got, err := ParseLocator(Locator(reference)); err != nil || got != reference {
		t.Fatalf("locator round trip = %+v, %v", got, err)
	}
}

func TestSearchMergesYaohuTitlesWithPublicMetadata(t *testing.T) {
	yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != defaultSearchPath || r.URL.Query().Get("key") != "secret" ||
			r.URL.Query().Get("msg") != "线性代数" || r.URL.Query().Get("g") != "20" {
			t.Fatalf("unexpected search request %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"code":200,"msg":"请求成功","data":{"total":2,"results":[{"index":1,"title":"《线性代数》零基础","type":"视频"},{"index":2,"title":"矩阵与线性变换","type":"视频"}]}}`)
	}))
	defer yaohu.Close()
	public := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.SetCookie(w, &http.Cookie{Name: "buvid3", Value: "anonymous-test", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if _, err := r.Cookie("buvid3"); err != nil {
			http.Error(w, "risk control", http.StatusPreconditionFailed)
			return
		}
		if r.URL.Query().Get("search_type") != "video" || r.URL.Query().Get("page") != "1" {
			t.Fatalf("unexpected public search query")
		}
		fmt.Fprint(w, `{"code":0,"data":{"result":[{"bvid":"BV1aa411c7mD","title":"<em class=\"keyword\">线性代数</em>零基础","author":"数学老师","pic":"//i0.hdslb.com/a.jpg","duration":3600,"description":"入门课程"},{"bvid":"BV1bb411c7mD","title":"矩阵与线性变换","author":"线代老师","duration":"7200"}]}}`)
	}))
	defer public.Close()
	client := New(Options{
		BaseURL: yaohu.URL, APIKey: "secret", PublicSearchURL: public.URL + "/x/web-interface/search/type", HTTPClient: public.Client(),
		RequestInterval: -1, CacheSize: 4,
	})
	page, err := client.Search(context.Background(), "线性代数", 1)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Items) != 2 || page.Items[0].BVID != "BV1aa411c7mD" ||
		page.Items[0].Title != "《线性代数》零基础" || page.Items[0].Author != "数学老师" ||
		page.Items[0].CoverURL != "https://i0.hdslb.com/a.jpg" || page.Items[0].DurationMS != 3600000 {
		t.Fatalf("merged search page = %+v", page)
	}
	if page.Items[1].BVID != "BV1bb411c7mD" || page.Items[1].DurationMS != 7200000 {
		t.Fatalf("second merged item = %+v", page.Items[1])
	}
}

func TestResolveCachesAndRefreshesBeforeExpiry(t *testing.T) {
	var calls atomic.Int32
	yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != defaultResolvePath || r.URL.Query().Get("url") != "https://www.bilibili.com/video/BV1xx411c7mD?p=2" {
			t.Fatalf("unexpected resolve query")
		}
		call := calls.Add(1)
		fmt.Fprintf(w, `{"code":200,"data":{"title":"线性代数 第二讲","owner":{"name":"数学老师"},"duration":1800,"parts":[{"page":1,"part":"第一讲"},{"page":2,"part":"第二讲"}],"url":"https://media.example.com/lecture-%d.mp4?token=secret","quality":"720P"}}`, call)
	}))
	defer yaohu.Close()
	now := time.Unix(1_800_000_000, 0)
	var clock atomic.Int64
	clock.Store(now.UnixMilli())
	client := New(Options{
		BaseURL: yaohu.URL, APIKey: "secret", HTTPClient: yaohu.Client(), RequestInterval: -1,
		LinkTTL: time.Minute, RefreshMargin: 15 * time.Second, CacheSize: 2,
		Now: func() time.Time { return time.UnixMilli(clock.Load()) },
	})
	reference := Reference{BVID: "BV1xx411c7mD", Page: 2}
	first, err := client.Resolve(context.Background(), reference)
	if err != nil {
		t.Fatal(err)
	}
	if first.Delivery != DeliveryMP4 || first.Title != "线性代数 第二讲" || first.Author != "数学老师" ||
		first.DurationMS != 1800000 || len(first.Parts) != 2 || first.ExpiresAtMS != now.Add(time.Minute).UnixMilli() {
		t.Fatalf("resolved media = %+v", first)
	}
	if _, err = client.Resolve(context.Background(), reference); err != nil || calls.Load() != 1 {
		t.Fatalf("cache was not used: calls=%d err=%v", calls.Load(), err)
	}
	clock.Add(int64(50 * time.Second))
	second, err := client.Resolve(context.Background(), reference)
	if err != nil || calls.Load() != 2 || !strings.Contains(second.URL, "lecture-2.mp4") {
		t.Fatalf("refresh window did not refresh: calls=%d media=%+v err=%v", calls.Load(), second, err)
	}
}

func TestResolveSelectsPlayableVideoForRequestedPage(t *testing.T) {
	var calls atomic.Int32
	yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"code":200,"data":{"video_url":"https://media.example.com/page-1.mp4","videos":[`+
			`{"index":1,"title":"第一讲","url":"https://media.example.com/page-1.mp4"},`+
			`{"index":2,"title":"第二讲","url":"https://media.example.com/page-2.mp4"},`+
			`{"index":10,"title":"第十讲","url":"https://media.example.com/page-10.mp4"}]}}`)
	}))
	defer yaohu.Close()
	client := New(Options{
		BaseURL: yaohu.URL, APIKey: "secret", HTTPClient: yaohu.Client(),
		RequestInterval: -1, CacheSize: 4,
	})
	second, err := client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 2})
	if err != nil || second.URL != "https://media.example.com/page-2.mp4" {
		t.Fatalf("resolved page 2 = %+v, %v", second, err)
	}
	tenth, err := client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 10})
	if err != nil || tenth.URL != "https://media.example.com/page-10.mp4" {
		t.Fatalf("resolved page 10 = %+v, %v", tenth, err)
	}
	_, err = client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 9})
	typed, ok := AsError(err)
	if !ok || typed.Kind != KindUnsupported || calls.Load() != 3 {
		t.Fatalf("missing page error = %v, calls=%d", err, calls.Load())
	}
}

func TestResolveRejectsUnsupportedOrUnsafeMedia(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"dash", `{"code":200,"data":{"dash":{"video":[{"baseUrl":"https://media.example.com/video.m4s"}]}}}`},
		{"http", `{"code":200,"data":{"url":"http://media.example.com/video.mp4"}}`},
		{"private", `{"code":200,"data":{"url":"https://127.0.0.1/video.mp4"}}`},
		{"userinfo", `{"code":200,"data":{"url":"https://user:pass@cdn.example.com/video.mp4"}}`},
		{"headers", `{"code":200,"data":{"headers_required":true,"url":"https://cdn.example.com/video.mp4"}}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, test.body)
			}))
			defer yaohu.Close()
			client := New(Options{BaseURL: yaohu.URL, APIKey: "secret", HTTPClient: yaohu.Client(), RequestInterval: -1})
			_, err := client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 1})
			var typed *Error
			if !errors.As(err, &typed) || typed.Kind != KindUnsupported {
				t.Fatalf("error = %v, want unsupported", err)
			}
		})
	}
}

func TestResolveMapsCredentialAndQuotaErrors(t *testing.T) {
	for _, test := range []struct {
		body string
		kind string
	}{
		{`{"code":403,"msg":"请求密钥KEY不正确！"}`, KindConfig},
		{`{"code":429,"msg":"今日额度已用完"}`, KindQuota},
		{`{"code":500,"msg":"服务繁忙"}`, KindUpstream},
	} {
		yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, test.body)
		}))
		client := New(Options{BaseURL: yaohu.URL, APIKey: "secret", HTTPClient: yaohu.Client(), RequestInterval: -1})
		_, err := client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 1})
		typed, ok := AsError(err)
		if !ok || typed.Kind != test.kind {
			t.Fatalf("body=%s error=%v, want kind %s", test.body, err, test.kind)
		}
		yaohu.Close()
	}
}

func TestResolveExplicitExpiredLinkIsRejected(t *testing.T) {
	yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":200,"data":{"expires_at_ms":1000,"url":"https://cdn.example.com/video.mp4"}}`)
	}))
	defer yaohu.Close()
	client := New(Options{
		BaseURL: yaohu.URL, APIKey: "secret", HTTPClient: yaohu.Client(), RequestInterval: -1,
		Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
	})
	_, err := client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 1})
	typed, ok := AsError(err)
	if !ok || typed.Code != "BILIBILI_MEDIA_EXPIRED" {
		t.Fatalf("error = %v", err)
	}
}

func TestMetadataParsesPartsAsEpisodes(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/x/web-interface/view" || r.URL.Query().Get("bvid") != "BV1TJxCzSEEZ" {
			t.Fatalf("unexpected metadata request: %s", r.URL.String())
		}
		fmt.Fprint(w, `{"code":0,"data":{"bvid":"BV1TJxCzSEEZ","title":"AI+Java 零基础课程","desc":"完整课程","owner":{"name":"黑马程序员"},"pic":"http://i0.hdslb.com/course.jpg","duration":45,"pages":[{"page":2,"part":"第二讲","duration":20},{"page":1,"part":"第一讲","duration":25}]}}`)
	}))
	defer server.Close()
	client := New(Options{
		PublicSearchURL: server.URL + "/x/web-interface/search/type",
		PublicViewURL:   server.URL + "/x/web-interface/view",
		HTTPClient:      server.Client(), RequestInterval: -1,
	})
	metadata, err := client.Metadata(context.Background(), "BV1TJxCzSEEZ")
	if err != nil {
		t.Fatal(err)
	}
	if metadata.BVID != "BV1TJxCzSEEZ" || metadata.Title != "AI+Java 零基础课程" ||
		metadata.Description != "完整课程" || metadata.Author != "黑马程序员" ||
		metadata.CoverURL != "https://i0.hdslb.com/course.jpg" || metadata.DurationMS != 45000 {
		t.Fatalf("metadata = %+v", metadata)
	}
	if len(metadata.Parts) != 2 || metadata.Parts[0].Page != 1 || metadata.Parts[0].Title != "第一讲" ||
		metadata.Parts[0].DurationMS != 25000 || len(metadata.Episodes) != 2 {
		t.Fatalf("parts = %+v, episodes = %+v", metadata.Parts, metadata.Episodes)
	}
	if episode := metadata.Episodes[1]; episode.BVID != "BV1TJxCzSEEZ" || episode.Page != 2 ||
		episode.Title != "第二讲" || episode.VideoTitle != "AI+Java 零基础课程" ||
		episode.DurationMS != 20000 || episode.Author != "黑马程序员" {
		t.Fatalf("episode = %+v", episode)
	}
}

func TestResolveClientTimeoutIsNotReportedAsCanceled(t *testing.T) {
	yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(200 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer yaohu.Close()
	client := New(Options{
		BaseURL: yaohu.URL, APIKey: "secret", RequestInterval: -1,
		HTTPClient: &http.Client{Timeout: 20 * time.Millisecond},
	})
	_, err := client.Resolve(context.Background(), Reference{BVID: "BV1xx411c7mD", Page: 1})
	typed, ok := AsError(err)
	if !ok || typed.Code != "BILIBILI_TIMEOUT" || typed.Kind != KindTimeout {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestResolveCanceledContextIsReportedAsCanceled(t *testing.T) {
	yaohu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer yaohu.Close()
	client := New(Options{
		BaseURL: yaohu.URL, APIKey: "secret", HTTPClient: yaohu.Client(), RequestInterval: -1,
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.Resolve(ctx, Reference{BVID: "BV1xx411c7mD", Page: 1})
	typed, ok := AsError(err)
	if !ok || typed.Code != "BILIBILI_CANCELED" || typed.Kind != KindBusy {
		t.Fatalf("canceled error = %v", err)
	}
}

func TestMetadataParsesCollectionSectionsAndNestedParts(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":0,"data":{"bvid":"BV1mN411r7VM","title":"合集入口","owner":{"name":"主讲人"},"ugc_season":{"id":5525752,"title":"Java 入门全集","sections":[{"episodes":[{"bvid":"BV1aa411c7mD","title":"合集第一讲","arc":{"title":"合集第一讲","author":"主讲人","pic":"//i0.hdslb.com/a.jpg","duration":600},"page":{"page":1,"part":"全集","duration":600},"pages":[{"page":1,"part":"上","duration":300},{"page":2,"part":"下","duration":300}]},{"bvid":"BV1bb411c7mD","arc":{"title":"合集第二讲","duration":900},"page":{"page":1,"part":"正课","duration":900}}]},{"episodes":[{"bvid":"BV1aa411c7mD","title":"重复条目","pages":[{"page":1,"part":"重复","duration":300}]}]}]}}}`)
	}))
	defer server.Close()
	client := New(Options{
		PublicSearchURL: server.URL + "/x/web-interface/search/type",
		PublicViewURL:   server.URL + "/x/web-interface/view",
		HTTPClient:      server.Client(), RequestInterval: -1,
	})
	metadata, err := client.Metadata(context.Background(), "BV1mN411r7VM")
	if err != nil {
		t.Fatal(err)
	}
	if metadata.CollectionTitle != "Java 入门全集" || len(metadata.Episodes) != 3 {
		t.Fatalf("metadata = %+v", metadata)
	}
	first, second, third := metadata.Episodes[0], metadata.Episodes[1], metadata.Episodes[2]
	if first.BVID != "BV1aa411c7mD" || first.Page != 1 || first.Title != "上" ||
		first.VideoTitle != "合集第一讲" || first.DurationMS != 300000 ||
		first.CoverURL != "https://i0.hdslb.com/a.jpg" || first.Author != "主讲人" {
		t.Fatalf("first episode = %+v", first)
	}
	if second.BVID != "BV1aa411c7mD" || second.Page != 2 || second.Title != "下" ||
		second.DurationMS != 300000 {
		t.Fatalf("second episode = %+v", second)
	}
	if third.BVID != "BV1bb411c7mD" || third.Page != 1 || third.Title != "正课" ||
		third.VideoTitle != "合集第二讲" || third.DurationMS != 900000 {
		t.Fatalf("third episode = %+v", third)
	}
}

func TestMetadataRetriesAfterPreconditionAndMapsErrors(t *testing.T) {
	var viewCalls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.SetCookie(w, &http.Cookie{Name: "buvid3", Value: "metadata-test", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Query().Get("bvid") == "BV1nd411c7mD" {
			fmt.Fprint(w, `{"code":-404,"message":"什么都木有"}`)
			return
		}
		viewCalls.Add(1)
		if _, err := r.Cookie("buvid3"); err != nil {
			http.Error(w, "risk control", http.StatusPreconditionFailed)
			return
		}
		fmt.Fprint(w, `{"code":0,"data":{"bvid":"BV1xx411c7mD","title":"重试成功","pages":[{"page":1,"part":"正片","duration":10}]}}`)
	}))
	defer server.Close()
	client := New(Options{
		PublicSearchURL: server.URL + "/x/web-interface/search/type",
		PublicViewURL:   server.URL + "/x/web-interface/view",
		HTTPClient:      server.Client(), RequestInterval: -1,
	})
	metadata, err := client.Metadata(context.Background(), "BV1xx411c7mD")
	if err != nil || metadata.Title != "重试成功" || viewCalls.Load() != 2 {
		t.Fatalf("metadata = %+v, calls=%d, err=%v", metadata, viewCalls.Load(), err)
	}
	if _, err = client.Metadata(context.Background(), "BV1nd411c7mD"); err == nil {
		t.Fatal("not-found response accepted")
	} else if typed, ok := AsError(err); !ok || typed.Code != "BILIBILI_SOURCE_NOT_FOUND" {
		t.Fatalf("not-found error = %v", err)
	}
}
