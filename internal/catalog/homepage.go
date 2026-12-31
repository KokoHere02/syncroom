package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"unicode/utf8"

	"syncroom/internal/catalog/catalogdb"
)

const (
	HomepageConfigName   = "homepage"
	HomepageHeroLimit    = 4
	HomepageSectionLimit = 12
)

type HomepageConfigSection struct {
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle"`
	Items    []string `json:"items"`
}

type HomepageConfig struct {
	Heroes   []string                `json:"heroes"`
	Sections []HomepageConfigSection `json:"sections"`
}

type HomepageConfigUpdate struct {
	Revision int64 `json:"revision"`
	HomepageConfig
}

type HomepageAdminSection struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	WorkType string `json:"work_type"`
	Limit    int    `json:"limit"`
	Items    []Work `json:"items"`
}

type HomepageAdminConfig struct {
	Revision    int64                  `json:"revision"`
	UpdatedAtMS int64                  `json:"updated_at_ms"`
	Heroes      []Work                 `json:"heroes"`
	Sections    []HomepageAdminSection `json:"sections"`
}

type homepageSectionDefinition struct {
	key, title, subtitle, workType string
}

var homepageSectionDefinitions = []homepageSectionDefinition{
	{key: "popular_anime", title: "人气动漫", subtitle: "高分口碑动画精选", workType: string(WorkAnime)},
	{key: "popular_tv", title: "热门剧集", subtitle: "正在讨论的系列作品", workType: string(WorkTV)},
	{key: "popular_movie", title: "热门电影", subtitle: "近期人气影片", workType: string(WorkMovie)},
}

func DefaultHomepageConfig() HomepageConfig {
	sections := make([]HomepageConfigSection, 0, len(homepageSectionDefinitions))
	for _, definition := range homepageSectionDefinitions {
		sections = append(sections, HomepageConfigSection{
			Key: definition.key, Title: definition.title, Subtitle: definition.subtitle, Items: []string{},
		})
	}
	return HomepageConfig{Heroes: []string{}, Sections: sections}
}

func HomepageSectionWorkType(key string) (string, bool) {
	for _, definition := range homepageSectionDefinitions {
		if definition.key == key {
			return definition.workType, true
		}
	}
	return "", false
}

func NormalizeHomepageConfig(config HomepageConfig) (HomepageConfig, error) {
	normalized := DefaultHomepageConfig()
	seenHeroes := make(map[string]struct{}, HomepageHeroLimit)
	for _, value := range config.Heroes {
		id := strings.TrimSpace(value)
		if id == "" || len(id) > 64 {
			return HomepageConfig{}, ErrInput
		}
		if _, exists := seenHeroes[id]; exists {
			continue
		}
		if len(normalized.Heroes) >= HomepageHeroLimit {
			return HomepageConfig{}, ErrInput
		}
		seenHeroes[id] = struct{}{}
		normalized.Heroes = append(normalized.Heroes, id)
	}

	sectionIndexes := make(map[string]int, len(homepageSectionDefinitions))
	for index, definition := range homepageSectionDefinitions {
		sectionIndexes[definition.key] = index
	}
	seenSections := make(map[string]struct{}, len(config.Sections))
	for _, section := range config.Sections {
		key := strings.TrimSpace(section.Key)
		index, exists := sectionIndexes[key]
		if !exists {
			return HomepageConfig{}, ErrInput
		}
		if _, duplicate := seenSections[key]; duplicate {
			return HomepageConfig{}, ErrInput
		}
		seenSections[key] = struct{}{}

		title := strings.TrimSpace(section.Title)
		subtitle := strings.TrimSpace(section.Subtitle)
		if title == "" || utf8.RuneCountInString(title) > 60 || utf8.RuneCountInString(subtitle) > 120 {
			return HomepageConfig{}, ErrInput
		}
		items := make([]string, 0, min(len(section.Items), HomepageSectionLimit))
		seenItems := make(map[string]struct{}, HomepageSectionLimit)
		for _, value := range section.Items {
			id := strings.TrimSpace(value)
			if id == "" || len(id) > 64 {
				return HomepageConfig{}, ErrInput
			}
			if _, duplicate := seenItems[id]; duplicate {
				continue
			}
			if len(items) >= HomepageSectionLimit {
				return HomepageConfig{}, ErrInput
			}
			seenItems[id] = struct{}{}
			items = append(items, id)
		}
		normalized.Sections[index] = HomepageConfigSection{
			Key: key, Title: title, Subtitle: subtitle, Items: items,
		}
	}
	return normalized, nil
}

type homepageConfigState struct {
	config      HomepageConfig
	revision    int64
	updatedAtMS int64
}

