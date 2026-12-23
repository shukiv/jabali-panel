-- Background workers (GH #2878): a long-running command a tenant keeps alive
-- in their own sandbox. env_enc holds the env map as JSON sealed with the
-- SSO key; it is NULL when the worker has no env. enabled has no SQL default:
-- the model has no gorm default either, so an intentional 0 is written as 0.
CREATE TABLE background_workers (
  id             CHAR(26)       NOT NULL PRIMARY KEY,
  user_id        CHAR(26)       NOT NULL,
  name           VARCHAR(100)   NOT NULL,
  argv           TEXT           NOT NULL,
  workdir        VARCHAR(1024)  NOT NULL,
  env_enc        MEDIUMBLOB     NULL,
  restart        VARCHAR(16)    NOT NULL DEFAULT 'on-failure',
  restart_sec    INT            NOT NULL DEFAULT 5,
  memory_max_mb  INT            NULL,
  cpu_quota_pct  INT            NULL,
  enabled        TINYINT(1)     NOT NULL,
  last_error     VARCHAR(1024)  NULL,
  created_at     TIMESTAMP      NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at     TIMESTAMP      NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  UNIQUE KEY uq_background_workers_user_name (user_id, name),
  KEY idx_background_workers_user_id (user_id),
  CONSTRAINT fk_background_workers_user_id FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
