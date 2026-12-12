UPDATE domains SET ssl_enabled = 0 WHERE ssl_mode = 'none' AND ssl_enabled = 1;
