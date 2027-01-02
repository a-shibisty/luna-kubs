# luna-vault

The secrets of applications registered in luna-dashboard: passwords, API keys of other services, connection data, SSH keys, notes — encrypted with master keys the service is given and, for sealed vaults, with the owner's passphrase. Only the owner reads a value; scripts use a secret by name, for a request to the secret's own address. Internal only: the dashboard and luna-scripts call `/internal/v1`, nothing is public.

## Run it

The image is a static Go binary on distroless (non-root, no shell), listening on `:8080`.
It needs PostgreSQL; the whole stack is in Luna's
`docker-compose.yml` (github.com/shibisty/luna-kubs) and in its Kubernetes manifests (`k8s/`).

```sh
docker run --rm alexandershibisty/luna-vault:latest migrate   # the database migrations, then
docker run -p 8080:8080 --env-file luna-vault.env alexandershibisty/luna-vault:latest
```

Commands: no argument — the server; `migrate` — pending migrations (an init
container in Kubernetes); `healthcheck` — the image's health check (`GET /healthz`).

## Environment

| Variable | |
| --- | --- |
| `DATABASE_DSN` | `postgres://vault_service:…@postgres:5432/vault_db?sslmode=require` |
| `VAULT_MASTER_KEYS`, `VAULT_MASTER_KEY_ACTIVE` | the master keys, `id:base64(32 bytes)` pairs, and the one new secrets are sealed with. Keep them out of the database's backups |
| `VAULT_DASHBOARD_TOKEN` | the dashboard's token |
| `VAULT_SERVICE_TOKENS` | services that use secrets by name: `scripts:<token>` |
| `VAULT_UNLOCK_TTL`, `VAULT_UNLOCK_ATTEMPTS`, `VAULT_UNLOCK_LOCKOUT` | how long a passphrase keeps a vault open (`15m`), tries (5) and the pause after them |
| `VAULT_KDF_MEMORY`, `VAULT_KDF_TIME`, `VAULT_KDF_THREADS` | Argon2id for passphrases |

Common to the Go services: `APP_ENV` (production), `APP_URL` (its address),
`HTTP_ADDR` (`:8080`), `HTTP_TRUSTED_PROXIES` (`private`: client addresses from the
cluster's proxies), `API_DOCS` (`true`: the OpenAPI docs), `DB_DRIVER` (`postgres`).

## Tags

`<version>` (e.g. `0.2.0`) and `latest`. Built for linux/amd64.

## Luna

Luna is a platform for applications: accounts and sign-in, API keys, sites made in a
visual editor, files, forms, scripts, secrets and mail. Its images:

| Image | |
| --- | --- |
| `alexandershibisty/luna-dashboard` | the developer console, API keys, the site editor, sharing and teams |
| `alexandershibisty/luna-auth` | sign-up and sign-in of the applications' users |
| `alexandershibisty/luna-pages` | the applications' sites (CMS) |
| `alexandershibisty/luna-files` | files: folders, uploads, public links |
| `alexandershibisty/luna-forms` | the sites' forms and their submissions |
| `alexandershibisty/luna-scripts` | scripts: flows of nodes started by webhooks, events and schedules |
| `alexandershibisty/luna-jobs` | the queue of jobs and the cron schedules |
| `alexandershibisty/luna-sandbox` | isolated JavaScript for the scripts' Code node |
| `alexandershibisty/luna-vault` | the applications' secrets, encrypted |
| `alexandershibisty/luna-nginx` | the edge: TLS and the services' hosts |
| `alexandershibisty/luna-postgres` | PostgreSQL 18 with TLS and the services' databases |
| `alexandershibisty/luna-mail` | postfix, dovecot and rspamd; the projects' mailboxes |

Source: https://github.com/shibisty/luna-kubs (the stack) · https://github.com/shibisty/luna-vault
