package catalog

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	cos "github.com/tencentyun/cos-go-sdk-v5"
	"syncroom/internal/catalog/catalogdb"
	"syncroom/internal/storage"
)

// PartSize is stable across restarts so existing multipart sessions remain resumable.
const PartSize int64 = 8 << 20

var (
	ErrInput      = errors.New("invalid video input")
	ErrState      = errors.New("video state conflict")
	ErrIncomplete = errors.New("incomplete multipart upload")
	ErrExpired    = errors.New("multipart session expired")
	ErrSize       = errors.New("file size outside upload limit")
	digestPattern = regexp.MustCompile("^[a-f0-9]{64}$")
)

type objectStore interface {
	Delete(context.Context, string) error
	DeleteCovers(context.Context, string, string) error
	Begin(context.Context, string) (string, error)
	Abort(context.Context, string, string) error
	Parts(context.Context, string, string) ([]cos.Object, error)
	SignPart(context.Context, string, string, int, int64, string) (string, error)
	Complete(context.Context, string, string, []cos.Object) error
	Size(context.Context, string) (int64, error)
	Probe(context.Context, string) (int64, error)
	ReadURL(context.Context, string) (string, error)
	Cover(context.Context, string, string, io.Reader) error
}

type Service struct {
	db       *sql.DB
	q        *catalogdb.Queries
	store    objectStore
	maxBytes int64
	sample   string
	locks    [128]sync.Mutex
	importer importClient
	syncJobs chan string

	patchMu       sync.RWMutex
	patchFetchMu  sync.Mutex
	patches       map[int64]anilistTitlePatch
	patchesLoaded bool
	patchRetryAt  time.Time
}

func New(db *sql.DB, store objectStore, maxBytes int64, sample string) *Service {
	return &Service{db: db, q: catalogdb.New(db), store: store, maxBytes: maxBytes, sample: sample,
		importer: newImportClient(os.Getenv("TMDB_ACCESS_TOKEN")), syncJobs: make(chan string, 64)}
}

