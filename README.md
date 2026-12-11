# Blendartai

<p align="center"><img src="docs/icon.png" width="120"></p>

A self-hosted image mixer with a web panel. Drop in your images; Blendartai keeps picking two at random, has one AI model describe the **first image in the style of the second**, saves that description, has a second AI model draw it, and repeats until it has made the number of images you asked for (100 by default). Pause, resume or stop at any time to look at the results.

## Install

On an Ubuntu/Debian server (amd64 or arm64), as root:

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/sahand363/blendartai/main/scripts/install.sh)
```

The installer asks for a port (default 2096), starts the panel on plain HTTP and opens the SSH menu.

SSL is added only from the menu (`sudo blendartai`, option 7 SSL / domain): reuse a certificate already on the server (certbot, x-ui), Let's Encrypt (only when port 80 is free or the panel is on 443; it never takes a port from another program), self-signed, your own certificate files, or a reverse proxy.

It prints the panel address and a one-time **setup code**. Open the panel, enter the code and create your admin login.

Run the installer again at any time to update; data and settings stay.

## SSH menu

```bash
sudo blendartai
```

Start, stop, restart, login info, reset the admin password, change the port, SSL/domain, live logs, update, roll back to the previous version, uninstall, backup / restore.
Shortcuts: `sudo blendartai info|restart|logs|update|rollback|reset-password|backup [FILE]|restore FILE [--settings] [--overwrite]`.

## Using the panel

1. **Models**: add providers (OpenAI, Gemini, Anthropic, or Custom for any OpenAI-compatible API). The key is checked and the model list loaded. Mark one model **Describe** (it must see images) and one **Image** (it must make images). Anthropic can only describe. Each model has a **Test** button (a one-word chat for text models, a lookup for image-only models, so it costs almost nothing) and each provider has **Test all**, which tests the listed models one by one (use Filter to test a few). The active image model card has **Test draw**, which makes one real picture.
2. **Sources** and **Styles**: drag in your images (PNG, JPEG, WebP, 20 MB max each). Sources give the subject (first image). Styles give the look (second image). Choose where the style image comes from: Styles only, Sources only, or both.
3. **Dashboard**: set how many images to make and Start. Pause, Resume, Stop. Turn **Make images** off to write descriptions only (no image model needed, nothing drawn); the run then counts descriptions. The **Live** card shows the current step (Pick pair, Describe, Draw, Save) with a timer and the two source images being mixed; **Activity** is a running log; **Latest result** shows the newest description with its two sources and the image.
4. **Descriptions**: every step of a run, newest first: the content image, the style image, the description written from them, and the image drawn from it, with timings, errors, Copy and Keep. **Copy all** and **Download .txt** give every description of the run, one per paragraph. Updates live while the run is going.
5. **Gallery**: every step shows its image and description. Open one and press K to keep or X to reject.
6. **Picked**: kept images, downloadable as a zip.

**Settings** holds the describe instruction, image size (1K, 2K, 4K or WxH), an optional price per image and per description and a dollar cap, where style images come from, pacing (a pause between steps, and on a rate limit how long to wait and how many times to retry before stopping), an outbound proxy for AI calls (ssh, http, https or socks5), and backup / restore. The describe instruction defaults to a prompt that keeps the subject of the first image in the exact style of the second, and a line added to the end of every description (default: centered portrait on a pure black background) can be changed or cleared.

Image sizes: OpenAI's gpt-image and DALL-E models only draw 1024 px squares (or the sizes you type as WxH), so 2K and 4K ask them for their high quality instead; Imagen 4 gets 1K or 2K; Gemini image models get 1K, 2K or 4K; custom servers get 1024, 2048 or 4096 px squares.

If the server restarts in the middle of a run, the run is closed as *interrupted* when the panel comes back; start a new one to go on.

A run stops by itself when it reaches the target, hits the dollar cap, the provider says the quota is used up, the key is rejected, or five steps fail in a row.

## Move to another server (backup / restore)

A backup is one zip with every run (images, descriptions, step logs), Picked, Sources, Styles and, if you want, the settings (providers, prompts, proxy; API keys only when you tick it). The admin login and certificates are never in it.

- **From the panel**: Settings, *Backup and move to another server*. Download on the old server, then on the new one pick the file under *Restore a backup*.
- **Over SSH** (better for big backups):

```bash
# old server
sudo blendartai backup /root/blend.zip          # add --no-keys to leave API keys out
scp /root/blend.zip root@NEW-SERVER:/root/
# new server (after the normal install)
sudo blendartai restore /root/blend.zip --settings
```

A restore only adds files that are missing, so running it twice is safe. `--overwrite` (or the panel checkbox) replaces files that already exist; `--settings` replaces the settings too. When a backup was made without keys, providers keep the keys they already have on the new server.

## Proxy through another server (SSH)

If the AI providers can't be reached from this server, send the calls through any other server you can log in to with SSH. Nothing has to be installed there.

1. Settings, *Proxy for AI calls*: write `ssh://root@203.0.113.10:22` (user, IP and SSH port of the other server).
2. Type its SSH password, or paste a private key (plus its passphrase in the password box if it has one).
3. Press **Save and test proxy**. It shows the IP the providers will see; that should be the other server's IP.

The server's fingerprint is saved on the first connection and checked every time after, so a different server can't pretend to be yours. If you rebuild that server, press *Forget* next to the fingerprint. The other server must allow TCP forwarding (`AllowTcpForwarding yes`, the default in OpenSSH).

`socks5://`, `http://` and `https://` proxies still work, for example an `ssh -D 1080` tunnel or a v2ray/xray client listening locally: `socks5://127.0.0.1:1080`.

## Files

- `/etc/blendartai/blendartai.env`: port, SSL, domain (edited by the menu)
- The panel runs as the `blendartai` system user (only able to bind ports below 1024 and read certificate files).
- `/var/lib/blendartai/`: `settings.json` (providers, keys and SSH proxy secrets, mode 600), `auth.json`, `sources/`, `styles/`, `runs/<run>/<step>/` (image, `.json` metadata, `description.txt`, `step.json`), `runs/<run>/sources/` (copies of the sources the run used), `runs/<run>/events.log`, `picked/`

## Build

```bash
go test ./...
go build -ldflags "-X main.version=dev" ./cmd/blendartai
```

Tagging `vX.Y.Z` builds linux amd64/arm64 and publishes a release with `SHA256SUMS`.
