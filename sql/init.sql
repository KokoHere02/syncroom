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
    created_at_ms       BIGINT NOT NULL,
    updated_at_ms       BIGINT NOT NULL,

    PRIMARY KEY (id),
    UNIQUE KEY uq_users_phone (phone_e164),
    UNIQUE KEY uq_users_email (email_normalized),
    UNIQUE KEY uq_users_username (username_normalized),

    CONSTRAINT chk_users_id CHECK (CHAR_LENGTH(id) = 36 AND IS_UUID(id)),
    CONSTRAINT chk_users_login_identifier CHECK (
        phone_e164 IS NOT NULL OR email_normalized IS NOT NULL OR username_normalized IS NOT NULL
    ),
    CONSTRAINT chk_users_phone CHECK (
        CHAR_LENGTH(phone_e164) = 14 AND REGEXP_LIKE(phone_e164, '^[+]861[3-9][0-9]{9}$')
    ),
    CONSTRAINT chk_users_email CHECK (
        CHAR_LENGTH(email_normalized) > 0 AND email_normalized = LOWER(TRIM(email_normalized))
    ),
    CONSTRAINT chk_users_username CHECK (
        CHAR_LENGTH(username_normalized) > 0 AND username_normalized = TRIM(username_normalized)
        AND NOT REGEXP_LIKE(username_normalized, '[A-Z]', 'c')
    ),
    CONSTRAINT chk_users_nickname CHECK (CHAR_LENGTH(TRIM(nickname)) > 0),
    CONSTRAINT chk_users_password_hash CHECK (password_hash LIKE '$argon2id$_%'),
    CONSTRAINT chk_users_status CHECK (status IN ('active', 'disabled')),
    CONSTRAINT chk_users_role CHECK (role IN ('user', 'operator', 'admin')),
    CONSTRAINT chk_users_auth_version CHECK (auth_version >= 1),
    CONSTRAINT chk_users_timestamps CHECK (created_at_ms >= 0 AND updated_at_ms >= created_at_ms)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;

CREATE TABLE IF NOT EXISTS sessions (
    token  CHAR(43) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    data   BLOB NOT NULL,
    expiry DATETIME(6) NOT NULL,
    INDEX idx_sessions_expiry (expiry)
) ENGINE = InnoDB;

CREATE TABLE IF NOT EXISTS verification_send_limits (
    recipient_hash BINARY(32) PRIMARY KEY,
    sent_times JSON NOT NULL,
    last_sent_ms BIGINT NOT NULL,
    INDEX idx_verification_last_sent (last_sent_ms)
) ENGINE = InnoDB;
