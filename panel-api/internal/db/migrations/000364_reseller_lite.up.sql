-- Reseller lite L1a (Discussion #2701): schema only. Nothing reads these yet;
-- every account behaves as before.
--
-- users.is_reseller: the account may manage customer accounts. Default 0.
-- users.parent_user_id: the reseller that owns this customer account; NULL =
-- no reseller (owned by the server admin, as today). ON DELETE RESTRICT: a
-- reseller cannot be deleted while it still has customers.
-- Explicit COLLATE on every FK column: MariaDB needs the exact collation of
-- users.id / hosting_packages.id, or the FK fails with errno 150.
ALTER TABLE users
    ADD COLUMN is_reseller TINYINT(1) NOT NULL DEFAULT 0,
    ADD COLUMN parent_user_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NULL,
    ADD KEY ix_users_parent_user_id (parent_user_id),
    ADD CONSTRAINT fk_users_parent FOREIGN KEY (parent_user_id)
        REFERENCES users (id) ON DELETE RESTRICT;

-- A reseller's totals. 0 = nothing allowed, and no row = nothing allowed
-- (fail closed). Deleting the reseller deletes its row.
CREATE TABLE reseller_quotas (
    reseller_id      CHAR(26)        CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL,
    max_accounts     INT UNSIGNED    NOT NULL DEFAULT 0,
    max_disk_mb      BIGINT UNSIGNED NOT NULL DEFAULT 0,
    max_bandwidth_mb BIGINT UNSIGNED NOT NULL DEFAULT 0,
    PRIMARY KEY (reseller_id),
    CONSTRAINT fk_reseller_quotas_reseller FOREIGN KEY (reseller_id)
        REFERENCES users (id) ON DELETE CASCADE
)
ENGINE = InnoDB
DEFAULT CHARSET = utf8mb4
COLLATE = utf8mb4_unicode_ci;

-- The admin-made hosting packages a reseller may give its customers. Deleting
-- the reseller or the package deletes the row.
CREATE TABLE reseller_packages (
    reseller_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL,
    package_id  CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL,
    PRIMARY KEY (reseller_id, package_id),
    KEY ix_reseller_packages_package (package_id),
    CONSTRAINT fk_reseller_packages_reseller FOREIGN KEY (reseller_id)
        REFERENCES users (id) ON DELETE CASCADE,
    CONSTRAINT fk_reseller_packages_package FOREIGN KEY (package_id)
        REFERENCES hosting_packages (id) ON DELETE CASCADE
)
ENGINE = InnoDB
DEFAULT CHARSET = utf8mb4
COLLATE = utf8mb4_unicode_ci;