type Metadata struct {
	Tags             string `json:"tags"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	Title            string `json:"title"`
	Description      string `json:"description"`
	Category         string `json:"category"`
}

func (m Metadata) valid() bool {
	return utf8.RuneCountInString(m.Tags) <= 256 && strings.TrimSpace(m.Title) != "" && utf8.RuneCountInString(m.Title) <= 200 && utf8.RuneCountInString(m.Category) <= 64 && utf8.RuneCountInString(m.Description) <= 2000
}

type Video struct {
	GrantCount  int64  `json:"grant_count,omitempty"`
	Publication string `json:"publication_status"`
	Blocked     bool   `json:"playback_blocked"`
	Revision    int64  `json:"revision"`
	Metadata
	ID                 string `json:"id"`
	VersionID          string `json:"version_id"`
	PlaybackResourceID string `json:"playback_resource_id"`
	Status             string `json:"status"`
	Size               int64  `json:"size_bytes"`
	ExpectedSize       int64  `json:"expected_size_bytes"`
	DurationMS         int64  `json:"duration_ms"`
	HasCover           bool   `json:"has_cover"`
	Error              string `json:"error_code"`
	SHA256             string `json:"file_sha256"`
}

func (s *Service) List(ctx context.Context, owner string, ready bool) ([]Video, error) {
	rows, err := s.q.ListVideos(ctx, catalogdb.ListVideosParams{OwnerID: owner, ReadyOnly: ready})
	if err != nil {
		return nil, err
	}
	videos := make([]Video, 0, len(rows))
	for _, r := range rows {
		videos = append(videos, Video{
			Metadata:   Metadata{Tags: r.Tags, Title: r.Title, Description: r.Description, Category: r.Category},
			GrantCount: r.GrantCount, Publication: r.PublicationStatus, Blocked: r.PlaybackBlocked, Revision: r.Revision, ID: r.ID, VersionID: r.VersionID, PlaybackResourceID: r.PlaybackResourceID, Status: r.Status,
			Size: r.SizeBytes, ExpectedSize: r.ExpectedSizeBytes, DurationMS: r.DurationMs,
			HasCover: r.CoverObjectKey != "", Error: r.ErrorCode, SHA256: r.FileSha256,
		})
	}
	return videos, nil
}

func (s *Service) Edit(ctx context.Context, owner, id string, m Metadata) error {
	return s.EditWithCover(ctx, owner, id, m, nil)
}

// EditWithCover commits the new cover reference and metadata in the same revision.
func (s *Service) EditWithCover(ctx context.Context, owner, id string, m Metadata, data []byte) error {
	if !m.valid() {
		return ErrInput
	}
	var key string
	if data != nil {
		var err error
		key, err = s.uploadCover(ctx, owner, id, m.ExpectedRevision, data)
		if err != nil {
			return err
		}
	}
	return s.editAsset(ctx, owner, id, m.ExpectedRevision, func(q *catalogdb.Queries) error {
		if key != "" {
			if err := q.SetCover(ctx, catalogdb.SetCoverParams{ID: id, OwnerID: owner, CoverObjectKey: key}); err != nil {
				return err
			}
		}
		if err := q.EditAsset(ctx, catalogdb.EditAssetParams{
			ID: id, OwnerID: owner, Title: strings.TrimSpace(m.Title), Tags: strings.Join(strings.Fields(m.Tags), " "),
			Description: m.Description, Category: strings.TrimSpace(m.Category),
		}); err != nil {
			return err
		}
		return q.SyncUploadResource(ctx, catalogdb.SyncUploadResourceParams{
			Title: strings.TrimSpace(m.Title), Description: m.Description, UpdatedAtMs: time.Now().UnixMilli(), AssetID: id,
		})
	})
}

func (s *Service) editAsset(ctx context.Context, owner, id string, expected int64, write func(*catalogdb.Queries) error) error {
	return s.change(ctx, id, func(_ *sql.Tx, q *catalogdb.Queries, a catalogdb.LockMediaRow) error {
		if a.OwnerID != owner {
			return sql.ErrNoRows
		}
		active := a.PublicationStatus == "pending" || a.PublicationStatus == "published"
		if (expected != 0 || active) && expected != a.Revision {
			return ErrState
		}
		if err := write(q); err != nil {
			return err
		}
		status := a.PublicationStatus
		if active {
			status = "private"
			if a.PlaybackBlocked {
				status = "offline"
			}
			if err := recordEvent(ctx, q, a, owner, "edit_withdraw", "", ""); err != nil {
				return err
			}
		}
		return updateStatus(ctx, q, a, status, "", a.PlaybackBlocked)
	})
}

func (s *Service) asset(ctx context.Context, owner, id string) (catalogdb.MediaAsset, error) {
	return s.q.OwnedAsset(ctx, catalogdb.OwnedAssetParams{ID: id, OwnerID: owner})
}

func (s *Service) version(ctx context.Context, owner, id string) (catalogdb.MediaVersion, error) {
	return s.q.OwnedVersion(ctx, catalogdb.OwnedVersionParams{ID: id, OwnerID: owner})
}

func (s *Service) SetCover(ctx context.Context, owner, id string, data []byte) error {
	key, err := s.uploadCover(ctx, owner, id, 0, data)
	if err != nil {
		return err
	}
	return s.editAsset(ctx, owner, id, 0, func(q *catalogdb.Queries) error {
		return q.SetCover(ctx, catalogdb.SetCoverParams{ID: id, OwnerID: owner, CoverObjectKey: key})
	})
}

func (s *Service) uploadCover(ctx context.Context, owner, id string, revision int64, data []byte) (string, error) {
	a, err := s.asset(ctx, owner, id)
	if err != nil {
		return "", err
	}
	if (revision != 0 || a.PublicationStatus == "published" || a.PublicationStatus == "pending") && revision != a.Revision {
		return "", ErrState
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (kind != "jpeg" && kind != "png") || cfg.Width > 8192 || cfg.Height > 8192 || len(data) > 2<<20 {
		return "", ErrInput
	}
	key := "covers/" + id + "/" + newID()
	return key, s.store.Cover(ctx, key, http.DetectContentType(data), bytes.NewReader(data))
}

func (s *Service) Play(ctx context.Context, owner, id string) (string, error) {
	return s.ReadMedia(ctx, Viewer{ID: owner}, id, false, false)
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *Service) save(ctx context.Context, owner string, m Metadata, v catalogdb.CreateVersionParams) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if v.ExpectedSizeBytes > 0 {
		if err = s.reserve(ctx, tx, owner, v.ExpectedSizeBytes); err != nil {
			return err
		}
	}
	q := s.q.WithTx(tx)
	err = q.CreateAsset(ctx, catalogdb.CreateAssetParams{
		ID: v.AssetID, OwnerID: owner, CreatedAtMs: v.UpdatedAtMs,
		Tags: strings.Join(strings.Fields(m.Tags), " "), Title: strings.TrimSpace(m.Title), Category: strings.TrimSpace(m.Category), Description: m.Description,
	})
	if err != nil {
		return err
	}
	if v.PlaybackResourceID == "" {
		v.PlaybackResourceID = v.ID
	}
	if err = q.CreateUploadResource(ctx, catalogdb.CreateUploadResourceParams{
		ID: v.PlaybackResourceID, Title: strings.TrimSpace(m.Title), Description: m.Description,
		CreatedByUserID: sql.NullString{String: owner, Valid: owner != ""},
		CreatedAtMs:     v.UpdatedAtMs, UpdatedAtMs: v.UpdatedAtMs,
	}); err != nil {
		return err
	}
	locatorHash := sha256.Sum256([]byte(v.ObjectKey))
	if err = q.CreateUploadSource(ctx, catalogdb.CreateUploadSourceParams{
		ID: newID(), ResourceID: v.PlaybackResourceID, Locator: v.ObjectKey,
		LocatorHash: hex.EncodeToString(locatorHash[:]), CreatedAtMs: v.UpdatedAtMs, UpdatedAtMs: v.UpdatedAtMs,
	}); err != nil {
		return err
	}
	if err = q.CreateVersion(ctx, v); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE media_assets SET current_version_id=? WHERE id=?", v.ID, v.AssetID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE media_versions SET created_at_ms=? WHERE id=?", v.UpdatedAtMs, v.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) Start(ctx context.Context, owner string, m Metadata, size int64, sha string) (string, error) {
	if !m.valid() || !digestPattern.MatchString(sha) {
		return "", ErrInput
	}
	if size <= 0 {
		return "", ErrSize
	}
	v := catalogdb.CreateVersionParams{ID: newID(), AssetID: newID(), Status: "uploading", ExpectedSizeBytes: size, FileSha256: sha, UpdatedAtMs: time.Now().UnixMilli()}
	v.ObjectKey = "media/" + v.ID + ".mp4"
	if err := s.save(ctx, owner, m, v); err != nil {
		return "", err
	}
	return v.ID, nil
}

func (s *Service) RegisterSample(ctx context.Context, owner string, m Metadata) (string, error) {
	if s.sample == "" || !m.valid() {
		return "", ErrInput
	}
	unlock := s.lock(s.sample)
	defer unlock()
	existing, err := s.q.SampleVersion(ctx, catalogdb.SampleVersionParams{ObjectKey: s.sample, OwnerID: owner})
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if _, err = s.store.Size(ctx, s.sample); err != nil {
		return "", err
	}
	v := catalogdb.CreateVersionParams{ID: newID(), AssetID: newID(), Status: "processing", ObjectKey: s.sample, UpdatedAtMs: time.Now().UnixMilli()}
	if err = s.save(ctx, owner, m, v); err != nil {
		return "", err
	}
	return v.ID, nil
}

func (s *Service) lock(id string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	m := &s.locks[h.Sum32()%uint32(len(s.locks))]
	m.Lock()
	return m.Unlock
}

func partLength(total int64, n int) int64 {
	if n < 1 || n > 10000 {
		return 0
	}
	left := total - int64(n-1)*PartSize
	if left <= 0 {
		return 0
	}
	return min(left, PartSize)
}

func (s *Service) beginUpload(ctx context.Context, v catalogdb.MediaVersion) (string, error) {
	fresh, err := s.store.Begin(ctx, v.ObjectKey)
	if err != nil {
		return "", err
	}
	if err = s.q.RestartUpload(ctx, catalogdb.RestartUploadParams{ID: v.ID, UploadID: fresh, UpdatedAtMs: time.Now().UnixMilli()}); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if abortErr := s.store.Abort(cleanup, v.ObjectKey, fresh); abortErr != nil && !storage.Missing(abortErr) {
			slog.Warn("multipart abort deferred to bucket lifecycle", "version_id", v.ID)
		}
		return "", err
	}
	return fresh, nil
}

func (s *Service) Parts(ctx context.Context, owner, id string) ([]int, error) {
	unlock := s.lock(id)
	defer unlock()
	v, err := s.version(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	if v.UpdatedAtMs < time.Now().Add(-24*time.Hour).UnixMilli() {
		return nil, ErrExpired
	}
	if v.Status != "uploading" {
		return nil, ErrState
	}
	var parts []cos.Object
	if v.UploadID != "" {
		parts, err = s.store.Parts(ctx, v.ObjectKey, v.UploadID)
	}
	if v.UploadID == "" || storage.Missing(err) {
		// The bucket lifecycle may have discarded an idle multipart session.
		_, err = s.beginUpload(ctx, v)
		return []int{}, err
	}
	if err != nil {
		return nil, err
	}
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		if p.Size == partLength(v.ExpectedSizeBytes, p.PartNumber) && p.Size > 0 {
			nums = append(nums, p.PartNumber)
		}
	}
	return nums, nil
}

func (s *Service) PartURL(ctx context.Context, owner, id string, n int, md5 string) (string, error) {
	unlock := s.lock(id)
	defer unlock()
	v, err := s.version(ctx, owner, id)
	if err != nil {
		return "", err
	}
	if v.UpdatedAtMs < time.Now().Add(-24*time.Hour).UnixMilli() {
		return "", ErrExpired
	}
	if v.Status != "uploading" {
		return "", ErrState
	}
	sum, err := base64.StdEncoding.DecodeString(md5)
	size := partLength(v.ExpectedSizeBytes, n)
	if err != nil || len(sum) != 16 || size == 0 {
		return "", ErrInput
	}
	if v.UploadID == "" {
		v.UploadID, err = s.beginUpload(ctx, v)
		if err != nil {
			return "", err
		}
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE media_versions SET updated_at_ms=? WHERE id=? AND storage_state='allocated'", time.Now().UnixMilli(), id); err != nil {
		return "", err
	}
	return s.store.SignPart(ctx, v.ObjectKey, v.UploadID, n, size, md5)
}

func validParts(parts []cos.Object, size int64) bool {
	if int64(len(parts)) != (size+PartSize-1)/PartSize || len(parts) == 0 {
		return false
	}
	for i, p := range parts {
		if p.PartNumber != i+1 || p.ETag == "" || p.Size != partLength(size, i+1) {
			return false
		}
	}
	return true
}

func (s *Service) Finish(ctx context.Context, owner, id string) error {
	unlock := s.lock(id)
	defer unlock()
	v, err := s.version(ctx, owner, id)
	if err != nil {
		return err
	}
	switch v.Status {
	case "ready":
		return nil
	case "failed":
		if v.ErrorCode == "SIZE_MISMATCH" {
			return ErrSize
		}
		return storage.ErrUnsupported
	}
	// After a lost completion response the immutable object may already exist.
	if v.Status == "uploading" && v.UploadID == "" {
		return ErrIncomplete
	}
	size, err := s.store.Size(ctx, v.ObjectKey)
	if storage.Missing(err) && v.UploadID != "" {
		parts, e := s.store.Parts(ctx, v.ObjectKey, v.UploadID)
		if storage.Missing(e) {
			if err := s.q.ResumeUploading(ctx, catalogdb.ResumeUploadingParams{ID: id, UpdatedAtMs: time.Now().UnixMilli()}); err != nil {
				return err
			}
			return ErrExpired
		}
		if e != nil {
			return e
		}
		if !validParts(parts, v.ExpectedSizeBytes) {
			return ErrIncomplete
		}
		if e = s.q.SetProcessing(ctx, catalogdb.SetProcessingParams{ID: id, UpdatedAtMs: time.Now().UnixMilli()}); e != nil {
			return e
		}
		if e = s.store.Complete(ctx, v.ObjectKey, v.UploadID, parts); e != nil {
			return e
		}
		size, err = s.store.Size(ctx, v.ObjectKey)
	}
	if err != nil {
		return err
	}
	if err = s.q.SetProcessing(ctx, catalogdb.SetProcessingParams{ID: id, UpdatedAtMs: time.Now().UnixMilli()}); err != nil {
		return err
	}
	if size <= 0 || (v.ExpectedSizeBytes != 0 && size != v.ExpectedSizeBytes) {
		return s.fail(ctx, id, v.PlaybackResourceID, "SIZE_MISMATCH", ErrSize)
	}
	duration, err := s.store.Probe(ctx, v.ObjectKey)
	if errors.Is(err, storage.ErrUnsupported) {
		return s.fail(ctx, id, v.PlaybackResourceID, "UNSUPPORTED_MEDIA", err)
	}
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	if err = q.SetReady(ctx, catalogdb.SetReadyParams{ID: id, SizeBytes: size, DurationMs: duration, UpdatedAtMs: now}); err != nil {
		return err
	}
	if err = q.FinishUploadResource(ctx, catalogdb.FinishUploadResourceParams{DurationMs: duration, UpdatedAtMs: now, ID: v.PlaybackResourceID}); err != nil {
		return err
	}
	if err = q.ReadyUploadSource(ctx, catalogdb.ReadyUploadSourceParams{DurationMs: duration, LastProbeAtMs: now, LastOkAtMs: now, UpdatedAtMs: now, ResourceID: v.PlaybackResourceID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) fail(ctx context.Context, id, resourceID, code string, reason error) error {
	now := time.Now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	if err = q.SetFailed(ctx, catalogdb.SetFailedParams{ID: id, ErrorCode: code, UpdatedAtMs: now}); err != nil {
		return err
	}
	if resourceID != "" {
		if err = q.FailUploadResource(ctx, catalogdb.FailUploadResourceParams{UpdatedAtMs: now, ID: resourceID}); err != nil {
			return err
		}
		if err = q.FailUploadSource(ctx, catalogdb.FailUploadSourceParams{LastProbeAtMs: now, LastErrorCode: code, UpdatedAtMs: now, ResourceID: resourceID}); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return reason
}

// RecoverChecks retries interrupted processing in the single server instance.
func (s *Service) RecoverChecks(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	afterID := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.cleanupVersions(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("media cleanup pending")
		}
		versions, err := s.q.MissingDurations(ctx, afterID)
		if err == nil {
			for _, v := range versions {
				if ctx.Err() != nil {
					return
				}
				afterID = v.ID
				duration, probeErr := s.store.Probe(ctx, v.ObjectKey)
				if probeErr == nil && duration > 0 {
					now := time.Now().UnixMilli()
					probeErr = s.q.FillDuration(ctx, catalogdb.FillDurationParams{DurationMs: duration, ID: v.ID})
					if probeErr == nil {
						probeErr = s.q.FillResourceDuration(ctx, catalogdb.FillResourceDurationParams{DurationMs: duration, UpdatedAtMs: now, ID: v.PlaybackResourceID})
					}
				}
				if probeErr != nil && ctx.Err() == nil {
					slog.Warn("duration verification pending", "version_id", v.ID)
				}
			}
			if len(versions) < 8 {
				afterID = ""
			}
		}
		pending, err := s.q.PendingChecks(ctx, time.Now().Add(-3*time.Minute).UnixMilli())
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("cannot load pending media checks")
			}
			continue
		}
		for _, v := range pending {
			if ctx.Err() != nil {
				return
			}
			if err := s.Finish(ctx, v.OwnerID, v.ID); err != nil && ctx.Err() == nil {
				slog.Warn("media verification pending or failed", "version_id", v.ID)
			}
		}
	}
}
