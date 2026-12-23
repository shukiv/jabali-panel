-- C2b-1: a deleted contained account stays contained until its Linux account
-- is gone. The tombstone remembers the containment the user row (and, by FK
-- cascade, its account_containments row) took with it.
ALTER TABLE user_teardowns
    ADD COLUMN contain_egress TINYINT(1) NOT NULL DEFAULT 0,
    ADD COLUMN contain_mail_domains TEXT NULL;
