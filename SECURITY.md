# Security Policy

## Security Architecture

**PUQ-NAS** is designed around defense-in-depth defaults:

- **Read-Only OS Root:** System partitions (`/mnt/md0`) are mounted read-only; the root filesystem runs from an immutable SquashFS image with an in-memory overlay.
- **Mandatory `LUKS2` Encryption:** The configuration vault (`vault.luks`) and all user data volumes require `LUKS2` encryption. System swap (`md1`) is encrypted with an ephemeral per-boot key.
- **Cryptographically Signed Updates (Manual Only):** Automatic OS updates are intentionally disabled. Online release manifests are signed with **Ed25519** and every OS/Boot USB image is verified via **SHA-256** before staging.
- **Session & Access Hardening:** `HttpOnly`, `Secure`, and `SameSite` session cookies, optional RFC 6238 TOTP 2FA, CSRF `Origin` checks, `nftables` firewall profiles, `Auto-Block`, and automatic session revocation on password change/reset.
- **Application Isolation:** Third-party applications run in unprivileged Docker containers behind an authenticated reverse proxy with strict `Referer` and header-stripping enforcement.

## Supported Versions

Only the latest published release receives security fixes.

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Report security issues privately via:
- **Email:** `security@puqsoftware.com`
- **GitHub Security Advisories:** <https://github.com/puqcloud/puq-nas/security/advisories/new>

Include a clear description, affected version, steps to reproduce, and any proof-of-concept details. We will acknowledge receipt within 48 hours and coordinate a fix before public disclosure.
