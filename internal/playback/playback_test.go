package playback

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProviderHostAllowlist(t *testing.T) {
	cases := []struct {
		provider string
		host     string
		want     bool
	}{
		{"cs50", "cs50.harvard.edu", true},
		{"cs50", "CDN.CS50.NET.", true},
		{"cs50", "evil-cs50.net", false},
		{"mit_ocw", "ocw.mit.edu", true},
		{"mit_ocw", "ia801.us.archive.org", true},
		{"mit_ocw", "archive.org", true},
		{"internet_archive", "dn790007.ca.archive.org", true},
		{"internet_archive", "notarchive.org", false},
		{"blender", "download.blender.org", true},
		{"blender", "blender.org.evil.test", false},
		{"cos", "cos.example.com", false},
		{"unknown", "cs50.harvard.edu", false},
	}
	for _, tc := range cases {
		if got := hostAllowed(tc.provider, tc.host); got != tc.want {
			t.Fatalf("hostAllowed(%q, %q) = %v, want %v", tc.provider, tc.host, got, tc.want)
		}
	}
}

func TestValidateRemoteURL(t *testing.T) {
	strict := &Service{}
	if _, err := strict.validateRemoteURL("https://cs50.harvard.edu/x.mp4", func(host string) bool { return hostAllowed("cs50", host) }); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"http://cs50.harvard.edu/x.mp4",
		"https://user:pass@cs50.harvard.edu/x.mp4",
		"https://cs50.harvard.edu/x.mp4#fragment",
	} {
		if _, err := strict.validateRemoteURL(raw, nil); err == nil {
			t.Fatalf("accepted invalid URL %q", raw)
		}
	}
	if _, err := strict.validateRemoteURL("https://evil.test/x.mp4", func(host string) bool { return hostAllowed("cs50", host) }); !hasCode(err, "PLAYBACK_HOST_NOT_ALLOWED") ||
		!strings.Contains(err.Error(), "evil.test") {
		t.Fatal("accepted host outside provider allowlist")
	}
}

func TestParseArchiveLocatorAndResolution(t *testing.T) {
	identifier, file, err := parseArchiveLocator("cs50-2024|lecture 01.mp4")
	if err != nil || identifier != "cs50-2024" || file != "lecture 01.mp4" {
		t.Fatal(identifier, file, err)
	}
	identifier, file, err = parseArchiveLocator("cs50-2024/lecture.mp4")
	if err != nil || identifier != "cs50-2024" || file != "lecture.mp4" {
		t.Fatal(identifier, file, err)
	}
	for _, raw := range []string{"", "|file.mp4", "id|bad?name.mp4", "bad/id|file.mp4", "id|bad#fragment"} {
		if _, _, err := parseArchiveLocator(raw); err == nil {
			t.Fatalf("accepted locator %q", raw)
		}
	}
	if got := archiveDownloadURL("cs50-2024", "lecture 01.mp4"); got != "https://archive.org/download/cs50-2024/lecture%2001.mp4" {
		t.Fatal(got)
	}
	s := &Service{}
	resolved, err := s.resolveLocator(context.Background(), "internet_archive", "external_id", "cs50-2024|lecture.mp4")
	if err != nil || resolved != "https://archive.org/download/cs50-2024/lecture.mp4" || strings.Contains(resolved, "|") {
		t.Fatal(resolved, err)
	}
}

