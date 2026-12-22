package learningaudit

import (
	"net/http"
	"testing"
	"time"
)

func TestConfiguredLearningProxy(t *testing.T) {
	t.Setenv("PLAYBACK_PROXY_URL", "http://127.0.0.1:10808")
	proxy := configuredLearningProxy()
	if proxy == nil || proxy.String() != "http://127.0.0.1:10808" {
		t.Fatalf("configuredLearningProxy() = %v", proxy)
	}
	for _, raw := range []string{
		"socks5://127.0.0.1:10808",
		"http://127.0.0.1:10808/?token=1",
		"http://127.0.0.1:10808/extra",
		"http://",
		"ftp://127.0.0.1:10808",
		"not a proxy",
	} {
		t.Setenv("PLAYBACK_PROXY_URL", raw)
		if got := configuredLearningProxy(); got != nil {
			t.Fatalf("configuredLearningProxy(%q) = %v, want nil", raw, got)
		}
	}
}

func TestNewHTTPClientUsesConfiguredProxy(t *testing.T) {
	t.Setenv("PLAYBACK_PROXY_URL", "http://127.0.0.1:10808")
	client := NewHTTPClient(time.Second)
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", client.Transport)
	}
	request, err := http.NewRequest(http.MethodGet, "https://ocw.mit.edu/courses/test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := transport.Proxy(request)
	if err != nil || proxy == nil || proxy.String() != "http://127.0.0.1:10808" {
		t.Fatalf("transport proxy = %v, %v", proxy, err)
	}
}
