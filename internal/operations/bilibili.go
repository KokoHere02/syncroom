package operations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/bilibili"
	"syncroom/internal/learningaudit"
)

const (
	bilibiliImportLimit = 50
	bilibiliSearchLimit = 5
)

type BilibiliGateway interface {
	Search(ctx context.Context, keyword string, page int) (bilibili.SearchPage, error)
	ResolveInput(ctx context.Context, raw string) (bilibili.ResolvedMedia, error)
	Metadata(ctx context.Context, bvid string) (bilibili.VideoMetadata, error)
}

type LearningPlaybackVerifier interface {
	VerifyBilibili(ctx context.Context, bvid string, page int) (bilibili.Verification, error)
}

type BilibiliPreview struct {
	BVID            string             `json:"bvid"`
	Page            int                `json:"page"`
	Title           string             `json:"title"`
	Description     string             `json:"description"`
	Author          string             `json:"author"`
	CoverURL        string             `json:"cover_url"`
	DurationMS      int64              `json:"duration_ms"`
	Parts           []bilibili.Part    `json:"parts"`
	CollectionTitle string             `json:"collection_title,omitempty"`
	Episodes        []bilibili.Episode `json:"episodes"`
	Delivery        string             `json:"delivery"`
	QualityLabel    string             `json:"quality_label"`
	ExpiresAtMS     int64              `json:"expires_at_ms"`
	Playable        bool               `json:"playable"`
}

type BilibiliEpisodes struct {
	BVID            string             `json:"bvid"`
	Page            int                `json:"page"`
	Title           string             `json:"title"`
	Description     string             `json:"description"`
	Author          string             `json:"author"`
	CoverURL        string             `json:"cover_url"`
	DurationMS      int64              `json:"duration_ms"`
	Parts           []bilibili.Part    `json:"parts"`
	CollectionTitle string             `json:"collection_title,omitempty"`
	Episodes        []bilibili.Episode `json:"episodes"`
}

type BilibiliImportItem struct {
	BVID         string `json:"bvid"`
	Page         int    `json:"page"`
	Title        string `json:"title"`
	EpisodeTitle string `json:"episode_title"`
	Author       string `json:"author"`
	DurationMS   int64  `json:"duration_ms"`
	Description  string `json:"description"`
	CoverURL     string `json:"cover_url"`
}

type BilibiliImportInput struct {
	Tags  []string             `json:"tags"`
	Items []BilibiliImportItem `json:"items"`
}

type BilibiliImportResult struct {
	Requested int      `json:"requested"`
	Created   int      `json:"created"`
	Existing  int      `json:"existing"`
	Skipped   int      `json:"skipped"`
	Messages  []string `json:"messages"`
}

type BilibiliVerificationResult struct {
	ResourceID   string `json:"resource_id"`
	Playable     bool   `json:"playable"`
	Delivery     string `json:"delivery"`
	DurationMS   int64  `json:"duration_ms"`
	QualityLabel string `json:"quality_label"`
}

func (s *Service) ConfigureBilibili(gateway BilibiliGateway) {
	if gateway != nil {
		s.bilibiliGateway = gateway
	}
}

func (s *Service) ConfigureLearningPlaybackVerifier(verifier LearningPlaybackVerifier) {
	if verifier != nil {
		s.playbackVerifier = verifier
	}
}

func (s *Service) bilibili() BilibiliGateway {
	if s.bilibiliGateway != nil {
		return s.bilibiliGateway
	}
	return bilibili.NewFromEnv()
}

func (s *Service) SearchBilibili(ctx context.Context, keyword string, page int) (bilibili.SearchPage, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" || utf8.RuneCountInString(keyword) > 100 || page < 1 || page > bilibiliSearchLimit {
		return bilibili.SearchPage{}, ErrInput
	}
	return s.bilibili().Search(ctx, keyword, page)
}