func TestBlockedNetworkAddresses(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"100.64.0.1", "100.127.255.254", "0.0.0.0", "224.0.0.1", "::1", "fc00::1", "fe80::1",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil || !(blockedIP(ip) || isCarrierGradeNAT(ip)) {
			t.Fatalf("%s should be blocked", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "100.128.0.1", "2606:4700:4700::1111"} {
		ip := net.ParseIP(raw)
		if ip == nil || blockedIP(ip) || isCarrierGradeNAT(ip) {
			t.Fatalf("%s should be allowed", raw)
		}
	}
}

func TestRedirectHostPolicy(t *testing.T) {
	client := newSafeHTTPClient(true)
	policy := func(host string) bool { return hostAllowed("cs50", host) }
	ctx := withHostPolicy(context.Background(), policy)
	allowed := httptest.NewRequest(http.MethodGet, "https://cdn.cs50.net/lecture.mp4", nil).WithContext(ctx)
	if err := client.CheckRedirect(allowed, nil); err != nil {
		t.Fatal(err)
	}
	denied := httptest.NewRequest(http.MethodGet, "https://evil.test/lecture.mp4", nil).WithContext(ctx)
	if err := client.CheckRedirect(denied, nil); !hasCode(err, "PLAYBACK_HOST_NOT_ALLOWED") {
		t.Fatalf("expected redirect host rejection, got %v", err)
	}
}

func testService(server *httptest.Server) *Service {
	return &Service{
		client:        server.Client(),
		allowInsecure: true,
		durationProbe: func(context.Context, string) (mediaFacts, error) {
			return mediaFacts{DurationMS: 120000, Width: 1280, Height: 720, BitrateKbps: 1500}, nil
		},
	}
}

func TestProbeMP4Range(t *testing.T) {
	mode := "ok"
	var rangeHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader = r.Header.Get("Range")
		switch mode {
		case "ok":
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range", "bytes 0-1023/120000")
			w.WriteHeader(http.StatusPartialContent)
		case "no-range":
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
		case "html-full":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
		case "html":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusPartialContent)
		}
	}))
	defer server.Close()
	s := testService(server)
	facts, err := s.probeMediaURL(context.Background(), server.URL+"/video.mp4", "mp4", nil)
	if err != nil || facts.DurationMS != 120000 || facts.Width != 1280 || rangeHeader != "bytes=0-1023" {
		t.Fatal(facts, err, rangeHeader)
	}
	mode = "no-range"
	if _, err := s.probeMediaURL(context.Background(), server.URL+"/video.mp4", "mp4", nil); !hasCode(err, "PLAYBACK_RANGE_UNSUPPORTED") {
		t.Fatal("expected range failure", err)
	}
	mode = "html-full"
	if _, err := s.probeMediaURL(context.Background(), server.URL+"/video.mp4", "mp4", nil); !hasCode(err, "PLAYBACK_CONTENT_TYPE") {
		t.Fatal("expected HTML page to fail content type before range check", err)
	}
	mode = "html"
	if _, err := s.probeMediaURL(context.Background(), server.URL+"/video.mp4", "mp4", nil); !hasCode(err, "PLAYBACK_CONTENT_TYPE") {
		t.Fatal("expected content type failure", err)
	}
	if _, err := s.probeMediaURL(context.Background(), server.URL+"/video.mp4", "dash", nil); !hasCode(err, "PLAYBACK_DELIVERY_INVALID") {
		t.Fatal("expected delivery failure", err)
	}
}

func hasCode(err error, code string) bool {
	var fault *Fault
	return errors.As(err, &fault) && fault.Code == code
}

type timeoutProbeError struct{}

func (timeoutProbeError) Error() string   { return "timeout" }
func (timeoutProbeError) Timeout() bool   { return true }
func (timeoutProbeError) Temporary() bool { return true }

func TestProbeClientErrorReportsHostTimeout(t *testing.T) {
	err := probeClientError(
		context.Background(),
		timeoutProbeError{},
		"读取 HLS 分片超时（cdn.example）",
		"无法读取 HLS 分片（cdn.example）",
	)
	if !hasCode(err, "PLAYBACK_PROBE_FAILED") || !strings.Contains(err.Error(), "cdn.example") ||
		!strings.Contains(err.Error(), "超时") {
		t.Fatalf("probe error = %v", err)
	}
}

