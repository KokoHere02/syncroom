package storage

import (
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
	"os/exec"
	"strconv"
	"strings"
	"time"

	cos "github.com/tencentyun/cos-go-sdk-v5"
)

const URLTTL = 15 * time.Minute

var ErrUnsupported = errors.New("unsupported media")
var ErrProbe = errors.New("media probe unavailable")

type Store struct {
	client   *cos.Client
	playback *cos.Client
	probe    string
}

func New(bucket, region, id, secret, origin, probe string) (*Store, error) {
	endpoint := "https://" + bucket + ".cos." + region + ".myqcloud.com"
	if origin == "" {
		origin = endpoint
	}
	client := func(raw string) (*cos.Client, error) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
			return nil, errors.New("invalid COS origin")
		}
		return cos.NewClient(&cos.BaseURL{BucketURL: u}, &http.Client{Timeout: 90 * time.Second, Transport: &cos.AuthorizationTransport{SecretID: id, SecretKey: secret}}), nil
	}
	api, err := client(endpoint)
	if err != nil {
		return nil, err
	}
	read, err := client(origin)
	if err != nil {
		return nil, err
	}
	return &Store{api, read, probe}, nil
}

func (s *Store) Begin(ctx context.Context, key string) (string, error) {
	result, _, err := s.client.Object.InitiateMultipartUpload(ctx, key, &cos.InitiateMultipartUploadOptions{ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: "video/mp4"}})
	if err != nil {
		return "", err
	}
	return result.UploadID, nil
}

func (s *Store) Abort(ctx context.Context, key, id string) error {
	_, err := s.client.Object.AbortMultipartUpload(ctx, key, id)
	return err
}

func (s *Store) Delete(ctx context.Context, key string) error {
	_, err := s.client.Object.Delete(ctx, key)
	if Missing(err) {
		return nil
	}
	return err
}

// DeleteCovers removes cover revisions under a deleted asset's exclusive prefix.
func (s *Store) DeleteCovers(ctx context.Context, asset, sample string) error {
	prefix := "covers/" + asset + "/"
	options := &cos.BucketGetOptions{Prefix: prefix, MaxKeys: 100}
	for {
		page, _, err := s.client.Bucket.Get(ctx, options)
		if err != nil {
			return err
		}
		for _, item := range page.Contents {
			if item.Key != sample && strings.HasPrefix(item.Key, prefix) {
				if err = s.Delete(ctx, item.Key); err != nil {
					return err
				}
			}
		}
		if !page.IsTruncated {
			return nil
		}
		if page.NextMarker == "" || page.NextMarker == options.Marker {
			return errors.New("invalid cover pagination")
		}
		options.Marker = page.NextMarker
	}
}

func Missing(err error) bool {
	var e *cos.ErrorResponse
	return errors.As(err, &e) && e.Response != nil && e.Response.StatusCode == 404
}

func (s *Store) Parts(ctx context.Context, key, id string) ([]cos.Object, error) {
	var parts []cos.Object
	opts := &cos.ObjectListPartsOptions{}
	for {
		page, _, err := s.client.Object.ListParts(ctx, key, id, opts)
		if err != nil {
			return nil, err
		}
		parts = append(parts, page.Parts...)
		if !page.IsTruncated {
			return parts, nil
		}
		if page.NextPartNumberMarker == "" || page.NextPartNumberMarker == opts.PartNumberMarker {
			return nil, errors.New("invalid COS page")
		}
		opts.PartNumberMarker = page.NextPartNumberMarker
	}
}

func (s *Store) SignPart(ctx context.Context, key, id string, n int, size int64, md5 string) (string, error) {
	q := url.Values{"uploadId": {id}, "partNumber": {strconv.Itoa(n)}}
	h := http.Header{"Content-Md5": {md5}, "Content-Length": {strconv.FormatInt(size, 10)}}
	u, err := s.client.Object.GetPresignedURL3(ctx, "PUT", key, URLTTL, &cos.PresignedURLOptions{Query: &q, Header: &h})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *Store) Complete(ctx context.Context, key, id string, parts []cos.Object) error {
	manifest := make([]cos.Object, len(parts))
	for i, p := range parts {
		manifest[i] = cos.Object{PartNumber: p.PartNumber, ETag: p.ETag}
	}
	_, _, err := s.client.Object.CompleteMultipartUpload(ctx, key, id, &cos.CompleteMultipartUploadOptions{Parts: manifest})
	return err
}

