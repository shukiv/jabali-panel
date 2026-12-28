-- target_user_created is 1 only when the migration job itself created its
-- target account. It is the sole proof that lets a run or a resume accept an
-- existing account without the admin's explicit adopt flag; a name match or a
-- stamped target_user_id proves nothing, so existing rows start at 0.
ALTER TABLE migration_jobs
  ADD COLUMN target_user_created TINYINT(1) NOT NULL DEFAULT 0 AFTER target_user_id;