func TestPlaybackProxyAndUserAgent(t *testing.T) {
	var gotUA, gotHost, gotRange string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotHost = r.Host
		gotRange = r.Header.Get("Range")
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-1023/120000")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer proxy.Close()
	t.Setenv("PLAYBACK_PROXY_URL", proxy.URL)

	service := &Service{client: newSafeHTTPClient(true), allowInsecure: true}
	policy := func(host string) bool { return host == "media.test" }
	err := service.probeMP4Range(context.Background(), "http://media.test/video.mp4", policy)
	if err != nil {
		t.Fatal(err)
	}
	if gotUA != playbackUserAgent || gotHost != "media.test" || gotRange != "bytes=0-1023" {
		t.Fatalf("proxied request = ua %q, host %q, range %q", gotUA, gotHost, gotRange)
	}
}

func TestProbeHLSPicksHighestVariantAndRejectsLive(t *testing.T) {
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		switch r.URL.Path {
		case "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=640x360\nlow/index.m3u8\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=2500000,RESOLUTION=1920x1080\nhigh/index.m3u8\n"))
		case "/high/index.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg0.ts\n#EXTINF:6.0,\nseg1.ts\n#EXT-X-ENDLIST\n"))
		case "/live.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg0.ts\n"))
		case "/not-hls.m3u8":
			_, _ = w.Write([]byte("not a playlist"))
		default:
			w.Header().Set("Content-Type", "video/mp2t")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(make([]byte, 16))
		}
	}))
	defer server.Close()
	s := testService(server)
	facts, err := s.probeHLS(context.Background(), server.URL+"/master.m3u8", nil)
	if err != nil || facts.DurationMS != 10000 || facts.Width != 1920 || facts.Height != 1080 || facts.BitrateKbps != 2500 {
		t.Fatal(facts, err)
	}
	if len(requested) < 3 || requested[1] != "/high/index.m3u8" {
		t.Fatal(requested)
	}
	if _, err := s.probeHLS(context.Background(), server.URL+"/live.m3u8", nil); !hasCode(err, "PLAYBACK_HLS_LIVE") {
		t.Fatal("live playlist should be rejected", err)
	}
	if _, err := s.probeHLS(context.Background(), server.URL+"/not-hls.m3u8", nil); !hasCode(err, "PLAYBACK_HLS_INVALID") {
		t.Fatal("invalid playlist should be rejected", err)
	}
}

func TestProbeHLSRejectsVariantOutsideProviderHosts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=640x360\nhttps://evil.test/high.m3u8\n"))
	}))
	defer server.Close()
	s := testService(server)
	policy := func(host string) bool { return host == "127.0.0.1" }
	if _, err := s.probeHLS(context.Background(), server.URL+"/master.m3u8", policy); !hasCode(err, "PLAYBACK_HOST_NOT_ALLOWED") {
		t.Fatalf("expected variant host rejection, got %v", err)
	}
}

func TestProbeHLSToleratesSlowSegmentAsSoftTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nslow.ts\n#EXT-X-ENDLIST\n"))
		case "/slow.ts":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service := testService(server)
	service.segmentProbeTimeout = 50 * time.Millisecond
	facts, err := service.probeHLS(context.Background(), server.URL+"/index.m3u8", nil)
	if !errors.Is(err, errHLSSegmentProbeTimeout) || facts.DurationMS != 4000 {
		t.Fatalf("slow segment probe = facts %+v, err %v", facts, err)
	}
}

func TestProbeHLSRejectsHTMLSegment(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.m3u8" {
			_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:4.0,\nseg.ts\n#EXT-X-ENDLIST\n"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>ad</html>"))
	}))
	defer server.Close()
	service := testService(server)
	if _, err := service.probeHLS(context.Background(), server.URL+"/index.m3u8", nil); !hasCode(err, "PLAYBACK_CONTENT_TYPE") || errors.Is(err, errHLSSegmentProbeTimeout) {
		t.Fatalf("HTML segment error = %v", err)
	}
}

func TestSessionJSONDoesNotExposeLocator(t *testing.T) {
	session := Session{
		ResourceID: "resource", Kind: "external", Provider: "internet_archive", Delivery: "mp4",
		URL: "https://archive.org/download/item/file.mp4", ExpiresAt: 1,
	}
	raw, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "locator") || strings.Contains(string(raw), "item|file.mp4") {
		t.Fatal(string(raw))
	}
}
