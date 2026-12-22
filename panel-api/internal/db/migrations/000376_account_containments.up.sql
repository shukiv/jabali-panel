-- C2a containment: records that an account has been administratively
-- contained (egress, mail, DNS, cron, site, docker all isolated).
CREATE TABLE account_containments (
    user_id              CHAR(26)        NOT NULL,
    reason               VARCHAR(500)    NOT NULL,
    contained_by         CHAR(26)        NULL,
    source               ENUM('manual','auto') NOT NULL,
    malware_event_id     CHAR(26)        NULL,
    malware_quarantine_id CHAR(26)       NULL,
    egress               TINYINT(1)      NOT NULL DEFAULT 0,
    cron                 TINYINT(1)      NOT NULL DEFAULT 0,
    mail                 TINYINT(1)      NOT NULL DEFAULT 0,
    site_offline         TINYINT(1)      NOT NULL DEFAULT 0,
    docker               TINYINT(1)      NOT NULL DEFAULT 0,
    contained_at         DATETIME(6)     NOT NULL,
    updated_at           DATETIME(6)     NOT NULL,

    PRIMARY KEY (user_id),
    CONSTRAINT fk_account_containments_user
        FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
)
ENGINE = InnoDB
DEFAULT CHARSET = utf8mb4
COLLATE = utf8mb4_unicode_ci;

ALTER TABLE domains ADD COLUMN contain_disabled TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE python_apps ADD COLUMN contain_stopped TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE docker_apps ADD COLUMN contain_stopped TINYINT(1) NOT NULL DEFAULT 0;