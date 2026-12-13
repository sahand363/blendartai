# Changelog

## Unreleased

- Installer: no more `curl: (23) Failure writing output to destination` line when it looks up the latest release.
- **Categories** for Sources and Styles: make categories, tick images (or *Select all shown*) and move them into one with one button. Filter the box by category; uploads made while a category is open go into it. Rename or delete a category (its images stay, uncategorized). Stored in a hidden `.categories.json` in each box, so backups carry them.
- **Dashboard: choose categories for a run**. Under *Run*, pick which Source and Style categories the random pairs come from (none picked = all). Source images used as styles follow the Source choice. The activity log names the categories.
- **SSL when port 80 is taken**: SSH menu, SSL / domain, option 1. If another service (Caddy, nginx…) owns port 80, the menu asks whether to stop it for about a minute, gets a Let's Encrypt certificate with certbot and starts it again. Renewals pause it the same way through certbot hooks and restart the panel.

## v1.6.0

- **Foreign server relay**: Settings, *How AI calls go out*, *Through a foreign server*. Type the foreign server's IP, copy one command, paste it there. The panel connects by itself. TLS on port 443, a connect code both sides prove without sending, a 404 page for strangers (`scripts/relay.sh`, `blendartai-server relay`).
- Proxy (`http`, `https`, `socks5`) and SSH (`ssh://user@host:22`, nothing installed there) are still there as the advanced route.
- **Backup / restore**: one zip with runs, picked images, sources, styles and settings (keys optional). Panel (Settings) and SSH menu option 12. The same image is stored once, however many runs use it.
- **Run list** in Descriptions: a searchable list of about 12 rows. Select several runs and delete them together.
- **Copy** works on a plain-HTTP panel too (browsers block the modern clipboard without HTTPS).
- The model list no longer jumps to the top while models are being tested.
- The panel runs as its own system user instead of root. Plain-HTTP warning on the login page.
- 9 fixes from the code review.
