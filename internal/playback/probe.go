package playback

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxPlaylistBytes              = 2 << 20
	playbackUserAgent             = "SyncRoom/1.0"
	defaultHLSSegmentProbeTimeout = 4 * time.Second
)

var errHLSSegmentProbeTimeout = errors.New("HLS segment probe timed out")

type mediaFacts struct {
	DurationMS  int64
	Width       int32
	Height      int32
	BitrateKbps int32
}

type durationProbe func(context.Context, string) (mediaFacts, error)

func newSafeHTTPClient(allowInsecure bool) *http.Client {
	proxyURL := configuredPlaybackProxy()
	proxyAddresses := playbackProxyAddresses(proxyURL)
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			if _, ok := proxyAddresses[address]; ok {
				return nil
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errBlockedAddress
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return errBlockedAddress
			}
			if blockedIP(ip) || isCarrierGradeNAT(ip) {
				return errBlockedAddress
			}
			return nil
		},
	}
	var proxy func(*http.Request) (*url.URL, error)
	if proxyURL != nil {
		proxy = http.ProxyURL(proxyURL)
	}
	transport := &http.Transport{
		Proxy:                 proxy,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          20,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			u := req.URL
			if u.User != nil || u.Hostname() == "" || u.Fragment != "" {
				return errBlockedAddress
			}
			if u.Scheme != "https" && !(allowInsecure && u.Scheme == "http") {
				return errors.New("redirect must use HTTPS")
			}
			if checkHost := hostPolicyFromContext(req.Context()); checkHost != nil &&
				!checkHost(strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))) {
				host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
				return sourceFault("PLAYBACK_HOST_NOT_ALLOWED", "播放来源重定向到了未授权域名 "+host, 502)
			}
			return nil
		},
	}
}

func configuredPlaybackProxy() *url.URL {
	raw := strings.TrimSpace(os.Getenv("PLAYBACK_PROXY_URL"))
	if raw == "" {
		return nil
	}
	proxy, err := url.Parse(raw)
	if err != nil || proxy.Hostname() == "" || proxy.Fragment != "" || proxy.RawQuery != "" ||
		(proxy.Path != "" && proxy.Path != "/") ||
		(proxy.Scheme != "http" && proxy.Scheme != "https") {
		slog.Warn("playback proxy ignored", "reason", "invalid PLAYBACK_PROXY_URL")
		return nil
	}
	return proxy
}

func playbackProxyAddresses(proxy *url.URL) map[string]struct{} {
	if proxy == nil {
		return nil
	}
	port := proxy.Port()
	if port == "" {
		port = "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
	}
	ips := make([]net.IP, 0, 2)
	if ip := net.ParseIP(proxy.Hostname()); ip != nil {
		ips = append(ips, ip)
	} else if resolved, err := net.LookupIP(proxy.Hostname()); err == nil {
		ips = append(ips, resolved...)
	}
	addresses := make(map[string]struct{}, len(ips))
	for _, ip := range ips {
		addresses[net.JoinHostPort(ip.String(), port)] = struct{}{}
	}
	return addresses
}

func newPlaybackRequest(ctx context.Context, method, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err == nil {
		req.Header.Set("User-Agent", playbackUserAgent)
	}
	return req, err
}

var errBlockedAddress = errors.New("blocked playback network address")

func blockedIP(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 0 || v4[0] == 127 || v4[0] >= 224
	}
	return false
}

