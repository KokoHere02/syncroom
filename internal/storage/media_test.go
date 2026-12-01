package storage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestProbeInputRelaysRanges(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie.mp4" || r.URL.Query().Get("signature") != "test-signature" {
			t.Error("probe input lost the upstream object path or signature")
		}
		if r.Header.Get("Range") != "bytes=2-4" {
			t.Error("probe input did not forward Range")
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, "movie.mp4", time.Time{}, strings.NewReader("sample data"))
	}))
	defer source.Close()
	localURL, closeInput, err := openProbeInput(source.URL + "/movie.mp4?signature=test-signature")
	if err != nil {
		t.Fatal(err)
	}
	defer closeInput()
	req, err := http.NewRequest(http.MethodGet, localURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=2-4")
	res, err := source.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusPartialContent || res.Header.Get("Content-Range") != "bytes 2-4/11" || string(got) != "mpl" {
		t.Fatalf("bad range response: status=%d content-range=%q bytes=%q err=%v", res.StatusCode, res.Header.Get("Content-Range"), got, err)
	}
}

func TestPartSignature(t *testing.T) {
	s, err := New("sample-100", "ap-guangzhou", "example-id", "example-secret", "", "ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.SignPart(context.Background(), "media/x.mp4", "test-upload", 2, 123, "dGVzdA==")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("uploadId") != "test-upload" || q.Get("partNumber") != "2" {
		t.Fatal("missing multipart parameters")
	}
	for _, k := range []string{"uploadid", "partnumber"} {
		if !strings.Contains(q.Get("q-url-param-list"), k) {
			t.Fatalf("unsigned parameter %s", k)
		}
	}
	for _, k := range []string{"content-length", "content-md5", "host"} {
		if !strings.Contains(q.Get("q-header-list"), k) {
			t.Fatalf("unsigned header %s", k)
		}
	}
}

func TestProbeMetadata(t *testing.T) {
	var out probeOutput
	err := json.Unmarshal([]byte(`{"format":{"duration":"2.5","format_name":"mov,mp4","tags":{"major_brand":"isom"}},"streams":[{"codec_type":"video","codec_name":"h264"}]}`), &out)
	if err != nil {
		t.Fatal(err)
	}
	if ms, err := duration(out); err != nil || ms != 2500 {
		t.Fatal(ms, err)
	}
	out.Streams[0].Codec = "hevc"
	if _, err := duration(out); err != ErrUnsupported {
		t.Fatal("expected unsupported video")
	}
}
