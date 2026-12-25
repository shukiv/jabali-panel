# API Tokens

Create and manage your personal API tokens from **API Tokens** in the panel.
Choose **Full access** when a token needs every permission. Choose **Custom**
to select only the permissions it needs.

When creating a token through the API, send `full_access: true` to request
full access, or send one or more `scopes` for limited access. When using the
operator CLI, pass `--full` for full access or one or more `--scope` flags for
limited access. Full access must be chosen explicitly when creating a token.

The token list shows each token's permissions. A token with no permissions listed has full access.
The token secret is shown only once when it is created; save it somewhere safe.
