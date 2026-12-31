-- Run in the target MySQL database. Re-running preserves existing accounts.
CREATE TABLE IF NOT EXISTS users (
    id                  CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    phone_e164          VARCHAR(14) CHARACTER SET ascii COLLATE ascii_bin,
    email_normalized    VARCHAR(254),
    username_normalized VARCHAR(255),
    verified_contact VARCHAR(254),
    nickname            TEXT NOT NULL,
    password_hash       VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    status              VARCHAR(8) NOT NULL DEFAULT 'active',
    role                VARCHAR(8) NOT NULL DEFAULT 'user',
    auth_version        BIGINT NOT NULL DEFAULT 1,
    revision            BIGINT NOT NULL DEFAULT 1,
    created_at_ms       BIGINT NOT NULL,
    updated_at_ms       BIGINT NOT NULL,

    PRIMARY KEY (id),
    INDEX idx_users_created(created_at_ms),
    INDEX idx_users_status_created(status,created_at_ms,id),
    INDEX idx_users_role_status(role,status),
    UNIQUE KEY uq_users_phone (phone_e164),
    UNIQUE KEY uq_users_email (email_normalized),
    UNIQUE KEY uq_users_username (username_normalized),

    CONSTRAINT chk_users_id CHECK (CHAR_LENGTH(id) = 36 AND IS_UUID(id)),
    CONSTRAINT chk_users_login_identifier CHECK (status='deleted' OR
        phone_e164 IS NOT NULL OR email_normalized IS NOT NULL OR username_normalized IS NOT NULL
    ),
    CONSTRAINT chk_users_phone CHECK (
        CHAR_LENGTH(phone_e164) = 14 AND REGEXP_LIKE(phone_e164, _ascii'^[+]861[3-9][0-9]{9}$')
    ),
    CONSTRAINT chk_users_email CHECK (
        CHAR_LENGTH(email_normalized) > 0 AND email_normalized = LOWER(TRIM(email_normalized))
    ),
    CONSTRAINT chk_users_username CHECK (
        CHAR_LENGTH(username_normalized) > 0 AND username_normalized = TRIM(username_normalized)
        AND NOT REGEXP_LIKE(username_normalized, '[A-Z]', 'c')
    ),
    CONSTRAINT chk_users_nickname CHECK (CHAR_LENGTH(TRIM(nickname)) > 0),
    CONSTRAINT chk_users_password_hash CHECK ((status='deleted' AND password_hash=_ascii'') OR password_hash LIKE _ascii'$argon2id$_%'),
    CONSTRAINT chk_users_status CHECK (status IN ('active', 'disabled', 'deleted')),
    CONSTRAINT chk_users_role CHECK (role IN ('user', 'operator', 'admin')),
    CONSTRAINT chk_users_auth_version CHECK (auth_version >= 1),
    CONSTRAINT chk_users_revision CHECK (revision >= 1),
    CONSTRAINT chk_users_timestamps CHECK (created_at_ms >= 0 AND updated_at_ms >= created_at_ms)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS sessions (
    token  CHAR(43) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    data   BLOB NOT NULL,
    expiry DATETIME(6) NOT NULL,
    INDEX idx_sessions_expiry (expiry)
) ENGINE = InnoDB;

CREATE TABLE IF NOT EXISTS account_sessions (
  id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  token_hash CHAR(43) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
  device_name VARCHAR(80) NOT NULL,
  auth_version BIGINT NOT NULL,
  created_at_ms BIGINT NOT NULL,
  last_seen_ms BIGINT NOT NULL,
  INDEX(user_id,auth_version)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS password_reset_tokens (
  token_hash BINARY(32) PRIMARY KEY,
  user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL UNIQUE,
  auth_version BIGINT NOT NULL,
  expires_at_ms BIGINT NOT NULL,
  manual BOOLEAN NOT NULL DEFAULT FALSE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS user_preferences (
  user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  volume_percent INT NOT NULL DEFAULT 100,
  show_annotations BOOLEAN NOT NULL DEFAULT TRUE,
  message_notifications BOOLEAN NOT NULL DEFAULT TRUE,
  revision BIGINT NOT NULL DEFAULT 0
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS video_favorites (
  user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  created_at_ms BIGINT NOT NULL,
  PRIMARY KEY(user_id,asset_id),
  INDEX(user_id,created_at_ms,asset_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS study_visits (
  visit_order BIGINT AUTO_INCREMENT PRIMARY KEY,
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL DEFAULT '',
  source VARCHAR(12) NOT NULL,
  last_seen_ms BIGINT NOT NULL,
  seq BIGINT NOT NULL DEFAULT 0,
  position_ms BIGINT NOT NULL DEFAULT 0,
  UNIQUE KEY(user_id,id),
  INDEX(user_id,last_seen_ms,id),
    INDEX(user_id,playback_resource_id,visit_order)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS account_deletions (
  user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  requested_at_ms BIGINT NOT NULL,
  completed_at_ms BIGINT NULL,
  last_asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL DEFAULT '',
  attempts INT NOT NULL DEFAULT 0,
  retry_at_ms BIGINT NOT NULL DEFAULT 0
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS verification_send_limits (
    recipient_hash BINARY(32) PRIMARY KEY,
    sent_times JSON NOT NULL,
    last_sent_ms BIGINT NOT NULL,
    INDEX idx_verification_last_sent (last_sent_ms)
) ENGINE = InnoDB;

CREATE TABLE IF NOT EXISTS media_assets (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY COMMENT '片库条目 ID',
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '所有者，对应登录用户',
    peer_room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL COMMENT 'P2P room scope; NULL for COS assets',
    title VARCHAR(200) NOT NULL COMMENT '片库显示标题',
    description TEXT NOT NULL COMMENT '视频简介，可留空',
    category VARCHAR(64) NOT NULL DEFAULT '' COMMENT '用户填写的分类',
    cover_object_key VARCHAR(512) NOT NULL DEFAULT '' COMMENT '自定义封面对象键，空值使用默认封面',
    created_at_ms BIGINT NOT NULL COMMENT '创建时间，UTC 毫秒',
    tags VARCHAR(256) NOT NULL DEFAULT '' COMMENT '用户填写的搜索标签，以空格分隔',
    publication_status VARCHAR(16) NOT NULL DEFAULT 'private' COMMENT 'private 私有、pending 待审、published 已发布、rejected 已退回、offline 已下架',
    rights_source VARCHAR(500) NOT NULL DEFAULT '' COMMENT '投稿人提交的授权来源，供审核核对',
    playback_blocked BOOLEAN NOT NULL DEFAULT FALSE COMMENT '运营下架时暂停签发，重新通过审核时解除',
    revision BIGINT NOT NULL DEFAULT 1 COMMENT '管理操作并发校验版本，避免处理已变更的投稿',
    deleted_at_ms BIGINT NULL COMMENT '删除时间，UTC 毫秒；空值表示仍在片库',
    curated BOOLEAN NOT NULL DEFAULT FALSE,
    catalog_category VARCHAR(64) NOT NULL DEFAULT '',
    catalog_tags VARCHAR(256) NOT NULL DEFAULT '',
    current_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    published_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    INDEX idx_media_publication (publication_status, deleted_at_ms, created_at_ms),
    INDEX idx_media_owner (owner_id, created_at_ms, id),
    FOREIGN KEY (owner_id) REFERENCES users(id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_cms_sources (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    name VARCHAR(80) NOT NULL,
    base_url VARCHAR(1024) NOT NULL,
    media_hosts VARCHAR(1024) NOT NULL DEFAULT '',
    auto_learn_hosts BOOLEAN NOT NULL DEFAULT FALSE,
    priority INT NOT NULL DEFAULT 100,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    health_status VARCHAR(16) NOT NULL DEFAULT 'unknown',
    last_probe_at_ms BIGINT NOT NULL DEFAULT 0,
    last_ok_at_ms BIGINT NOT NULL DEFAULT 0,
    last_error_code VARCHAR(64) NOT NULL DEFAULT '',
    last_error_message VARCHAR(500) NOT NULL DEFAULT '',
    consecutive_failures INT NOT NULL DEFAULT 0,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    INDEX idx_cms_sources_order (enabled,priority,id),
    INDEX idx_cms_sources_health (enabled,health_status,last_probe_at_ms),
    CONSTRAINT chk_playback_cms_sources_name CHECK (CHAR_LENGTH(TRIM(name)) > 0),
    CONSTRAINT chk_playback_cms_sources_priority CHECK (priority BETWEEN 1 AND 10000),
    CONSTRAINT chk_playback_cms_sources_health CHECK (health_status IN ('unknown','healthy','unavailable')),
    CONSTRAINT chk_playback_cms_sources_failures CHECK (consecutive_failures >= 0),
    CONSTRAINT chk_playback_cms_sources_times CHECK (
        created_at_ms >= 0 AND updated_at_ms >= created_at_ms
        AND last_probe_at_ms >= 0 AND last_ok_at_ms >= 0
    )
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_cms_learned_hosts (
    cms_source_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    host VARCHAR(255) NOT NULL,
    first_seen_at_ms BIGINT NOT NULL,
    last_seen_at_ms BIGINT NOT NULL,
    PRIMARY KEY (cms_source_id, host),
    INDEX idx_playback_cms_learned_hosts_seen (cms_source_id, last_seen_at_ms),
    CONSTRAINT chk_playback_cms_learned_hosts_host CHECK (CHAR_LENGTH(TRIM(host)) > 0),
    CONSTRAINT chk_playback_cms_learned_hosts_time CHECK (
        first_seen_at_ms >= 0 AND last_seen_at_ms >= first_seen_at_ms
    ),
    CONSTRAINT fk_playback_cms_learned_hosts_source FOREIGN KEY (cms_source_id) REFERENCES playback_cms_sources(id) ON DELETE CASCADE
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_resources (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY COMMENT '房间与播放共用的内容锚点 ID',
    kind VARCHAR(16) NOT NULL CHECK (kind IN ('upload','external','peer')),
    title VARCHAR(200) NOT NULL,
    description TEXT NOT NULL,
    cover_url VARCHAR(1024) NOT NULL DEFAULT '',
    duration_ms BIGINT NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    status VARCHAR(16) NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','probing','ready','degraded','unavailable','blocked')),
    visibility VARCHAR(16) NOT NULL DEFAULT 'unlisted' CHECK (visibility IN ('public','unlisted')),
    rights_status VARCHAR(16) NOT NULL DEFAULT 'pending' CHECK (rights_status IN ('pending','verified','restricted','own')),
    license_code VARCHAR(64) NOT NULL DEFAULT '',
    license_url VARCHAR(1024) NOT NULL DEFAULT '',
    attribution VARCHAR(500) NOT NULL DEFAULT '',
    source_page_url VARCHAR(1024) NOT NULL DEFAULT '',
    revision BIGINT NOT NULL DEFAULT 1,
    created_by_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    INDEX idx_resources_public (visibility,status,duration_ms,id),
    INDEX idx_resources_updated (updated_at_ms,id),
    FOREIGN KEY (created_by_user_id) REFERENCES users(id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_cms_imports (
    resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    cms_source_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    vod_id VARCHAR(64) NOT NULL DEFAULT '',
    episode_index INT NOT NULL DEFAULT 0,
    created_at_ms BIGINT NOT NULL,
    INDEX idx_cms_imports_source (cms_source_id,created_at_ms),
    CONSTRAINT chk_playback_cms_imports_episode CHECK (episode_index >= 0),
    CONSTRAINT chk_playback_cms_imports_time CHECK (created_at_ms >= 0),
    CONSTRAINT fk_playback_cms_imports_resource FOREIGN KEY (resource_id) REFERENCES playback_resources(id) ON DELETE CASCADE,
    CONSTRAINT fk_playback_cms_imports_source FOREIGN KEY (cms_source_id) REFERENCES playback_cms_sources(id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_sources (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
      provider VARCHAR(32) NOT NULL CHECK (provider IN ('cos','cs50','mit_ocw','internet_archive','blender','maccms','learning','bilibili')),
    delivery VARCHAR(16) NOT NULL CHECK (delivery IN ('mp4','hls')),
    locator_type VARCHAR(16) NOT NULL CHECK (locator_type IN ('object_key','url','external_id')),
    locator VARCHAR(1024) NOT NULL,
    locator_hash CHAR(64) CHARACTER SET ascii NOT NULL,
    variant_label VARCHAR(64) NOT NULL DEFAULT 'default',
    width INT NOT NULL DEFAULT 0 CHECK (width >= 0),
    height INT NOT NULL DEFAULT 0 CHECK (height >= 0),
    bitrate_kbps INT NOT NULL DEFAULT 0 CHECK (bitrate_kbps >= 0),
    duration_ms BIGINT NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    status VARCHAR(16) NOT NULL DEFAULT 'candidate' CHECK (status IN ('candidate','ready','degraded','unavailable','blocked')),
    priority INT NOT NULL DEFAULT 100,
    last_probe_at_ms BIGINT NOT NULL DEFAULT 0,
    last_ok_at_ms BIGINT NOT NULL DEFAULT 0,
    last_error_code VARCHAR(64) NOT NULL DEFAULT '',
    consecutive_failures INT NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    unavailable_at_ms BIGINT NOT NULL DEFAULT 0,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    UNIQUE KEY uq_source_locator (resource_id,locator_hash),
    INDEX idx_source_pick (resource_id,status,priority,id),
    INDEX idx_source_probe (status,last_probe_at_ms),
    FOREIGN KEY (resource_id) REFERENCES playback_resources(id) ON DELETE CASCADE
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_source_reports (
    source_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    report_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    reporter_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    error_code VARCHAR(64) NOT NULL,
    stage VARCHAR(32) NOT NULL,
    created_at_ms BIGINT NOT NULL,
    PRIMARY KEY (source_id, report_id),
    INDEX idx_source_report_time (source_id, created_at_ms),
    FOREIGN KEY (source_id) REFERENCES playback_sources(id) ON DELETE CASCADE,
    FOREIGN KEY (reporter_user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS media_versions (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY COMMENT '播放、上传和校验共用的文件版本 ID',
    playback_resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '对应可播放资源 ID',
    asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '所属视频条目',
    object_key VARCHAR(512) NOT NULL UNIQUE COMMENT '私有桶中区分大小写的正式文件键',
    status VARCHAR(16) NOT NULL COMMENT 'uploading、processing、ready 或 failed',
    upload_id VARCHAR(512) NOT NULL DEFAULT '' COMMENT 'COS 分块会话 ID，完成后清空',
    file_sha256 CHAR(64) CHARACTER SET ascii NOT NULL DEFAULT '' COMMENT '浏览器流式计算的原文件指纹，防止续传时选错文件',
    expected_size_bytes BIGINT NOT NULL DEFAULT 0 COMMENT '创建上传时申报的字节数，预置文件为 0',
    size_bytes BIGINT NOT NULL DEFAULT 0 COMMENT 'COS 确认的实际字节数',
    duration_ms BIGINT NOT NULL DEFAULT 0 COMMENT '校验通过后的实际时长，毫秒',
    error_code VARCHAR(48) NOT NULL DEFAULT '' COMMENT '不可播放的原因，供刷新后展示',
    updated_at_ms BIGINT NOT NULL COMMENT '最近一次业务状态变化时间，UTC 毫秒',
    version_no INT NOT NULL DEFAULT 1,
    lifecycle VARCHAR(16) NOT NULL DEFAULT 'active',
    was_public BOOLEAN NOT NULL DEFAULT FALSE,
    blocked BOOLEAN NOT NULL DEFAULT FALSE,
    operation_id VARCHAR(64) CHARACTER SET ascii NULL,
    operation_revision BIGINT NOT NULL DEFAULT 0,
    review_note VARCHAR(500) NOT NULL DEFAULT '',
    created_at_ms BIGINT NOT NULL DEFAULT 0,
    failed_at_ms BIGINT NULL,
    storage_state VARCHAR(16) NOT NULL DEFAULT 'allocated',
    UNIQUE KEY uq_asset_version(asset_id,version_no),
    UNIQUE KEY uq_asset_operation(asset_id,operation_id),
    UNIQUE KEY uq_version_resource(playback_resource_id),
    INDEX idx_version_created (created_at_ms), INDEX idx_version_failed(failed_at_ms),
    INDEX idx_media_recovery (status, updated_at_ms),
    INDEX idx_versions_lifecycle_created (lifecycle, created_at_ms, id),
    FOREIGN KEY (asset_id) REFERENCES media_assets(id),
    FOREIGN KEY (playback_resource_id) REFERENCES playback_resources(id),
    CHECK (status IN ('uploading', 'processing', 'ready', 'failed'))
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS configs (
 id BIGINT AUTO_INCREMENT PRIMARY KEY,
 name VARCHAR(64) NOT NULL,
 value JSON NOT NULL,
 revision BIGINT NOT NULL DEFAULT 1,
 updated_at_ms BIGINT NOT NULL DEFAULT 0,
 UNIQUE KEY uq_configs_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

INSERT IGNORE INTO configs(name,value,revision,updated_at_ms) VALUES
('homepage','{"heroes":[],"sections":[{"key":"popular_anime","title":"人气动漫","subtitle":"高分口碑动画精选","items":[]},{"key":"popular_tv","title":"热门剧集","subtitle":"正在讨论的系列作品","items":[]},{"key":"popular_movie","title":"热门电影","subtitle":"近期人气影片","items":[]}]}',1,0),
('platform_rules','{"room_capacity":0,"owner_rooms":0,"invite_hours":720,"file_bytes":0,"storage_bytes":0}',1,0);

CREATE TABLE IF NOT EXISTS catalog_terms (
 id BIGINT AUTO_INCREMENT PRIMARY KEY, kind VARCHAR(12) NOT NULL, name VARCHAR(64) NOT NULL,
 active BOOLEAN NOT NULL DEFAULT TRUE, revision BIGINT NOT NULL DEFAULT 1,
 sort_order INT NOT NULL DEFAULT 0, UNIQUE(kind,name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS asset_terms (
 asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
 term_id BIGINT NOT NULL, PRIMARY KEY(asset_id,term_id), FOREIGN KEY(term_id) REFERENCES catalog_terms(id)
) ENGINE=InnoDB;
CREATE TABLE IF NOT EXISTS collections (
 id CHAR(36) CHARACTER SET ascii PRIMARY KEY,title VARCHAR(120) NOT NULL,description VARCHAR(1000) NOT NULL,
 revision BIGINT NOT NULL DEFAULT 1, public_revision BIGINT NOT NULL DEFAULT 0,
 public_title VARCHAR(120) NOT NULL DEFAULT '',public_description VARCHAR(1000) NOT NULL DEFAULT ''
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS collection_items (
 collection_id CHAR(36) CHARACTER SET ascii NOT NULL, revision BIGINT NOT NULL,position INT NOT NULL,
 asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
 PRIMARY KEY(collection_id,revision,position),UNIQUE(collection_id,revision,asset_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS catalog_works (
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  metadata_provider VARCHAR(16) NOT NULL DEFAULT 'tmdb',
  work_type VARCHAR(16) NOT NULL CHECK (work_type IN ('movie','tv','anime')),
  format VARCHAR(16) NOT NULL DEFAULT '',
  title VARCHAR(200) NOT NULL,
  original_title VARCHAR(200) NOT NULL,
  overview TEXT NOT NULL,
  release_year INT NULL,
  poster_url VARCHAR(512) NOT NULL DEFAULT '',
  backdrop_url VARCHAR(512) NOT NULL DEFAULT '',
  popularity DOUBLE NOT NULL DEFAULT 0,
  rating DOUBLE NOT NULL DEFAULT 0,
  genre_names VARCHAR(256) NOT NULL DEFAULT '',
  source_url VARCHAR(512) NOT NULL DEFAULT '',
  region VARCHAR(32) NOT NULL DEFAULT '',
  air_status VARCHAR(16) NOT NULL DEFAULT '' CHECK (air_status IN ('','airing','ended','upcoming')),
  release_date DATE NULL,
  episode_count INT NOT NULL DEFAULT 0,
  alias_names VARCHAR(500) NOT NULL DEFAULT '',
  lookup_names TEXT NOT NULL DEFAULT ('[]'),
  updated_at_ms BIGINT NOT NULL,
  created_at_ms BIGINT NOT NULL,
  CONSTRAINT chk_catalog_work_provider CHECK (metadata_provider IN ('tmdb','anilist')),
  INDEX idx_catalog_works_type (work_type,popularity),
  INDEX idx_catalog_works_provider (metadata_provider,work_type,popularity),
  INDEX idx_catalog_works_year (release_year,popularity),
  INDEX idx_catalog_works_rating (rating),
  INDEX idx_catalog_works_created (created_at_ms)
  ,INDEX idx_catalog_works_filter (work_type,region,release_year,popularity)
  ,INDEX idx_catalog_works_sort (work_type,air_status,popularity)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_cms_dynamic (
    entry_key CHAR(64) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    work_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    cms_source_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    vod_id VARCHAR(64) NOT NULL,
    episode_index INT NOT NULL,
    line_name VARCHAR(64) NOT NULL DEFAULT '',
    resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    UNIQUE KEY uq_playback_cms_dynamic_resource (resource_id),
    INDEX idx_playback_cms_dynamic_work (work_id,updated_at_ms),
    CONSTRAINT chk_playback_cms_dynamic_episode CHECK (episode_index >= 0),
    CONSTRAINT chk_playback_cms_dynamic_time CHECK (created_at_ms >= 0 AND updated_at_ms >= created_at_ms),
    CONSTRAINT fk_playback_cms_dynamic_work FOREIGN KEY (work_id) REFERENCES catalog_works(id) ON DELETE CASCADE,
    CONSTRAINT fk_playback_cms_dynamic_source FOREIGN KEY (cms_source_id) REFERENCES playback_cms_sources(id),
    CONSTRAINT fk_playback_cms_dynamic_resource FOREIGN KEY (resource_id) REFERENCES playback_resources(id) ON DELETE CASCADE
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_resource_origins (
    resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    provider VARCHAR(24) NOT NULL,
    collection_id VARCHAR(64) NOT NULL,
    item_key VARCHAR(191) NOT NULL,
    line_key VARCHAR(64) NOT NULL,
    collection_title VARCHAR(200) NOT NULL DEFAULT '',
    item_title VARCHAR(200) NOT NULL DEFAULT '',
    line_title VARCHAR(64) NOT NULL DEFAULT '',
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    INDEX idx_playback_origin_collection (provider,collection_id,updated_at_ms),
    INDEX idx_playback_origin_item (provider,collection_id,item_key),
    CONSTRAINT chk_playback_origin_time CHECK (created_at_ms >= 0 AND updated_at_ms >= created_at_ms),
    CONSTRAINT fk_playback_origin_resource FOREIGN KEY (resource_id) REFERENCES playback_resources(id) ON DELETE CASCADE
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS playback_cms_confirmations (
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    work_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    cms_source_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    vod_id VARCHAR(64) NOT NULL,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    PRIMARY KEY (user_id,work_id,cms_source_id),
    INDEX idx_playback_cms_confirmations_source (cms_source_id,vod_id),
    CONSTRAINT chk_playback_cms_confirmations_time CHECK (created_at_ms >= 0 AND updated_at_ms >= created_at_ms),
    CONSTRAINT fk_playback_cms_confirmations_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    CONSTRAINT fk_playback_cms_confirmations_work FOREIGN KEY (work_id) REFERENCES catalog_works(id) ON DELETE CASCADE,
    CONSTRAINT fk_playback_cms_confirmations_source FOREIGN KEY (cms_source_id) REFERENCES playback_cms_sources(id) ON DELETE CASCADE
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS catalog_external_ids (
  work_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  provider VARCHAR(16) NOT NULL CHECK (provider IN ('tmdb','anilist')),
  external_id VARCHAR(64) NOT NULL,
  source_url VARCHAR(512) NOT NULL DEFAULT '',
  PRIMARY KEY(work_id,provider),
  UNIQUE(provider,external_id),
  FOREIGN KEY(work_id) REFERENCES catalog_works(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS anilist_title_patches (
  anilist_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
  title_zh VARCHAR(200) NOT NULL,
  synonyms_json TEXT NOT NULL,
  updated_at_ms BIGINT NOT NULL,
  CONSTRAINT chk_anilist_title_patch_id CHECK (anilist_id > 0),
  CONSTRAINT chk_anilist_title_patch_title CHECK (title_zh <> '')
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS catalog_seasons (
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  work_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  provider VARCHAR(16) NOT NULL,
  external_id VARCHAR(64) NOT NULL,
  season_number INT NOT NULL,
  title VARCHAR(200) NOT NULL,
  UNIQUE(work_id,provider,external_id,season_number),
  INDEX idx_catalog_seasons_work (work_id,season_number),
  FOREIGN KEY(work_id) REFERENCES catalog_works(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS catalog_episodes (
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  season_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  work_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  provider VARCHAR(16) NOT NULL,
  external_id VARCHAR(64) NOT NULL,
  episode_number INT NOT NULL,
  title VARCHAR(200) NOT NULL,
  overview TEXT NOT NULL,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  air_date VARCHAR(10) NOT NULL DEFAULT '',
  still_url VARCHAR(512) NOT NULL DEFAULT '',
  UNIQUE(season_id,provider,external_id,episode_number),
  INDEX idx_catalog_episodes_work (work_id,episode_number),
  FOREIGN KEY(season_id) REFERENCES catalog_seasons(id),
  FOREIGN KEY(work_id) REFERENCES catalog_works(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS catalog_work_playback_resources (
  work_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  is_primary BOOLEAN NOT NULL DEFAULT FALSE,
  created_at_ms BIGINT NOT NULL,
  PRIMARY KEY(work_id,resource_id),
  INDEX idx_work_resource(resource_id),
  FOREIGN KEY(work_id) REFERENCES catalog_works(id) ON DELETE CASCADE,
  FOREIGN KEY(resource_id) REFERENCES playback_resources(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS catalog_episode_playback_resources (
  episode_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  is_primary BOOLEAN NOT NULL DEFAULT FALSE,
  created_at_ms BIGINT NOT NULL,
  PRIMARY KEY(episode_id,resource_id),
  INDEX idx_episode_resource(resource_id),
  FOREIGN KEY(episode_id) REFERENCES catalog_episodes(id) ON DELETE CASCADE,
  FOREIGN KEY(resource_id) REFERENCES playback_resources(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS catalog_sync_jobs (
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  provider VARCHAR(16) NOT NULL,
  work_type VARCHAR(16) NOT NULL,
  mode VARCHAR(16) NOT NULL DEFAULT 'discover' CHECK (mode IN ('discover','search')),
  search_query VARCHAR(100) NOT NULL DEFAULT '',
  sort_key VARCHAR(24) NOT NULL DEFAULT 'popularity',
  filters_json VARCHAR(512) NOT NULL DEFAULT '{}',
  status VARCHAR(16) NOT NULL CHECK (status IN ('queued','running','success','failed')),
  pages_requested INT NOT NULL DEFAULT 1,
  pages_done INT NOT NULL DEFAULT 0,
  items_scanned INT NOT NULL DEFAULT 0,
  works_upserted INT NOT NULL DEFAULT 0,
  works_created INT NOT NULL DEFAULT 0,
  works_updated INT NOT NULL DEFAULT 0,
  error_message VARCHAR(500) NOT NULL DEFAULT '',
  started_at_ms BIGINT NOT NULL,
  finished_at_ms BIGINT NULL,
  INDEX idx_catalog_sync_provider (provider,started_at_ms),
  INDEX idx_catalog_sync_status (status,started_at_ms)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS learning_resources (
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  provider VARCHAR(16) NOT NULL,
  external_id VARCHAR(512) NOT NULL,
  subject VARCHAR(32) NOT NULL,
  machine_decision VARCHAR(16) NOT NULL,
  title VARCHAR(255) NOT NULL,
  episode_title VARCHAR(255) NOT NULL DEFAULT '',
  description TEXT NOT NULL,
  url VARCHAR(1024) NOT NULL,
  image_url VARCHAR(1024) NOT NULL DEFAULT '',
  resource_type VARCHAR(255) NOT NULL DEFAULT '',
  organization VARCHAR(255) NOT NULL DEFAULT '',
  language VARCHAR(80) NOT NULL DEFAULT '',
  free_status VARCHAR(16) NOT NULL DEFAULT 'unknown',
  license_code VARCHAR(64) NOT NULL DEFAULT '',
  license_url VARCHAR(1024) NOT NULL DEFAULT '',
  video_status VARCHAR(24) NOT NULL DEFAULT 'unknown',
  video_sample_count INT NOT NULL DEFAULT 0,
  video_sample_url VARCHAR(1024) NOT NULL DEFAULT '',
  video_embed_url VARCHAR(1024) NOT NULL DEFAULT '',
  video_access VARCHAR(24) NOT NULL DEFAULT 'unknown',
  topics_json JSON NOT NULL,
  evidence_json JSON NOT NULL,
  issues_json JSON NOT NULL,
  review_notes_json JSON NOT NULL,
  bundle_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  fetched_at_ms BIGINT NOT NULL,
  review_status VARCHAR(16) NOT NULL DEFAULT 'pending',
  review_note VARCHAR(1000) NOT NULL DEFAULT '',
  reviewed_by CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
  reviewed_at_ms BIGINT NULL,
  created_at_ms BIGINT NOT NULL,
  updated_at_ms BIGINT NOT NULL,
  revision BIGINT NOT NULL DEFAULT 1,
    UNIQUE KEY uq_learning_resource (provider,external_id),
  INDEX idx_learning_decision (machine_decision,review_status,updated_at_ms,id),
  INDEX idx_learning_subject (subject,machine_decision,updated_at_ms,id),
  INDEX idx_learning_provider (provider,updated_at_ms,id),
  INDEX idx_learning_review (review_status,updated_at_ms,id),
    CONSTRAINT chk_learning_provider CHECK (provider IN ('mit_learn','oersi','bilibili')),
  CONSTRAINT chk_learning_subject CHECK (subject IN ('','chinese','english','advanced_math','computer_science')),
  CONSTRAINT chk_learning_decision CHECK (machine_decision IN ('shortlist','needs_review','rejected')),
  CONSTRAINT chk_learning_review CHECK (review_status IN ('pending','approved','rejected')),
  CONSTRAINT chk_learning_video CHECK (video_sample_count >= 0),
  CONSTRAINT chk_learning_revision CHECK (revision >= 1),
  CONSTRAINT chk_learning_times CHECK (
    created_at_ms >= 0 AND updated_at_ms >= created_at_ms AND fetched_at_ms >= 0
    AND (reviewed_at_ms IS NULL OR reviewed_at_ms >= 0)
  )
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS learning_resource_terms (
  resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
  term_id BIGINT NOT NULL,
  PRIMARY KEY(resource_id,term_id),
  INDEX idx_learning_resource_terms_term (term_id,resource_id),
  CONSTRAINT fk_learning_resource_terms_resource FOREIGN KEY (resource_id) REFERENCES learning_resources(id) ON DELETE CASCADE,
  CONSTRAINT fk_learning_resource_terms_term FOREIGN KEY (term_id) REFERENCES catalog_terms(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS learning_sync_jobs (
  id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
  provider VARCHAR(16) NOT NULL,
  status VARCHAR(16) NOT NULL,
  limit_per_subject INT NOT NULL,
  evaluated INT NOT NULL DEFAULT 0,
  shortlisted INT NOT NULL DEFAULT 0,
  needs_review INT NOT NULL DEFAULT 0,
  rejected INT NOT NULL DEFAULT 0,
  upserted INT NOT NULL DEFAULT 0,
  error_message VARCHAR(2000) NOT NULL DEFAULT '',
  started_at_ms BIGINT NOT NULL,
  finished_at_ms BIGINT NULL,
  INDEX idx_learning_sync_started (started_at_ms,id),
  CONSTRAINT chk_learning_sync_provider CHECK (provider IN ('all','mit_learn','oersi')),
  CONSTRAINT chk_learning_sync_status CHECK (status IN ('running','success','partial','failed')),
  CONSTRAINT chk_learning_sync_limit CHECK (limit_per_subject BETWEEN 1 AND 30),
  CONSTRAINT chk_learning_sync_counts CHECK (
    evaluated >= 0 AND shortlisted >= 0 AND needs_review >= 0
    AND rejected >= 0 AND upserted >= 0
  ),
  CONSTRAINT chk_learning_sync_times CHECK (
    started_at_ms >= 0 AND (finished_at_ms IS NULL OR finished_at_ms >= started_at_ms)
  )
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS reports (
 id CHAR(36) CHARACTER SET ascii PRIMARY KEY, reporter CHAR(36) CHARACTER SET ascii NOT NULL,
 operation_id CHAR(36) CHARACTER SET ascii NOT NULL, kind VARCHAR(12) NOT NULL,
 target_id CHAR(36) CHARACTER SET ascii NOT NULL,version_id CHAR(36) CHARACTER SET ascii NOT NULL DEFAULT '',
 position_ms BIGINT NOT NULL DEFAULT 0,event_seq BIGINT NOT NULL DEFAULT 0,
 title VARCHAR(200) NOT NULL,reason VARCHAR(24) NOT NULL, detail VARCHAR(1000) NOT NULL,
 status VARCHAR(16) NOT NULL DEFAULT 'open',assignee CHAR(36) CHARACTER SET ascii NOT NULL DEFAULT '',
 revision BIGINT NOT NULL DEFAULT 1,outcome VARCHAR(500) NOT NULL DEFAULT '',
 created_at_ms BIGINT NOT NULL,closed_at_ms BIGINT NULL, UNIQUE(reporter,operation_id),
 INDEX(status,created_at_ms,id), INDEX(reporter,created_at_ms,id), INDEX(created_at_ms), INDEX(closed_at_ms),
 INDEX idx_reports_assignee(assignee,status,created_at_ms,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS operation_audit (
 id BIGINT AUTO_INCREMENT PRIMARY KEY,actor CHAR(36) CHARACTER SET ascii NOT NULL,
 actor_role VARCHAR(16) NOT NULL DEFAULT '',action VARCHAR(48) NOT NULL,
 target VARCHAR(64) NOT NULL,target_type VARCHAR(24) NOT NULL DEFAULT '',
 target_id VARCHAR(64) NOT NULL DEFAULT '',reason VARCHAR(500) NOT NULL DEFAULT '',
 request_id VARCHAR(64) NOT NULL DEFAULT '',result VARCHAR(16) NOT NULL DEFAULT 'success',
 details JSON NOT NULL,before_json JSON NULL,after_json JSON NULL,at_ms BIGINT NOT NULL,
 INDEX(target,id), INDEX(at_ms,id), INDEX(actor,at_ms,id), INDEX(action,at_ms,id),
 INDEX(target_type,target_id,at_ms,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS platform_daily (
 day_start_ms BIGINT PRIMARY KEY,captured_at_ms BIGINT NOT NULL,users_count BIGINT NOT NULL,
 rooms_count BIGINT NOT NULL,videos_count BIGINT NOT NULL,used_bytes BIGINT NOT NULL,reserved_bytes BIGINT NOT NULL
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS media_user_grants (
    asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '授权的视频',
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '获得观看权的指定用户',
    granted_at_ms BIGINT NOT NULL COMMENT '授权时间，UTC 毫秒',
    PRIMARY KEY (asset_id, user_id),
    FOREIGN KEY (asset_id) REFERENCES media_assets(id),
    FOREIGN KEY (user_id) REFERENCES users(id)
) ENGINE=InnoDB;



CREATE TABLE IF NOT EXISTS rooms (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    creator_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    name VARCHAR(100) NOT NULL,
    description VARCHAR(500) NOT NULL,
    capacity INT NOT NULL CHECK (capacity >= 1),
    join_policy VARCHAR(16) NOT NULL CHECK (join_policy IN ('invite_only','paused')),
    status VARCHAR(16) NOT NULL CHECK (status IN ('active','ended')),
    media_epoch BIGINT NOT NULL DEFAULT 1,
    playback_version BIGINT NOT NULL DEFAULT 1,
    playing BOOLEAN NOT NULL DEFAULT FALSE,
    position_ms BIGINT NOT NULL DEFAULT 0,
    anchor_server_ms BIGINT NOT NULL DEFAULT 0,
    playback_rate DOUBLE NOT NULL DEFAULT 1,
    invite_valid_hours INT NOT NULL DEFAULT 24 CHECK (invite_valid_hours BETWEEN 1 AND 720),
    invite_max_uses INT NOT NULL DEFAULT 0 CHECK (invite_max_uses >= 0),
    settings_version BIGINT NOT NULL,
    last_seq BIGINT NOT NULL,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    ended_at_ms BIGINT NULL,
    ended_by_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    CHECK ((status='active' AND ended_at_ms IS NULL AND ended_by_user_id IS NULL) OR (status='ended' AND ended_at_ms IS NOT NULL AND ended_by_user_id IS NOT NULL AND ended_at_ms>=created_at_ms)),
    CHECK (settings_version>=1 AND last_seq>=1),
    INDEX idx_rooms_quota (owner_id,status,id),
    INDEX idx_rooms_created(created_at_ms), INDEX idx_rooms_ended(ended_at_ms),
    INDEX idx_rooms_creator (creator_id,updated_at_ms,id),
    INDEX idx_rooms_status_created(status,created_at_ms,id),
    INDEX idx_rooms_owner_created(owner_id,created_at_ms,id),
    FOREIGN KEY (creator_id) REFERENCES users(id),
    FOREIGN KEY (owner_id) REFERENCES users(id),
    FOREIGN KEY (ended_by_user_id) REFERENCES users(id),
    FOREIGN KEY (playback_resource_id) REFERENCES playback_resources(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS room_members (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    status VARCHAR(16) NOT NULL,
    membership_version BIGINT NOT NULL DEFAULT 1,
    joined_at_ms BIGINT NOT NULL,
    status_changed_at_ms BIGINT NOT NULL,
    CHECK (status IN ('active','left','removed','banned')),
    PRIMARY KEY (room_id,user_id),
    INDEX idx_member_rooms (user_id,status,room_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (user_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS room_invites (
    invite_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    created_by_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    token_hash BINARY(32) NOT NULL UNIQUE,
    key_version INT NOT NULL,
    created_at_ms BIGINT NOT NULL,
    expires_at_ms BIGINT NOT NULL,
    max_uses INT NULL,
    used_count INT NOT NULL DEFAULT 0,
    revoked_at_ms BIGINT NULL,
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (created_by_user_id) REFERENCES users(id),
    CHECK (max_uses IS NULL OR (max_uses >= 1 AND used_count <= max_uses)),
    CHECK (used_count>=0 AND expires_at_ms>created_at_ms)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS media_room_grants (
    asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    granted_by_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    granted_at_ms BIGINT NOT NULL,
    PRIMARY KEY (asset_id,room_id),
    FOREIGN KEY (asset_id) REFERENCES media_assets(id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (granted_by_user_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS room_events (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    event_type VARCHAR(64) NOT NULL,
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    payload JSON NOT NULL,
    created_at_ms BIGINT NOT NULL,
    PRIMARY KEY (room_id,seq), INDEX idx_room_events_created(created_at_ms,room_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (actor_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS room_annotation_changes (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    annotation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    author_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    at_ms BIGINT NOT NULL,
    deleted BOOLEAN NOT NULL,
    annotation JSON NOT NULL,
    PRIMARY KEY (room_id, seq),
    UNIQUE KEY annotation_revision (room_id, annotation_id, revision),
    KEY annotation_delta (room_id, playback_resource_id, seq),
    KEY annotation_time (room_id, playback_resource_id, at_ms, annotation_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (playback_resource_id) REFERENCES playback_resources(id),
    FOREIGN KEY (author_id) REFERENCES users(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_messages (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    command_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    created_at_ms BIGINT NOT NULL,
    message JSON NOT NULL,
    PRIMARY KEY (room_id, seq),
    UNIQUE KEY message_command (room_id, actor_id, command_id),
    KEY message_rate (room_id, actor_id, created_at_ms),
    FOREIGN KEY (room_id) REFERENCES rooms(id) ON DELETE CASCADE,
    FOREIGN KEY (actor_id) REFERENCES users(id),
    FOREIGN KEY (playback_resource_id) REFERENCES playback_resources(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS member_capabilities (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    capability VARCHAR(16) NOT NULL CHECK (capability IN ('play_pause','seek','rate','annotate','publish_audio','publish_video','publish_screen')),
    granted_by CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    grant_seq BIGINT NOT NULL,
    granted_at_ms BIGINT NOT NULL,
    expires_at_ms BIGINT NULL,
    PRIMARY KEY (room_id,user_id,capability),
    INDEX idx_capability_expiry (expires_at_ms,room_id),
    FOREIGN KEY (room_id,user_id) REFERENCES room_members(room_id,user_id),
    FOREIGN KEY (granted_by) REFERENCES users(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_voice_state (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    epoch BIGINT NOT NULL DEFAULT 1,
    closed_epoch BIGINT NOT NULL DEFAULT 0,
    ready_epoch BIGINT NOT NULL DEFAULT 0,
    media_revision BIGINT NOT NULL DEFAULT 0,
    FOREIGN KEY (room_id) REFERENCES rooms(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_voice_sessions (
    id CHAR(36) CHARACTER SET ascii PRIMARY KEY,
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    device_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    operation_id CHAR(36) CHARACTER SET ascii NOT NULL,
    issued_epoch BIGINT NOT NULL DEFAULT 0,
    membership_version BIGINT NOT NULL,
    active_slot TINYINT DEFAULT 1 CHECK (active_slot IS NULL OR active_slot=1),
    desired BOOLEAN NOT NULL,
    applied BOOLEAN NOT NULL DEFAULT FALSE,
    connected BOOLEAN NOT NULL DEFAULT FALSE,
    speaking BOOLEAN NOT NULL DEFAULT FALSE,
    last_seen_ms BIGINT NOT NULL,
    camera_on BOOLEAN NOT NULL DEFAULT FALSE,
    camera_track_sid VARCHAR(64) NULL,
    screen_sharing BOOLEAN NOT NULL DEFAULT FALSE,
    screen_track_sid VARCHAR(64) NULL,
    UNIQUE KEY one_voice_terminal(room_id,user_id,active_slot),
    UNIQUE KEY voice_operation(room_id,user_id,operation_id),
    FOREIGN KEY (room_id,user_id) REFERENCES room_members(room_id,user_id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_screen_shares (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    share_id CHAR(36) CHARACTER SET ascii NOT NULL,
    sharer_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    sharer_session_id CHAR(36) CHARACTER SET ascii NOT NULL,
    revision BIGINT NOT NULL,
    state VARCHAR(16) NOT NULL CHECK (state IN ('starting','live','stopping','suspended','ended')),
    track_sid VARCHAR(64) NULL,
    started_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    end_reason VARCHAR(24) NOT NULL DEFAULT '',
    KEY screen_sharer(sharer_user_id,state),
    FOREIGN KEY (room_id) REFERENCES rooms(id) ON DELETE CASCADE,
    FOREIGN KEY (sharer_user_id) REFERENCES users(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_permission_changes (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    target_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    action VARCHAR(40) NOT NULL,
    capability VARCHAR(16) NOT NULL DEFAULT '',
    before_value JSON NOT NULL,
    after_value JSON NOT NULL,
    effective_at_ms BIGINT NOT NULL,
    PRIMARY KEY (room_id,seq),
    FOREIGN KEY (room_id,seq) REFERENCES room_events(room_id,seq),
    FOREIGN KEY (target_user_id) REFERENCES users(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS command_receipts (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    command_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    command_type VARCHAR(64) NOT NULL,
    request_hash BINARY(32) NOT NULL,
    seq BIGINT NOT NULL,
    result JSON NOT NULL,
    created_at_ms BIGINT NOT NULL,
    PRIMARY KEY (room_id,actor_id,command_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (actor_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS room_create_receipts (
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    command_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    request_hash BINARY(32) NOT NULL,
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL UNIQUE,
    seq BIGINT NOT NULL,
    settings_version BIGINT NOT NULL,
    created_at_ms BIGINT NOT NULL,
    PRIMARY KEY (actor_id,command_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (actor_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS media_events (
    id BIGINT AUTO_INCREMENT PRIMARY KEY COMMENT '操作记录顺序',
    asset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '关联片目',
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '操作时对应的文件版本',
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL COMMENT '实际执行该操作的用户',
    action VARCHAR(16) NOT NULL COMMENT '发布、审核、分享或删除操作',
    target_user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL COMMENT '授权或撤销时的接收用户',
    target_room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    note VARCHAR(500) NOT NULL DEFAULT '' COMMENT '投稿的授权来源或退回、下架的原因',
    created_at_ms BIGINT NOT NULL COMMENT '操作时间，UTC 毫秒',
    INDEX idx_media_history (asset_id,id),
    FOREIGN KEY (asset_id) REFERENCES media_assets(id),
    FOREIGN KEY (version_id) REFERENCES media_versions(id),
    FOREIGN KEY (actor_id) REFERENCES users(id),
    FOREIGN KEY (target_user_id) REFERENCES users(id),
    CONSTRAINT fk_media_event_room FOREIGN KEY (target_room_id) REFERENCES rooms(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS room_media_history (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    media_epoch BIGINT NOT NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    first_seq BIGINT NOT NULL,
    PRIMARY KEY (room_id,media_epoch),
    INDEX idx_room_version (room_id,playback_resource_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (playback_resource_id) REFERENCES playback_resources(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_force_ends (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY,
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    command_id CHAR(36) CHARACTER SET ascii NOT NULL,
    reason VARCHAR(500) NOT NULL,
    ended_at_ms BIGINT NOT NULL,
    final_seq BIGINT NOT NULL,
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (actor_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS notes (
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    title VARCHAR(120) NOT NULL,
    body TEXT NOT NULL,
    room_id CHAR(36) CHARACTER SET ascii NOT NULL DEFAULT '',
    room_name VARCHAR(100) NOT NULL DEFAULT '',
    asset_id CHAR(36) CHARACTER SET ascii NOT NULL DEFAULT '',
    playback_resource_id CHAR(36) CHARACTER SET ascii NOT NULL DEFAULT '',
    media_title VARCHAR(255) NOT NULL DEFAULT '',
    media_epoch BIGINT NOT NULL DEFAULT 0,
    position_ms BIGINT NOT NULL DEFAULT 0,
    annotation_id CHAR(36) CHARACTER SET ascii NOT NULL DEFAULT '',
    revision BIGINT NOT NULL,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    PRIMARY KEY (user_id,id),
    frame_jpeg BLOB NULL,
    INDEX idx_notes_recent (user_id,updated_at_ms,id),
    INDEX idx_notes_room (user_id,room_id,updated_at_ms,id),
    INDEX idx_notes_asset (user_id,asset_id,updated_at_ms,id),
    FOREIGN KEY (user_id) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS note_write_receipts (
    user_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    operation_id CHAR(36) CHARACTER SET ascii NOT NULL,
    request_hash BINARY(32) NOT NULL,
    revision BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    PRIMARY KEY (user_id,operation_id),
    FOREIGN KEY (user_id) REFERENCES users(id)
) ENGINE=InnoDB;


CREATE TABLE IF NOT EXISTS room_questions (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    status VARCHAR(12) NOT NULL,
    PRIMARY KEY(room_id,seq),
    KEY question_status(room_id,status,seq),
    FOREIGN KEY(room_id,seq) REFERENCES room_messages(room_id,seq) ON DELETE CASCADE
) ENGINE=InnoDB;
INSERT INTO room_questions(room_id,seq,status)
SELECT m.room_id,m.seq,COALESCE(m.message->>'$.question_status','open') FROM room_messages m
LEFT JOIN room_questions q ON q.room_id=m.room_id AND q.seq=m.seq
WHERE q.seq IS NULL AND m.message->>'$.kind'='question';

CREATE TABLE IF NOT EXISTS capability_requests (
    id CHAR(36) CHARACTER SET ascii PRIMARY KEY,
    room_id CHAR(36) CHARACTER SET ascii NOT NULL,
    user_id CHAR(36) CHARACTER SET ascii NOT NULL,
    membership_version BIGINT NOT NULL,
    capability VARCHAR(16) NOT NULL,
    state VARCHAR(16) NOT NULL,
    created_at_ms BIGINT NOT NULL,
    pending_slot TINYINT GENERATED ALWAYS AS (CASE WHEN state='pending' THEN 1 ELSE NULL END) VIRTUAL,
    UNIQUE KEY one_pending(room_id,user_id,membership_version,capability,pending_slot),
    KEY request_queue(room_id,user_id,membership_version,capability,state),
    FOREIGN KEY (room_id,user_id) REFERENCES room_members(room_id,user_id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_chat_limits (
    room_id CHAR(36) CHARACTER SET ascii NOT NULL,
    user_id CHAR(36) CHARACTER SET ascii NOT NULL,
    muted BOOLEAN NOT NULL,
    revision BIGINT NOT NULL,
    PRIMARY KEY(room_id,user_id),
    FOREIGN KEY (room_id,user_id) REFERENCES room_members(room_id,user_id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS annotation_operations (
    room_id CHAR(36) CHARACTER SET ascii NOT NULL,
    seq BIGINT NOT NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii NOT NULL,
    actor_id CHAR(36) CHARACTER SET ascii NOT NULL,
    annotation_id CHAR(36) CHARACTER SET ascii NOT NULL,
    kind VARCHAR(24) NOT NULL,
    state VARCHAR(12) NOT NULL,
    original_revision BIGINT NOT NULL,
    PRIMARY KEY(room_id,seq),
    KEY actor_stack(room_id,playback_resource_id,actor_id,state,seq),
    KEY object_history(room_id,annotation_id),
    FOREIGN KEY(room_id,seq) REFERENCES room_annotation_changes(room_id,seq) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS note_shares (
    id CHAR(36) CHARACTER SET ascii PRIMARY KEY,
    author_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    note_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    scope VARCHAR(8) NOT NULL,
    target_id CHAR(36) CHARACTER SET ascii NOT NULL,
    revision BIGINT NOT NULL,
    title VARCHAR(120) NOT NULL,
    body TEXT NOT NULL,
    media_title VARCHAR(255) NOT NULL,
    playback_resource_id CHAR(36) CHARACTER SET ascii NOT NULL,
    source_room CHAR(36) CHARACTER SET ascii NOT NULL,
    position_ms BIGINT NOT NULL,
    created_at_ms BIGINT NOT NULL,
    revoked BOOLEAN NOT NULL DEFAULT FALSE,
    KEY recipient(scope,target_id,revoked,created_at_ms),
    FOREIGN KEY(author_id,note_id) REFERENCES notes(user_id,id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
