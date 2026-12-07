# Self-hosted moenotes-api

This directory holds the gateway configuration template. The gateway is the only
component that talks to the game's gRPC servers; the bot never does.

## 1. Prepare directories

From `deploy/`:

```bash
mkdir -p data/moenotes-api data/cloud accounts/international
chmod 700 data/moenotes-api data/cloud accounts accounts/international
# The container runs as UID/GID 65532.
sudo chown -R 65532:65532 data/moenotes-api data/cloud
```

On Windows/Docker Desktop, use a Docker volume or adjust ownership inside the
container; NTFS ACLs do not map to Unix `0600`.

## 2. Fill `config.toml`

```bash
cp moenotes-api/config.example.toml data/moenotes-api/config.toml
```

Required values:

- `api_key`: at least 32 random ASCII characters. The cloud uses the same value
  as `MOENOTES_API_KEY`.
- `[session] region`, `origin`, `allowed_origins`, `client_version`.
- `[login.context]` device fields and `[login.sdk_http]` SDK fields. The project
  does not ship these values; copy them from an authorized client configuration.
- `[accounts] directory` and `sdk_ready` after the official SDK consent/checks.

## 3. Add one account per region

`accounts/international/worker.json`:

```json
{"user":"sdk-email@example.invalid","password":"OPERATOR_PASSWORD"}
```

- Mode `0600`, regular file, no symlink.
- One file per account. Use `strategy = "round_robin"` and multiple files only
  when you need more than one request per second.
- Never reuse a main account. Never commit this directory.

JP uses a separate credential import under `accounts/jp/`; see the upstream
`docs/jp-accounts.md`.

## 4. Validate and start

```bash
docker compose up -d moenotes-api
docker compose exec moenotes-api moenotes-server check-config
docker compose restart moenotes-api
curl -s http://127.0.0.1:8080/healthz
```

`/healthz` only reports process liveness. A protected query is what triggers
login and session creation:

```bash
curl -s http://127.0.0.1:8080/v1/status \
  -H "Authorization: Bearer $MOENOTES_API_KEY"
```

## 5. Capacity notes

- One account = one in-flight RPC, 1000 ms minimum interval, 32 queued requests,
  10 s deadline. That is roughly **1 request/second per account**.
- For a 10k-user bot, cache aggressively and add accounts only when the queue is
  consistently full.
- `/v1/status` exposes per-region and per-slot diagnostics. Alert on 401
  (credentials expired), 503 (maintenance/version) and queue depth.
- The gateway has no save endpoint. Saves come from the StarMoe Open Platform.

## 6. Security

- Bind `127.0.0.1:8080` (compose does). Never expose it to the public internet.
- Keep `config.toml` and `accounts/` at `0600/0700`.
- Use a dedicated game account; account bans and protocol changes are operational
  risks you accept by self-hosting.
- Pin the image by digest in production.
