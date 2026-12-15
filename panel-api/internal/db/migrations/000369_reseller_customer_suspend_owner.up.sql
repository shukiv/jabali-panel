ALTER TABLE users
    ADD COLUMN suspended_by_reseller TINYINT(1) NOT NULL DEFAULT 0
    AFTER suspended_with_reseller;
