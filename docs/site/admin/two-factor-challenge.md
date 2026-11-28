# Two-Factor Challenge (Admin)

After password auth, if a second factor is enrolled, Kratos asks for it: the 6-digit TOTP code, or a security key.

## Enrolling TOTP

Profile → Security → Two-Factor → Enable. Scan the QR with any TOTP app (Aegis, Authy, 1Password, Google Authenticator). Confirm with one valid code. The panel then displays **12 recovery codes** — store somewhere safe; each works once.

## Recovery codes

If you lose access to the TOTP secret:

1. On the challenge page, click **Use a recovery code**.
2. Paste one of the codes.
3. You're in; that code is now consumed.
4. Profile → Security → Two-Factor → Regenerate recovery codes (you should — the others are still valid).

## CLI escape hatch

If you have neither the TOTP secret nor recovery codes:

```bash
jabali user 2fa-reset <email|username|user-id>
```

(Requires root on the panel host. Direct DB + Kratos; bypasses HTTP auth.) It removes TOTP, security keys and recovery codes; the password and passkeys stay. The same applies to **Reset 2FA** on the Users page.

## Security keys and passkeys

Both are under Profile → Security, for admins and users alike:

- **Security keys (two-factor)** — a hardware key (YubiKey and similar) or the device's own authenticator, used as the second factor after the password. Name each key; you can register more than one. At sign-in, after the password, click **Use your security key**.
- **Passkeys (passwordless)** — sign in without a password, using Touch ID, Face ID, Windows Hello or a security key. On the login page, click **Sign in with a passkey**.

Both use WebAuthn and are tied to the panel's hostname.
