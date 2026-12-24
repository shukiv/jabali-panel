-- GH #2907: a tenant's own remote backup destinations (SFTP key-only, or
-- S3-compatible). Owned by one account; every query is scoped by user_id.
--
-- secret_enc is the S3 secret access key, sealed with the sso key; it stays
-- NULL for sftp rows (SFTP is key-only: the private key lives in the
-- tenant's own ~/.ssh). repo_password_enc is the restic repository password,
-- sealed the same way. Neither is ever returned by an API. sftp_host_key is
-- set by the server (first successful test), never from input.
-- Schema only; no seed rows.
CREATE TABLE user_backup_destinations (
  id                CHAR(26)        NOT NULL PRIMARY KEY,
  user_id           CHAR(26)        NOT NULL,
  name              VARCHAR(64)     NOT NULL,
  kind              ENUM('sftp','s3') NOT NULL,
  sftp_host         VARCHAR(253)    NOT NULL DEFAULT '',
  sftp_port         INT             NOT NULL DEFAULT 0,
  sftp_user         VARCHAR(64)     NOT NULL DEFAULT '',
  sftp_path         VARCHAR(255)    NOT NULL DEFAULT '',
  sftp_key_name     VARCHAR(64)     NOT NULL DEFAULT '',
  sftp_host_key     TEXT            NULL,
  s3_endpoint       VARCHAR(255)    NOT NULL DEFAULT '',
  s3_bucket         VARCHAR(63)     NOT NULL DEFAULT '',
  s3_prefix         VARCHAR(200)    NOT NULL DEFAULT '',
  s3_region         VARCHAR(32)     NOT NULL DEFAULT '',
  s3_access_key_id  VARCHAR(128)    NOT NULL DEFAULT '',
  secret_enc        VARBINARY(1024) NULL,
  repo_password_enc VARBINARY(1024) NOT NULL,
  created_at        DATETIME(6)     NOT NULL,
  updated_at        DATETIME(6)     NOT NULL,
  UNIQUE KEY uq_ubd_user_name (user_id, name),
  KEY idx_ubd_user (user_id),
  CONSTRAINT fk_ubd_user
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- GH #2907: which tenant destination kinds (CSV of sftp, s3) a package
-- allows. '' = none.
ALTER TABLE hosting_packages
  ADD COLUMN tenant_backup_destination_kinds VARCHAR(32) NOT NULL DEFAULT '';
