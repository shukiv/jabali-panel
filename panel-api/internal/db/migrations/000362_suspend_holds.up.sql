-- What a suspension changed on the host, so lifting it undoes exactly that.
-- database_users.suspend_locked: the account was unlocked and the suspension
-- locked it (MariaDB ACCOUNT LOCK, PostgreSQL NOLOGIN). python_apps
-- .suspend_stopped: the app was running and the suspension stopped it.
ALTER TABLE database_users
  ADD COLUMN suspend_locked TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE python_apps
  ADD COLUMN suspend_stopped TINYINT(1) NOT NULL DEFAULT 0;