func (s *Service) ListBilibiliEpisodes(ctx context.Context, raw string, page int) (BilibiliEpisodes, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || page < 1 || page > 10000 {
		return BilibiliEpisodes{}, ErrInput
	}
	reference, err := bilibili.ParseReference(raw)
	if err != nil {
		return BilibiliEpisodes{}, err
	}
	reference.Page = page
	metadata, err := s.bilibili().Metadata(ctx, reference.BVID)
	if err != nil {
		return BilibiliEpisodes{}, err
	}
	parts := metadata.Parts
	if len(parts) == 0 {
		parts = partsFromEpisodes(metadata.Episodes, reference.BVID)
	}
	if len(parts) == 0 {
		parts = []bilibili.Part{{Page: reference.Page, Title: "P" + strconvItoa(reference.Page)}}
	}
	title := metadata.Title
	if title == "" {
		title = reference.BVID
	}
	episodes := metadata.Episodes
	if len(episodes) == 0 {
		episodes = episodesFromParts(reference.BVID, title, metadata.Author, metadata.CoverURL, parts)
	}
	partTitle := "P" + strconvItoa(reference.Page)
	partDuration := int64(0)
	for _, part := range parts {
		if part.Page == reference.Page {
			if part.Title != "" {
				partTitle = part.Title
			}
			partDuration = part.DurationMS
			break
		}
	}
	if !hasCurrentEpisode(episodes, reference.BVID, reference.Page) {
		episodes = append([]bilibili.Episode{{
			BVID: reference.BVID, Page: reference.Page, Title: partTitle, VideoTitle: title,
			DurationMS: partDuration, Author: metadata.Author, CoverURL: metadata.CoverURL,
		}}, episodes...)
	}
	duration := int64(0)
	for _, episode := range episodes {
		if episode.BVID == reference.BVID && episode.Page == reference.Page && episode.DurationMS > 0 {
			duration = episode.DurationMS
			break
		}
	}
	if duration <= 0 {
		duration = partDuration
	}
	if duration <= 0 && len(parts) <= 1 {
		duration = metadata.DurationMS
	}
	return BilibiliEpisodes{
		BVID: reference.BVID, Page: reference.Page, Title: title,
		Description: metadata.Description, Author: metadata.Author, CoverURL: metadata.CoverURL,
		DurationMS: duration, Parts: parts, CollectionTitle: metadata.CollectionTitle, Episodes: episodes,
	}, nil
}

func partsFromEpisodes(episodes []bilibili.Episode, bvid string) []bilibili.Part {
	parts := make([]bilibili.Part, 0)
	for _, episode := range episodes {
		if episode.BVID == bvid {
			parts = append(parts, bilibili.Part{
				Page: episode.Page, Title: episode.Title, DurationMS: episode.DurationMS,
			})
		}
	}
	return parts
}

func episodesFromParts(
	bvid string,
	title string,
	author string,
	cover string,
	parts []bilibili.Part,
) []bilibili.Episode {
	episodes := make([]bilibili.Episode, 0, len(parts))
	for _, part := range parts {
		episodes = append(episodes, bilibili.Episode{
			BVID: bvid, Page: part.Page, Title: part.Title, VideoTitle: title,
			DurationMS: part.DurationMS, Author: author, CoverURL: cover,
		})
	}
	return episodes
}

