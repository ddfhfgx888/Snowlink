# Security Policy

## Supported Versions

Security fixes are provided for the latest release on the `main` branch. Because `snowlink` is currently at v1, please upgrade both client and server binaries to the latest matching release before reporting issues.

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

If you discover a cryptographic flaw, authentication bypass, active-probing distinguishability issue, memory/DoS bug, or privilege escalation vulnerability:

1. Use **GitHub Security Advisories** ("Report a vulnerability" in the repository's **Security** tab) to submit a private report.
2. Include:
   - Affected component (`core/`, `server/`, `api/`, `client/`, or a specific `forks/<name>/` patch).
   - Steps to reproduce or a minimal proof of concept.
   - Impact assessment and, if known, a suggested mitigation.
3. Do **not** include live server IPs, domains, keys (`snowlink://...`), subscription tokens, or private keys in reports.

We aim to acknowledge reports within 72 hours and coordinate a fix before public disclosure.

## Operational Security Reminders

- Never commit `/etc/snowlink/server.json`, private keys (`*.pem`, `*.key`), Cloudflare API tokens, or real `snowlink://` share URIs to any repository.
- Verify downloaded release binaries against the published `SHA256SUMS` file.
- Keep `stats_listen` bound to `127.0.0.1` only; never expose it publicly.