func (s *Store) Size(ctx context.Context, key string) (int64, error) {
	r, err := s.client.Object.Head(ctx, key, nil)
	if err != nil {
		return 0, err
	}
	return r.ContentLength, nil
}

func (s *Store) ReadURL(ctx context.Context, key string) (string, error) {
	return signedReadURL(ctx, s.playback, key)
}

func signedReadURL(ctx context.Context, client *cos.Client, key string) (string, error) {
	u, err := client.Object.GetPresignedURL3(ctx, http.MethodGet, key, URLTTL, nil)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *Store) Cover(ctx context.Context, key, kind string, r io.Reader) error {
	_, err := s.client.Object.Put(ctx, key, r, &cos.ObjectPutOptions{ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: kind}})
	return err
}

type probeOutput struct {
	Format struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
		Tags     struct {
			Brand string `json:"major_brand"`
		} `json:"tags"`
	} `json:"format"`
	Streams []struct {
		Type  string `json:"codec_type"`
		Codec string `json:"codec_name"`
	} `json:"streams"`
	Error struct {
		Code int `json:"code"`
	} `json:"error"`
}

func (s *Store) Probe(ctx context.Context, key string) (int64, error) {
	u, err := signedReadURL(ctx, s.client, key)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	localURL, closeInput, err := openProbeInput(u)
	if err != nil {
		slog.WarnContext(ctx, "could not start local media probe input")
		return 0, ErrProbe
	}
	defer closeInput()
	// Force the MP4 demuxer and keep external media references disabled.
	out, err := exec.CommandContext(ctx, s.probe,
		"-v", "quiet", "-protocol_whitelist", "http,tcp", "-http_proxy", "",
		"-f", "mov", "-enable_drefs", "0", "-show_error",
		"-show_entries", "format=format_name,duration:format_tags=major_brand:stream=codec_type,codec_name",
		"-of", "json", localURL,
	).Output()
	var data probeOutput
	parseErr := json.Unmarshal(out, &data)
	if err != nil {
		if parseErr == nil && data.Error.Code == -1094995529 {
			return 0, ErrUnsupported
		}
		// The process arguments and stderr may include the signed COS URL.
		var exit *exec.ExitError
		switch {
		case ctx.Err() != nil:
			slog.WarnContext(ctx, "media probe interrupted", "reason", ctx.Err().Error())
		case errors.As(err, &exit):
			slog.WarnContext(ctx, "media probe exited", "exit_code", exit.ExitCode(), "media_error_code", data.Error.Code)
		default:
			slog.WarnContext(ctx, "could not start media probe")
		}
		return 0, ErrProbe
	}
	if parseErr != nil {
		slog.WarnContext(ctx, "media probe returned invalid JSON")
		return 0, ErrProbe
	}
	return duration(data)
}

// openProbeInput preserves byte-range seeking. Go verifies the COS TLS
// connection using the system trust store, and the signed URL stays in Go.
func openProbeInput(upstream string) (string, func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	path := "/" + rand.Text()
	client := &http.Client{
		Timeout: 45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != path || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				http.NotFound(w, r)
				return
			}
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream, nil)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if value := r.Header.Get("Range"); value != "" {
				req.Header.Set("Range", value)
			}
			req.Header.Set("Accept-Encoding", "identity")
			response, err := client.Do(req)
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

func duration(data probeOutput) (int64, error) {
	seconds, err := strconv.ParseFloat(data.Format.Duration, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < .001 || seconds >= float64(math.MaxInt64)/1000 || !strings.Contains(data.Format.Name, "mp4") || !mp4Brand(data.Format.Tags.Brand) {
		return 0, ErrUnsupported
	}
	video := false
	for _, stream := range data.Streams {
		switch stream.Type {
		case "video":
			if stream.Codec != "h264" {
				return 0, ErrUnsupported
			}
			video = true
		case "audio":
			if stream.Codec != "aac" {
				return 0, ErrUnsupported
			}
		}
	}
	if !video {
		return 0, ErrUnsupported
	}
	return int64(math.Round(seconds * 1000)), nil
}

func mp4Brand(brand string) bool {
	switch strings.ToLower(strings.TrimSpace(brand)) {
	case "isom", "mp41", "mp42", "avc1", "m4v", "msnv", "dash", "cmfc", "cmfs":
		return true
	}
	return len(brand) == 4 && strings.HasPrefix(brand, "iso") && brand[3] >= '1' && brand[3] <= '9'
}
