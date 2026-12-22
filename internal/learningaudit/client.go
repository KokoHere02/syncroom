package learningaudit

import (
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// NewHTTPClient builds an HTTP client for learning providers and playback
// resolution. It uses PLAYBACK_PROXY_URL when configured, otherwise keeps the
// standard environment proxy behavior of http.DefaultTransport.
func NewHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy := configuredLearningProxy(); proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

func configuredLearningProxy() *url.URL {
	raw := strings.TrimSpace(os.Getenv("PLAYBACK_PROXY_URL"))
	if raw == "" {
		return nil
	}
	proxy, err := url.Parse(raw)
	if err != nil || proxy.Hostname() == "" || proxy.Fragment != "" || proxy.RawQuery != "" ||
		(proxy.Path != "" && proxy.Path != "/") ||
		(proxy.Scheme != "http" && proxy.Scheme != "https") {
		slog.Warn("learning proxy ignored", "reason", "invalid PLAYBACK_PROXY_URL")
		return nil
	}
	return proxy
}