func isCarrierGradeNAT(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

func (s *Service) fetchLimited(ctx context.Context, rawURL, accept string, limit int64, checkHost func(string) bool) ([]byte, string, error) {
	u, err := s.validateRemoteURL(rawURL, checkHost)
	if err != nil {
		return nil, "", err
	}
	ctx = withHostPolicy(ctx, checkHost)
	req, err := newPlaybackRequest(ctx, http.MethodGet, u.String())
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", accept)
	resp, err := s.client.Do(req)
	if err != nil {
		host := u.Hostname()
		return nil, "", probeClientError(ctx, err, "连接播放来源超时（"+host+"）", "无法连接播放来源（"+host+"）")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", sourceFault("PLAYBACK_PROBE_FAILED", "播放来源返回异常状态（HTTP "+strconv.Itoa(resp.StatusCode)+"）", 502)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, "", sourceFault("PLAYBACK_PROBE_FAILED", "播放来源响应过大或读取失败", 502)
	}
	return body, resp.Header.Get("Content-Type"), nil
}

func (s *Service) probeMediaURL(ctx context.Context, rawURL, delivery string, checkHost func(string) bool) (mediaFacts, error) {
	ctx = withHostPolicy(ctx, checkHost)
	if delivery == "hls" {
		return s.probeHLS(ctx, rawURL, checkHost)
	}
	if delivery != "mp4" {
		return mediaFacts{}, sourceFault("PLAYBACK_DELIVERY_INVALID", "不支持的播放格式", 400)
	}
	if err := s.probeMP4Range(ctx, rawURL, checkHost); err != nil {
		return mediaFacts{}, err
	}
	return s.probe(ctx, rawURL)
}

func (s *Service) probeMP4Range(ctx context.Context, rawURL string, checkHost func(string) bool) error {
	u, err := s.validateRemoteURL(rawURL, checkHost)
	if err != nil {
		return err
	}
	ctx = withHostPolicy(ctx, checkHost)
	req, err := newPlaybackRequest(ctx, http.MethodGet, u.String())
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-1023")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.client.Do(req)
	if err != nil {
		host := u.Hostname()
		return probeClientError(ctx, err, "读取播放来源超时（"+host+"）", "无法读取播放来源（"+host+"）")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return sourceFault("PLAYBACK_PROBE_FAILED", "播放来源无法访问（HTTP "+strconv.Itoa(resp.StatusCode)+"）", 502)
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if contentType != "" && !strings.Contains(contentType, "video/") &&
		!strings.Contains(contentType, "octet-stream") && !strings.Contains(contentType, "mp4") {
		return sourceFault("PLAYBACK_CONTENT_TYPE", "播放来源不是 MP4 媒体", 422)
	}
	if resp.StatusCode == http.StatusOK && !strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes") {
		return sourceFault("PLAYBACK_RANGE_UNSUPPORTED", "该来源不支持分段读取，无法保证拖动与晚加入同步", 422)
	}
	return nil
}

func (s *Service) probeHLS(ctx context.Context, rawURL string, checkHost func(string) bool) (mediaFacts, error) {
	ctx = withHostPolicy(ctx, checkHost)
	current := rawURL
	var facts mediaFacts
	for depth := 0; depth < 4; depth++ {
		u, err := s.validateRemoteURL(current, checkHost)
		if err != nil {
			return mediaFacts{}, err
		}
		body, _, err := s.fetchLimited(ctx, u.String(), "application/vnd.apple.mpegurl,application/x-mpegURL,*/*", maxPlaylistBytes, checkHost)
		if err != nil {
			return mediaFacts{}, err
		}
		text := strings.TrimPrefix(string(body), "\ufeff")
		if !strings.HasPrefix(strings.TrimSpace(text), "#EXTM3U") {
			return mediaFacts{}, sourceFault("PLAYBACK_HLS_INVALID", "HLS 清单格式无效", 422)
		}
		if err := s.validateHLSURIs(u, text, checkHost); err != nil {
			return mediaFacts{}, err
		}
		next, variant, master, err := parseHLSPlaylist(u, text)
		if err != nil {
			return mediaFacts{}, err
		}
		if master {
			current = next.String()
			facts = variant
			continue
		}
		if facts.Width == 0 {
			facts.Width, facts.Height, facts.BitrateKbps = variant.Width, variant.Height, variant.BitrateKbps
		}
		firstSegment, mediaDuration, err := parseHLSMediaPlaylist(u, text)
		if err != nil {
			return mediaFacts{}, err
		}
		if _, err := s.validateRemoteURL(firstSegment.String(), checkHost); err != nil {
			return mediaFacts{}, err
		}
		segmentTimedOut, err := s.probeSegment(ctx, firstSegment.String(), checkHost)
		if err != nil {
			return mediaFacts{}, err
		}
		facts.DurationMS = mediaDuration
		if segmentTimedOut {
			slog.Warn("playback HLS segment probe timed out", "host", firstSegment.Hostname())
			return facts, errHLSSegmentProbeTimeout
		}
		return facts, nil
	}
	return mediaFacts{}, sourceFault("PLAYBACK_HLS_INVALID", "HLS 主清单嵌套层级过多", 422)
}

func (s *Service) validateHLSURIs(base *url.URL, text string, checkHost func(string) bool) error {
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var reference string
		if strings.HasPrefix(line, "#") {
			if strings.Contains(line, "URI=") {
				reference = parseHLSAttributes(line)["URI"]
			}
		} else {
			reference = line
		}
		if reference == "" {
			continue
		}
		ref, err := url.Parse(reference)
		if err != nil {
			return sourceFault("PLAYBACK_HLS_INVALID", "HLS 清单中的地址无效", 422)
		}
		resolved := base.ResolveReference(ref)
		if _, err := s.validateRemoteURL(resolved.String(), checkHost); err != nil {
			return err
		}
	}
	return nil
}

