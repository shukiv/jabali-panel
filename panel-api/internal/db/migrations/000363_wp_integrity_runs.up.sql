-- WordPress file integrity check runs (security program, 2026-12). One row
-- per check; the application page shows the latest. result is the JSON report
-- (finding lists are capped); error_text says why a check failed. The panel
-- keeps the last few runs per install; deleting the install deletes its runs.
CREATE TABLE wp_integrity_runs (
  id          CHAR(26) NOT NULL,
  install_id  CHAR(26) NOT NULL,
  state       VARCHAR(16) NOT NULL DEFAULT 'running', -- running|done|failed
  result      MEDIUMTEXT NULL,
  error_text  VARCHAR(1024) NOT NULL DEFAULT '',
  started_at  TIMESTAMP NULL,
  finished_at TIMESTAMP NULL,
  created_at  TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at  TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  KEY idx_wir_install_created (install_id, created_at),
  CONSTRAINT fk_wp_integrity_runs_install
    FOREIGN KEY (install_id) REFERENCES application_installs(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
