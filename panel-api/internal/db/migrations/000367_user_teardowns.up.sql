CREATE TABLE user_teardowns (
    username VARCHAR(32) NOT NULL PRIMARY KEY,
    linux_uid INT UNSIGNED NOT NULL,
    attempts INT NOT NULL DEFAULT 0,
    last_error VARCHAR(1024) NOT NULL DEFAULT '',
    last_attempt_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL
);