func (s *Service) PreviewBilibili(ctx context.Context, rawURL string) (BilibiliPreview, error) {
	if len(strings.TrimSpace(rawURL)) > 2048 {
		return BilibiliPreview{}, ErrInput
	}
	media, err := s.bilibili().ResolveInput(ctx, strings.TrimSpace(rawURL))
	if err != nil {
		return BilibiliPreview{}, err
	}
	metadata, metaErr := s.bilibili().Metadata(ctx, media.BVID)
	if metaErr != nil {
		slog.Warn("bilibili metadata unavailable", "bvid", media.BVID, "error", metaErr)
	}
	parts := media.Parts
	if len(metadata.Parts) > 0 {
		parts = metadata.Parts
	}
	if len(parts) == 0 {
		parts = []bilibili.Part{{
			Page: media.Page, Title: "P" + strconvItoa(media.Page), DurationMS: media.DurationMS,
		}}
	}
	title := metadata.Title
	if title == "" {
		title = media.Title
	}
	description := metadata.Description
	if description == "" {
		description = media.Description
	}
	author := metadata.Author
	if author == "" {
		author = media.Author
	}
	cover := metadata.CoverURL
	if cover == "" {
		cover = media.CoverURL
	}
	duration := int64(0)
	for _, episode := range metadata.Episodes {
		if episode.BVID == media.BVID && episode.Page == media.Page && episode.DurationMS > 0 {
			duration = episode.DurationMS
			break
		}
	}
	for _, part := range parts {
		if duration <= 0 && part.Page == media.Page && part.DurationMS > 0 {
			duration = part.DurationMS
			break
		}
	}
	if duration <= 0 {
		duration = media.DurationMS
	}
	if duration <= 0 {
		duration = metadata.DurationMS
	}
	episodes := metadata.Episodes
	if len(episodes) == 0 {
		episodes = make([]bilibili.Episode, 0, len(parts))
		for _, part := range parts {
			episodes = append(episodes, bilibili.Episode{
				BVID: media.BVID, Page: part.Page, Title: part.Title, VideoTitle: title,
				DurationMS: part.DurationMS, Author: author, CoverURL: cover,
			})
		}
	}
	if !hasCurrentEpisode(episodes, media.BVID, media.Page) {
		partTitle := "P" + strconvItoa(media.Page)
		partDuration := int64(0)
		for _, part := range parts {
			if part.Page == media.Page {
				partTitle = part.Title
				partDuration = part.DurationMS
				break
			}
		}
		if partDuration <= 0 {
			partDuration = duration
		}
		episodes = append([]bilibili.Episode{{
			BVID: media.BVID, Page: media.Page, Title: partTitle, VideoTitle: title,
			DurationMS: partDuration, Author: author, CoverURL: cover,
		}}, episodes...)
	}
	return BilibiliPreview{
		BVID: media.BVID, Page: media.Page, Title: title, Description: description,
		Author: author, CoverURL: cover, DurationMS: duration, Parts: parts,
		CollectionTitle: metadata.CollectionTitle, Episodes: episodes,
		Delivery: media.Delivery, QualityLabel: media.QualityLabel, ExpiresAtMS: media.ExpiresAtMS,
		Playable: media.URL != "" && !media.HeadersRequired,
	}, nil
}

func hasCurrentEpisode(episodes []bilibili.Episode, bvid string, page int) bool {
	for _, episode := range episodes {
		if episode.BVID == bvid && episode.Page == page {
			return true
		}
	}
	return false
}

func strconvItoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		position--
		digits[position] = '-'
	}
	return string(digits[position:])
}

func safeImportCover(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || len(raw) > 1024 {
		return ""
	}
	return parsed.String()
}

type normalizedBilibiliImport struct {
	reference    bilibili.Reference
	title        string
	episodeTitle string
	description  string
	author       string
	cover        string
}

func normalizeBilibiliImport(item BilibiliImportItem) (normalizedBilibiliImport, string) {
	reference, err := bilibili.ParseReference(strings.TrimSpace(item.BVID))
	if err != nil {
		return normalizedBilibiliImport{}, "BV 号无效"
	}
	reference.Page = item.Page
	if reference.Page < 1 || reference.Page > 10000 {
		return normalizedBilibiliImport{}, "分 P 必须是 1 到 10000 的整数"
	}
	title := limitRunes(bilibili.StripPageSuffix(item.Title), 255)
	if title == "" {
		return normalizedBilibiliImport{}, "缺少视频标题"
	}
	if item.DurationMS < 0 || item.DurationMS > 7*24*3600*1000 {
		return normalizedBilibiliImport{}, "视频时长无效"
	}
	return normalizedBilibiliImport{
		reference: reference, title: title,
		episodeTitle: limitRunes(strings.TrimSpace(item.EpisodeTitle), 255),
		description:  limitRunes(strings.TrimSpace(item.Description), 1200),
		author:       limitRunes(strings.TrimSpace(item.Author), 255),
		cover:        safeImportCover(item.CoverURL),
	}, ""
}

