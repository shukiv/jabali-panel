-- GH #2878: the number of background workers an account may own becomes a
-- hosting package setting. Every package, new and existing, gets the 10 that
-- was the fixed cap, so nothing changes until an administrator edits it.
ALTER TABLE hosting_packages ADD COLUMN max_background_workers INT UNSIGNED NOT NULL DEFAULT 10;
