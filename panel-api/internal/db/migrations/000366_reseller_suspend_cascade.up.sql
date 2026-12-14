ALTER TABLE users
    ADD COLUMN suspended_with_reseller TINYINT(1) NOT NULL DEFAULT 0
    AFTER suspended;
