package playback

import (
	"context"

	"syncroom/internal/bilibili"
)

func (s *Service) resolver() BilibiliResolver {
	if s != nil && s.bilibiliResolver != nil {
		return s.bilibiliResolver
	}
	return bilibili.NewFromEnv()
}

func bilibiliFault(err error) error {
	if err == nil {
		return nil
	}
	if typed, ok := bilibili.AsError(err); ok {
		status := typed.Status
		if status < 400 || status > 599 || status == 499 {
			status = 502
		}
		return sourceFault(typed.Code, typed.Message, status)
	}
	if fault, ok := asFault(err); ok {
		return fault
	}
	return sourceFault("BILIBILI_RESOLVE_FAILED", "哔哩哔哩视频暂时无法解析，请稍后重试", 502)
}

func (s *Service) resolveBilibiliLocator(ctx context.Context, locator string) (resolvedLocatorMedia, error) {
	reference, err := bilibili.ParseLocator(locator)
	if err != nil {
		return resolvedLocatorMedia{}, bilibiliFault(err)
	}
	media, err := s.resolver().Resolve(ctx, reference)
	if err != nil {
		return resolvedLocatorMedia{}, bilibiliFault(err)
	}
	if media.URL == "" || media.ExpiresAtMS <= s.nowMS() {
		return resolvedLocatorMedia{}, sourceFault("BILIBILI_MEDIA_EXPIRED", "哔哩哔哩视频直链已过期，请重试", 502)
	}
	if _, err := s.validateRemoteURL(media.URL, func(host string) bool {
		return s.hostAllowed("bilibili", host)
	}); err != nil {
		return resolvedLocatorMedia{}, err
	}
	return resolvedLocatorMedia{
		URL: media.URL, Delivery: media.Delivery, ExpiresAtMS: media.ExpiresAtMS,
	}, nil
}

func (s *Service) VerifyBilibili(ctx context.Context, bvid string, page int) (bilibili.Verification, error) {
	media, err := s.resolver().Resolve(ctx, bilibili.Reference{BVID: bvid, Page: page})
	if err != nil {
		return bilibili.Verification{}, bilibiliFault(err)
	}
	viewer, err := s.validateRemoteURL(media.URL, func(host string) bool {
		return s.hostAllowed("bilibili", host)
	})
	if err != nil {
		return bilibili.Verification{}, err
	}
	checkHost := func(host string) bool { return s.hostAllowed("bilibili", host) }
	delivery := media.Delivery
	if delivery == "" {
		delivery = "mp4"
	}
	facts, err := s.probeMediaURL(ctx, viewer.String(), delivery, checkHost)
	if err != nil {
		return bilibili.Verification{}, err
	}
	duration := facts.DurationMS
	if duration <= 0 {
		duration = media.DurationMS
	}
	return bilibili.Verification{
		Delivery: delivery, DurationMS: duration, QualityLabel: media.QualityLabel,
	}, nil
}