func parseHLSAttributes(line string) map[string]string {
	out := map[string]string{}
	for _, item := range strings.Split(line, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(item), "=")
		if ok {
			out[strings.ToUpper(strings.TrimSpace(key))] = strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return out
}

func parseHLSPlaylist(base *url.URL, text string) (*url.URL, mediaFacts, bool, error) {
	scanner := bufio.NewScanner(strings.NewReader(text))
	var best *url.URL
	var bestFacts mediaFacts
	bestBandwidth := int64(-1)
	bestPixels := int64(-1)
	var pending mediaFacts
	var pendingBandwidth int64
	pendingReady := false
	master := strings.Contains(text, "#EXT-X-STREAM-INF:")
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			attrs := parseHLSAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			bw, _ := strconv.ParseInt(attrs["BANDWIDTH"], 10, 64)
			pendingBandwidth = bw
			pending = mediaFacts{BitrateKbps: int32(min(bw/1000, math.MaxInt32))}
			if resolution := strings.Split(strings.ToLower(attrs["RESOLUTION"]), "x"); len(resolution) == 2 {
				w, _ := strconv.Atoi(resolution[0])
				h, _ := strconv.Atoi(resolution[1])
				pending.Width, pending.Height = int32(w), int32(h)
			}
			pendingReady = true
			continue
		}
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		if !master || !pendingReady {
			continue
		}
		ref, err := url.Parse(line)
		if err != nil {
			return nil, mediaFacts{}, false, sourceFault("PLAYBACK_HLS_INVALID", "HLS 清单中的地址无效", 422)
		}
		resolved := base.ResolveReference(ref)
		if resolved.Scheme != "https" && resolved.Scheme != "http" {
			return nil, mediaFacts{}, false, sourceFault("PLAYBACK_HLS_INVALID", "HLS 清单包含不支持的协议", 422)
		}
		pixels := int64(pending.Width) * int64(pending.Height)
		if best == nil || pendingBandwidth > bestBandwidth || (pendingBandwidth == bestBandwidth && pixels > bestPixels) {
			best, bestFacts, bestBandwidth, bestPixels = resolved, pending, pendingBandwidth, pixels
		}
		pending = mediaFacts{}
		pendingReady = false
	}
	if master && best != nil {
		return best, bestFacts, true, nil
	}
	if master {
		return nil, mediaFacts{}, false, sourceFault("PLAYBACK_HLS_INVALID", "HLS 主清单中没有可用清晰度", 422)
	}
	return base, mediaFacts{}, false, nil
}

func parseHLSMediaPlaylist(base *url.URL, text string) (*url.URL, int64, error) {
	if !strings.Contains(text, "#EXT-X-ENDLIST") {
		return nil, 0, sourceFault("PLAYBACK_HLS_LIVE", "房间同步只支持点播 HLS，不支持直播清单", 422)
	}
	scanner := bufio.NewScanner(strings.NewReader(text))
	var total float64
	var firstSegment *url.URL
	segments := 0
	expectSegment := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			seconds, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
				return nil, 0, sourceFault("PLAYBACK_HLS_INVALID", "HLS 分片时长无效", 422)
			}
			if total+seconds > 7*24*3600 {
				return nil, 0, sourceFault("PLAYBACK_HLS_INVALID", "HLS 时长超出支持范围", 422)
			}
			total += seconds
			segments++
			expectSegment = true
		case strings.HasPrefix(line, "#") || line == "":
			continue
		case expectSegment:
			if firstSegment == nil {
				ref, err := url.Parse(line)
				if err != nil {
					return nil, 0, sourceFault("PLAYBACK_HLS_INVALID", "HLS 分片地址无效", 422)
				}
				firstSegment = base.ResolveReference(ref)
			}
			expectSegment = false
		}
	}
	if segments == 0 || total <= 0 || firstSegment == nil {
		return nil, 0, sourceFault("PLAYBACK_HLS_INVALID", "HLS 点播清单没有有效分片", 422)
	}
	return firstSegment, int64(math.Round(total * 1000)), nil
}

func (s *Service) probeSegment(ctx context.Context, rawURL string, checkHost func(string) bool) (bool, error) {
	u, err := s.validateRemoteURL(rawURL, checkHost)
	if err != nil {
		return false, err
	}
	ctx = withHostPolicy(ctx, checkHost)
	timeout := s.segmentProbeTimeout
	if timeout <= 0 {
		timeout = defaultHLSSegmentProbeTimeout
	}
	segmentCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := newPlaybackRequest(segmentCtx, http.MethodGet, u.String())
	if err != nil {
		return false, err
	}
	req.Header.Set("Range", "bytes=0-1023")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.client.Do(req)
	if err != nil {
		host := u.Hostname()
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		var networkErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout()) {
			return true, nil
		}
		return false, probeClientError(ctx, err, "读取 HLS 分片超时（"+host+"）", "无法读取 HLS 分片（"+host+"）")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return false, sourceFault("PLAYBACK_PROBE_FAILED", "HLS 分片无法访问（HTTP "+strconv.Itoa(resp.StatusCode)+"）", 502)
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/html") || strings.Contains(contentType, "application/json") {
		return false, sourceFault("PLAYBACK_CONTENT_TYPE", "HLS 分片不是受支持的媒体", 422)
	}
	return false, nil
}

