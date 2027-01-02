# luna-scripts

Luna's scripts: n8n-style flows drawn in the dashboard — a trigger (a webhook, something that happened in an application, a schedule, a letter), then nodes that take a list of items and pass one on. It keeps the scripts and their published versions, runs them, and records what every node took and gave. Internal (`/internal/v1` with service tokens); its one public route is the scripts' webhooks, `/hooks/{app}/{token}`.

## Run it

The image is a static Go binary on distroless (non-root, no shell), listening on `:8080`.
It needs PostgreSQL, luna-jobs (the queue) and luna-sandbox (the Code node); the whole stack is in Luna's
`docker-compose.yml` (github.com/shibisty/luna-kubs) and in its Kubernetes manifests (`k8s/`).

```sh
docker run --rm alexandershibisty/luna-scripts:latest migrate   # the database migrations, then
docker run -p 8080:8080 --env-file luna-scripts.env alexandershibisty/luna-scripts:latest
```

Commands: no argument — the server; `migrate` — pending migrations (an init
container in Kubernetes); `healthcheck` — the image's health check (`GET /healthz`).

## Environment

| Variable | |
| --- | --- |
| `DATABASE_DSN` | `postgres://scripts_service:…@postgres:5432/scripts_db?sslmode=require` |
| `SCRIPTS_TOKENS` | who may call it: the dashboard's token(s) |
| `SCRIPTS_EVENTS_TOKENS` | the token the other services and the mail server report events with |
| `LUNA_JOBS_URL`, `LUNA_JOBS_TOKEN`, `SCRIPTS_JOBS_TARGET_TOKEN` | luna-jobs: runs are queued there and come back when their turn comes |
| `LUNA_SANDBOX_URL`, `LUNA_SANDBOX_TOKEN` | luna-sandbox, where the Code node's JavaScript runs |
| `LUNA_AUTH_URL`, `LUNA_FORMS_URL`, `LUNA_PAGES_URL`, `LUNA_FILES_URL` with their `…_TOKEN` | the services the Luna nodes read and write |
| `LUNA_VAULT_URL`, `LUNA_VAULT_TOKEN` | luna-vault: secrets a request is signed with, by name |
| `SCRIPTS_PUBLIC_URL` | the public address of the webhooks (`https://hooks.example.com`) |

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

Source: https://github.com/shibisty/luna-kubs (the stack) · https://github.com/shibisty/luna-scripts
