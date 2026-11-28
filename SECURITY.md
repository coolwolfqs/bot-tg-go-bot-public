# Security policy

## Do not publish secrets

Never commit or paste any of the following:

- Telegram Bot Tokens, model API keys, dashboard tokens or Control API tokens;
- production configuration, runtime JSON, message logs or Telegram user data;
- private keys, certificates, database snapshots or deployment credentials.

Use environment variables or a secret manager. `.env` and runtime data paths are ignored by default.

## Reporting a vulnerability

Please report security issues privately through GitHub Security Advisories when available. If that feature is not enabled, open a minimal Issue containing no secret or exploit payload and request a private contact channel. Do not disclose tokens, private configuration or user data in a public issue.
