ALTER TABLE backup_jobs
    DROP KEY idx_backup_jobs_delete_requested,
    DROP COLUMN delete_next_attempt_at,
    DROP COLUMN delete_last_error,
    DROP COLUMN delete_attempts,
    DROP COLUMN delete_requested_by,
    DROP COLUMN delete_requested_at;
