# Run it on a server

Any machine with Docker will do. Vocero needs about 10 MB of memory, plus room on disk for your pictures and videos.

- [Give it an address](#give-it-an-address)
- [First start](#first-start)
- [Update](#update)
- [Back up and restore](#back-up-and-restore)
- [Settings](#settings)
- [Without Docker](#without-docker)
- [If something is wrong](#if-something-is-wrong)

## Give it an address

Vocero listens on port 4180 of the machine itself. A reverse proxy in front adds HTTPS. Two things have to match: the proxy's address and `VOCERO_URL` in `compose.yaml`.

```yaml
    environment:
      VOCERO_URL: https://social.example.com
```

**Caddy** gets the certificate for you. This is the whole `Caddyfile`:

```
social.example.com {
	reverse_proxy localhost:4180
}
```

**nginx** needs to let large files through and must not hold back live updates:

```nginx
location / {
	proxy_pass http://127.0.0.1:4180;
	proxy_http_version 1.1;
	proxy_set_header Host $host;
	proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
	client_max_body_size 0;
	proxy_request_buffering off;
	proxy_read_timeout 1h;
}
```

**No public address?** A tunnel such as Cloudflare Tunnel or Tailscale Funnel gives you one without opening ports. Point it at `http://localhost:4180` and put its address in `VOCERO_URL`.

If the proxy runs in Docker too, put both in the same network and point it at `vocero:4180`.

## First start

```bash
docker compose up -d --build
```

On a public address, only someone who can read the server's log may create the first account. Vocero writes the link there:

```bash
docker compose logs vocero
```

Then [connect a network](networks.md) and [introduce your agent](../README.md#get-started-in-3-minutes), with your address instead of `localhost:4180`.

## Update

```bash
git pull
```

```bash
docker compose up -d --build
```

It takes a second or two. Posts that were due meanwhile go out right after.

## Back up and restore

Three things matter: the database, the key that encrypts your tokens, and the media. You can copy them while Vocero runs.

```bash
docker compose exec -T vocero /vocero backup - > vocero.db
```

```bash
docker compose cp vocero:/data/secret.key .
```

```bash
docker compose cp vocero:/data/media .
```

Keep `secret.key` somewhere else than the database. Whoever has both can post as you.

To restore, put `vocero.db`, `secret.key` and `media` in an empty folder called `backup`, and start with an empty volume:

```bash
docker compose create --build
```

```bash
docker compose cp -a backup/. vocero:/data/
```

```bash
docker compose start
```

Stop the old server before you start the new one. Two servers with the same data would publish the same posts.

## Settings

Everything you change often is in the app. These are for the server:

| Variable | What it does | Without it |
| --- | --- | --- |
| `VOCERO_URL` | The address people and networks use | `http://localhost:4180` |
| `VOCERO_ADDR` | Where it listens. `:4180` also accepts other machines | `127.0.0.1:4180`, and `:4180` in the container |
| `VOCERO_DATA` | The folder for data | `data`, or `/data` in Docker |
| `VOCERO_SECRET` | Encrypts tokens, instead of the file `secret.key` | A key is made and kept in the data folder |
| `VOCERO_PRIVATE_URLS` | Set it to `1` to let webhooks and automations call addresses in your own network, such as n8n on the same machine | Private addresses are refused |
| `VOCERO_DEBUG` | Set it to `1` for a talkative log | Only what matters |
| `VOCERO_X_CLIENT_ID` and so on | Keys of your developer apps. [Each network](networks.md) lists its own | You enter them in the app |

## Without Docker

Build it with Go 1.27 and Bun. The result is one file with everything inside.

```bash
make build
```

```bash
VOCERO_URL=https://social.example.com VOCERO_DATA=/var/lib/vocero ./vocero serve
```

A service for systemd, in `/etc/systemd/system/vocero.service`:

```ini
[Unit]
Description=Vocero
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/vocero serve
Environment=VOCERO_URL=https://social.example.com
Environment=VOCERO_ADDR=127.0.0.1:4180
Environment=VOCERO_DATA=/var/lib/vocero
StateDirectory=vocero
DynamicUser=yes
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

## If something is wrong

| What you see | What to do |
| --- | --- |
| Someone forgot their password | `docker compose exec vocero /vocero password them@example.com` |
| "another Vocero is using" the folder | Two are running. Stop one |
| A network says the redirect address is wrong | It must be `VOCERO_URL` followed by `/connect/callback`, in the app and in the developer page of the network |
| Pictures fail on Instagram or Threads | Open `VOCERO_URL` from your phone without Wi-Fi. If that does not work, the network cannot reach it either |
| An agent cannot sign in | The address you gave it must be `VOCERO_URL` followed by `/mcp` |
| A post says its result is unclear | The network never confirmed it. Look at your profile, then choose whether it is live or should go out again |
