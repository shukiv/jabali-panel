# API Tokens

Create and manage your personal API tokens from **API Tokens** in the panel.
Choose **Full access** when a token needs every permission. Choose **Custom**
to select only the permissions it needs.

When creating a token through the API, send `full_access: true` to request
full access, or send one or more `scopes` for limited access. When using the
operator CLI, pass `--full` for full access or one or more `--scope` flags for
limited access. Full access must be chosen explicitly when creating a token.

The token secret is shown only once when it is created; save it somewhere safe.

Tokens cannot be created or revoked while a reseller is using **Log in as** on
your account; the reseller can still see the list. If your account moves to a
different owner (a reseller is attached to or detached from it), all your API
tokens are revoked and you get a notice. Create new ones in **API Tokens**.