func (s *Service) loadHomepageConfig(ctx context.Context) (homepageConfigState, error) {
	state := homepageConfigState{config: DefaultHomepageConfig()}
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT value,revision,updated_at_ms FROM configs WHERE name=?", HomepageConfigName).
		Scan(&raw, &state.revision, &state.updatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return homepageConfigState{}, err
	}
	var config HomepageConfig
	if err = json.Unmarshal(raw, &config); err != nil {
		slog.Warn("homepage config is invalid json; using default", "error", err)
		return state, nil
	}
	normalized, err := NormalizeHomepageConfig(config)
	if err != nil {
		slog.Warn("homepage config is invalid; using default", "error", err)
		return state, nil
	}
	state.config = normalized
	return state, nil
}

func parseHomepageConfig(raw []byte) (HomepageConfig, error) {
	var config HomepageConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return HomepageConfig{}, err
	}
	return NormalizeHomepageConfig(config)
}

func (s *Service) resolveConfiguredWorks(ctx context.Context, ids []string, expectedType string) ([]Work, error) {
	works := make([]Work, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		row, err := s.q.GetCatalogWork(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if IsLegacyCatalogWork(row.MetadataProvider, row.WorkType) {
			continue
		}
		if expectedType != "" && row.WorkType != expectedType {
			continue
		}
		if _, exists := seen[row.ID]; exists {
			continue
		}
		seen[row.ID] = struct{}{}
		works = append(works, workFromRow(row))
	}
	return works, nil
}

func (s *Service) resolveHome(ctx context.Context) (Home, error) {
	state, err := s.loadHomepageConfig(ctx)
	if err != nil {
		return Home{}, err
	}
	result := Home{
		Heroes:   make([]Work, 0, HomepageHeroLimit),
		Sections: make([]HomeSection, 0, len(homepageSectionDefinitions)),
	}
	heroes, err := s.resolveConfiguredWorks(ctx, state.config.Heroes, "")
	if err != nil {
		return Home{}, err
	}
	if len(heroes) > 0 {
		result.Heroes = heroes
		result.Hero = heroes[0]
	} else {
		rows, err := s.q.ListCatalogWorks(ctx, catalogdb.ListCatalogWorksParams{
			Type: "", Keyword: "", LowerKeyword: "", Genre: "", Region: "",
			Status: "", Sort: "popularity", Limit: 1,
		})
		if err != nil {
			return Home{}, err
		}
		if len(rows) > 0 {
			result.Hero = workFromRow(rows[0])
		}
	}

	for index, definition := range homepageSectionDefinitions {
		configured := state.config.Sections[index]
		items, err := s.resolveConfiguredWorks(ctx, configured.Items, definition.workType)
		if err != nil {
			return Home{}, err
		}
		if len(items) < HomepageSectionLimit {
			seen := make(map[string]struct{}, len(items))
			for _, work := range items {
				seen[work.ID] = struct{}{}
			}
			rows, err := s.q.ListCatalogWorks(ctx, catalogdb.ListCatalogWorksParams{
				Type: definition.workType, Keyword: "", LowerKeyword: "", Genre: "", Region: "",
				Status: "", Sort: "popularity", Limit: int32(HomepageSectionLimit + len(items)),
			})
			if err != nil {
				return Home{}, err
			}
			for _, row := range rows {
				if _, exists := seen[row.ID]; exists {
					continue
				}
				seen[row.ID] = struct{}{}
				items = append(items, workFromRow(row))
				if len(items) == HomepageSectionLimit {
					break
				}
			}
		}
		result.Sections = append(result.Sections, HomeSection{
			Key: definition.key, Title: configured.Title, Subtitle: configured.Subtitle, Items: items,
		})
	}
	return result, nil
}

func (s *Service) HomepageAdmin(ctx context.Context) (HomepageAdminConfig, error) {
	state, err := s.loadHomepageConfig(ctx)
	if err != nil {
		return HomepageAdminConfig{}, err
	}
	result := HomepageAdminConfig{
		Revision: state.revision, UpdatedAtMS: state.updatedAtMS,
		Heroes: make([]Work, 0, HomepageHeroLimit), Sections: make([]HomepageAdminSection, 0, len(homepageSectionDefinitions)),
	}
	result.Heroes, err = s.resolveConfiguredWorks(ctx, state.config.Heroes, "")
	if err != nil {
		return HomepageAdminConfig{}, err
	}
	for index, definition := range homepageSectionDefinitions {
		configured := state.config.Sections[index]
		items, err := s.resolveConfiguredWorks(ctx, configured.Items, definition.workType)
		if err != nil {
			return HomepageAdminConfig{}, err
		}
		result.Sections = append(result.Sections, HomepageAdminSection{
			Key: definition.key, Title: configured.Title, Subtitle: configured.Subtitle,
			WorkType: definition.workType,
			Limit:    HomepageSectionLimit, Items: items,
		})
	}
	return result, nil
}
