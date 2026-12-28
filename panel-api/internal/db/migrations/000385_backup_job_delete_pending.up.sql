-- GH #2998: deleting a backup only marks its row; a panel worker forgets the
-- restic snapshots in the background. A row is pending when
-- delete_requested_at IS NOT NULL.
ALTER TABLE backup_jobs
    ADD COLUMN delete_requested_at DATETIME NULL,
    ADD COLUMN delete_requested_by CHAR(26) NULL,
    ADD COLUMN delete_attempts INT UNSIGNED NOT NULL DEFAULT 0,
    ADD COLUMN delete_last_error VARCHAR(1024) NULL,
    ADD COLUMN delete_next_attempt_at DATETIME NULL,
    ADD KEY idx_backup_jobs_delete_requested (delete_requested_at);