func bilibiliBundleHash(item normalizedBilibiliImport) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"bilibili", bilibili.ExternalID(item.reference), item.title, item.episodeTitle, item.description,
		item.author, item.cover, "manual-import-v1",
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (s *Service) ImportBilibili(ctx context.Context, actorID string, in BilibiliImportInput) (BilibiliImportResult, error) {
	tags, validTags := normalizeLearningTagNames(in.Tags)
	if !identifier.MatchString(actorID) || !validTags ||
		len(in.Items) == 0 || len(in.Items) > bilibiliImportLimit {
		return BilibiliImportResult{}, ErrInput
	}
	result := BilibiliImportResult{Requested: len(in.Items), Messages: []string{}}
	normalized := make([]normalizedBilibiliImport, 0, len(in.Items))
	seen := map[string]struct{}{}
	for index, raw := range in.Items {
		item, reason := normalizeBilibiliImport(raw)
		if reason != "" {
			result.Skipped++
			result.Messages = append(result.Messages, "第 "+strconvItoa(index+1)+" 项跳过："+reason)
			continue
		}
		externalID := bilibili.ExternalID(item.reference)
		if _, exists := seen[externalID]; exists {
			result.Skipped++
			result.Messages = append(result.Messages, "第 "+strconvItoa(index+1)+" 项跳过：本次提交重复")
			continue
		}
		seen[externalID] = struct{}{}
		normalized = append(normalized, item)
	}
	requestID := uuid()
	err := s.write(ctx, func(tx *sql.Tx) error {
		statement, err := tx.PrepareContext(ctx, `INSERT INTO learning_resources(
 id,provider,external_id,subject,machine_decision,title,episode_title,description,url,image_url,resource_type,
 organization,language,free_status,license_code,license_url,video_status,video_sample_count,
 video_sample_url,video_embed_url,video_access,topics_json,evidence_json,issues_json,review_notes_json,
 bundle_hash,fetched_at_ms,review_status,review_note,reviewed_by,reviewed_at_ms,created_at_ms,updated_at_ms,revision
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'approved','手动导入，视为人工审核通过',?,?,?,?,1)
 ON DUPLICATE KEY UPDATE id=id,
 episode_title=IF(VALUES(episode_title)<>'',VALUES(episode_title),episode_title),
 revision=IF(review_status='approved',revision,revision+1),
 updated_at_ms=IF(review_status='approved',updated_at_ms,VALUES(updated_at_ms)),
 reviewed_by=IF(review_status='approved',reviewed_by,VALUES(reviewed_by)),
 reviewed_at_ms=IF(review_status='approved',reviewed_at_ms,VALUES(reviewed_at_ms)),
 review_note=IF(review_status='approved',review_note,VALUES(review_note)),
 review_status=IF(review_status='approved',review_status,VALUES(review_status))`)
		if err != nil {
			return err
		}
		defer statement.Close()
		now := time.Now().UnixMilli()
		for _, item := range normalized {
			externalID := bilibili.ExternalID(item.reference)
			pageURL := "https://www.bilibili.com/video/" + item.reference.BVID + "?p=" + strconvItoa(item.reference.Page)
			rows, err := statement.ExecContext(ctx,
				uuid(), "bilibili", externalID, "", string(learningaudit.DecisionShortlist),
				item.title, item.episodeTitle, item.description, pageURL, item.cover, "video", item.author, "zh",
				"unknown", "", "", "unknown", 0, "", "", "direct",
				learningJSONList([]string{"哔哩哔哩"}), learningJSONList([]string{"manual_import"}),
				learningJSONList([]string{"video_unverified"}), learningJSONList([]string{}),
				bilibiliBundleHash(item), now, actorID, now, now, now,
			)
			if err != nil {
				return err
			}
			created, err := rows.RowsAffected()
			if err != nil {
				return err
			}
			if created == 1 {
				result.Created++
				if len(tags) > 0 {
					var resourceID string
					if err = tx.QueryRowContext(ctx, `SELECT id FROM learning_resources
WHERE provider='bilibili' AND external_id=?`, externalID).Scan(&resourceID); err != nil {
						return err
					}
					if err = replaceLearningResourceTagsTx(ctx, tx, resourceID, tags); err != nil {
						return err
					}
				}
			} else {
				result.Existing++
			}
		}
		return writeAudit(ctx, tx, actorID, "learning_resource.import_bilibili", requestID, map[string]any{
			"tags": tags, "requested": result.Requested, "created": result.Created,
			"existing": result.Existing, "skipped": result.Skipped,
			"external_ids": keysOfImportSet(seen),
		}, auditMeta{
			TargetType: "learning_resource", TargetID: requestID,
			Reason: "导入 B 站学习资源", RequestID: requestID,
		})
	})
	if err != nil {
		return BilibiliImportResult{}, err
	}
	return result, nil
}

