# luna-jobs

Luna's queue of jobs: what is waiting, in which order it runs (first come, first served between owners, a queue or a stack inside one), retries and cron schedules. It does not do the work: a job that is due is given to the service that owns its kind (scripts go to luna-scripts). Internal only: `/internal/v1` with service tokens, no public route.

## Run it

The image is a static Go binary on distroless (non-root, no shell), listening on `:8080`.
It needs PostgreSQL and the service it gives jobs to; the whole stack is in Luna's
`docker-compose.yml` (github.com/shibisty/luna-kubs) and in its Kubernetes manifests (`k8s/`).

```sh
docker run --rm alexandershibisty/luna-jobs:latest migrate   # the database migrations, then
docker run -p 8080:8080 --env-file luna-jobs.env alexandershibisty/luna-jobs:latest
```

Commands: no argument — the server; `migrate` — pending migrations (an init
container in Kubernetes); `healthcheck` — the image's health check (`GET /healthz`).

## Environment

| Variable | |
| --- | --- |
| `DATABASE_DSN` | `postgres://jobs_service:…@postgres:5432/jobs_db?sslmode=require` |
| `JOBS_TOKENS` | the tokens of its callers (luna-scripts, the dashboard) |
| `JOBS_TARGETS`, `JOBS_TARGET_TOKEN` | where a kind of job is run: `script=http://luna-scripts:8080/internal/v1/jobs/execute`, and the token it is called with |
| `JOBS_WORKERS`, `JOBS_GROUP_PARALLEL` | jobs at once in all (8) and per owner (1) |
| `JOBS_DEFAULT_TIMEOUT`, `JOBS_MAX_TIMEOUT` | a job's time: `60s`, at most `15m` |
| `JOBS_QUEUE_DRIVER` | `postgres` (default) or another queue of queue.go |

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

Source: https://github.com/shibisty/luna-kubs (the stack) · https://github.com/shibisty/luna-jobs
