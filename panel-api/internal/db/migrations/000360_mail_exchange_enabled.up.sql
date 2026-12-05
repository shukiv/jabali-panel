-- Exchange (Server Settings -> Mail): Stalwart's MAPI over HTTP, EWS,
-- ActiveSync and Exchange autodiscover on every mail.<domain>. Server-wide and
-- off by default; the panel sets Stalwart's x:Exchange.enable from it.
ALTER TABLE server_settings
  ADD COLUMN mail_exchange_enabled TINYINT(1) NOT NULL DEFAULT 0;