func probeClientError(ctx context.Context, err error, timeoutMessage, fallbackMessage string) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return err
	}
	if fault, ok := asFault(err); ok {
		return fault
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return sourceFault("PLAYBACK_PROBE_FAILED", timeoutMessage, 502)
	}
	return sourceFault("PLAYBACK_PROBE_FAILED", fallbackMessage, 502)
}

func (s *Service) ffprobeDuration(ctx context.Context, rawURL string) (mediaFacts, error) {
	if s.probePath == "" {
		return mediaFacts{}, sourceFault("PLAYBACK_PROBE_UNAVAILABLE", "服务端未配置媒体时长探测", 503)
	}
	localURL, closeInput, err := s.probeInput(ctx, rawURL)
	if err != nil {
		return mediaFacts{}, err
	}
	defer closeInput()
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, s.probePath,
		"-v", "quiet", "-protocol_whitelist", "http,tcp", "-http_proxy", "",
		"-f", "mov", "-enable_drefs", "0", "-show_error",
		"-show_entries", "format=format_name,duration:stream=codec_type,codec_name,width,height,bit_rate",
		"-of", "json", localURL,
	).Output()
	if err != nil {
		return mediaFacts{}, sourceFault("PLAYBACK_PROBE_FAILED", "无法读取 MP4 时长或编码信息", 422)
	}
	var data struct {
		Format struct {
			Format   string `json:"format_name"`
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Type    string `json:"codec_type"`
			Codec   string `json:"codec_name"`
			Width   int32  `json:"width"`
			Height  int32  `json:"height"`
			BitRate string `json:"bit_rate"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &data); err != nil || !strings.Contains(data.Format.Format, "mp4") {
		return mediaFacts{}, sourceFault("PLAYBACK_UNSUPPORTED_MEDIA", "播放来源不是受支持的 MP4", 422)
	}
	seconds, err := strconv.ParseFloat(data.Format.Duration, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return mediaFacts{}, sourceFault("PLAYBACK_UNSUPPORTED_MEDIA", "MP4 时长无效", 422)
	}
	facts := mediaFacts{DurationMS: int64(math.Round(seconds * 1000))}
	video, audio := false, false
	for _, stream := range data.Streams {
		switch stream.Type {
		case "video":
			if stream.Codec != "" && stream.Codec != "h264" {
				return mediaFacts{}, sourceFault("PLAYBACK_UNSUPPORTED_MEDIA", "当前仅支持 H.264 视频", 422)
			}
			video = true
			facts.Width, facts.Height = stream.Width, stream.Height
			if rate, e := strconv.ParseInt(stream.BitRate, 10, 64); e == nil && rate > 0 {
				facts.BitrateKbps = int32(min(rate/1000, math.MaxInt32))
			}
		case "audio":
			if stream.Codec != "" && stream.Codec != "aac" {
				return mediaFacts{}, sourceFault("PLAYBACK_UNSUPPORTED_MEDIA", "当前仅支持 AAC 音频", 422)
			}
			audio = true
		}
	}
	_ = audio
	if !video {
		return mediaFacts{}, sourceFault("PLAYBACK_UNSUPPORTED_MEDIA", "播放来源没有视频轨", 422)
	}
	return facts, nil
}

func (s *Service) probeInput(ctx context.Context, upstream string) (string, func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	path := "/" + rand.Text()
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != path || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				http.NotFound(w, r)
				return
			}
			req, err := newPlaybackRequest(ctx, http.MethodGet, upstream)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if value := r.Header.Get("Range"); value != "" {
				req.Header.Set("Range", value)
			}
			req.Header.Set("Accept-Encoding", "identity")
			response, err := s.client.Do(req)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			for _, key := range []string{"Accept-Ranges", "Content-Length", "Content-Range", "Content-Type"} {
				if value := response.Header.Get(key); value != "" {
					w.Header().Set(key, value)
				}
			}
			w.WriteHeader(response.StatusCode)
			if r.Method == http.MethodGet {
				_, _ = io.Copy(w, response.Body)
			}
		}),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	return "http://" + listener.Addr().String() + path, func() {
		_ = server.Close()
		_ = listener.Close()
		<-done
	}, nil
}
