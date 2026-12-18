-- Use TEXT, not VARCHAR: server_settings is at InnoDB's in-row size ceiling.
-- (GH #1766; see migration 000301.)
ALTER TABLE server_settings ADD COLUMN panel_extra_hostnames TEXT NOT NULL DEFAULT '';
