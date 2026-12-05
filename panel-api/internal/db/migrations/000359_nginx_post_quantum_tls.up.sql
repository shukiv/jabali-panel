-- Hybrid post-quantum TLS key exchange (X25519MLKEM768) for every vhost and the
-- panel on nginx. Default 1: the agent applies it where nginx's OpenSSL knows
-- the group and falls back to classical curves where it does not.
ALTER TABLE server_settings
  ADD COLUMN nginx_post_quantum_tls TINYINT(1) NOT NULL DEFAULT 1;