func keysOfImportSet(items map[string]struct{}) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	return keys
}

func (s *Service) VerifyBilibiliPlayback(ctx context.Context, actorID, resourceID string) (BilibiliVerificationResult, error) {
	if !identifier.MatchString(actorID) || !identifier.MatchString(resourceID) {
		return BilibiliVerificationResult{}, ErrInput
	}
	var provider, externalID string
	if err := s.db.QueryRowContext(ctx, `SELECT provider,external_id FROM learning_resources WHERE id=?`,
		resourceID).Scan(&provider, &externalID); err != nil {
		return BilibiliVerificationResult{}, err
	}
	if provider != "bilibili" {
		return BilibiliVerificationResult{}, ErrInput
	}
	reference, err := bilibili.ParseExternalID(externalID)
	if err != nil {
		return BilibiliVerificationResult{}, err
	}
	verification, err := s.verifyBilibili(ctx, reference)
	if err != nil {
		return BilibiliVerificationResult{}, err
	}
	now := time.Now().UnixMilli()
	if err = s.write(ctx, func(tx *sql.Tx) error {
		var previousStatus, previousAccess string
		var previousRevision int64
		if err := tx.QueryRowContext(ctx, `SELECT video_status,video_access,revision
 FROM learning_resources WHERE id=? FOR UPDATE`, resourceID).Scan(
			&previousStatus, &previousAccess, &previousRevision,
		); err != nil {
			return err
		}
		nextRevision := previousRevision + 1
		if _, err := tx.ExecContext(ctx, `UPDATE learning_resources
 SET video_status='available',video_access='direct',updated_at_ms=?,revision=?
 WHERE id=?`, now, nextRevision, resourceID); err != nil {
			return err
		}
		requestID := uuid()
		return writeAudit(ctx, tx, actorID, "learning_resource.verify_playback", resourceID, map[string]any{
			"playable":      true,
			"delivery":      verification.Delivery,
			"duration_ms":   verification.DurationMS,
			"quality_label": verification.QualityLabel,
			"revision":      nextRevision,
		}, auditMeta{
			TargetType: "learning_resource",
			TargetID:   resourceID,
			Reason:     "手动验证 B 站播放",
			RequestID:  requestID,
			Before: map[string]any{
				"video_status": previousStatus,
				"video_access": previousAccess,
				"revision":     previousRevision,
			},
			After: map[string]any{
				"video_status": "available",
				"video_access": "direct",
				"revision":     nextRevision,
			},
		})
	}); err != nil {
		return BilibiliVerificationResult{}, err
	}
	return BilibiliVerificationResult{
		ResourceID: resourceID, Playable: true, Delivery: verification.Delivery,
		DurationMS: verification.DurationMS, QualityLabel: verification.QualityLabel,
	}, nil
}

func (s *Service) verifyBilibili(ctx context.Context, reference bilibili.Reference) (bilibili.Verification, error) {
	if s.playbackVerifier == nil {
		return bilibili.Verification{}, bilibili.ConfigError("播放验证服务尚未就绪，请联系管理员")
	}
	verification, err := s.playbackVerifier.VerifyBilibili(ctx, reference.BVID, reference.Page)
	if err != nil {
		return bilibili.Verification{}, err
	}
	if verification.DurationMS <= 0 {
		return bilibili.Verification{}, bilibili.MediaUnsupported("未能读取该视频的时长，无法通过播放验证")
	}
	return verification, nil
}
