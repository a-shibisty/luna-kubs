# luna-sandbox

Runs one piece of JavaScript in isolation: code and arguments in, the result out, with a time limit and a memory limit. It exists so that the scripts of Luna's developers (the Code node of luna-scripts) never run inside a service that holds anything, and so that no script — careless or hostile — can take a service down. No database, nothing stored, no network for the code. Internal only: `/internal/v1/run` with a service token.

## Run it

The image is a static Go binary on distroless (non-root, no shell), listening on `:8080`.
It needs nothing but its caller; the whole stack is in Luna's
`docker-compose.yml` (github.com/shibisty/luna-kubs) and in its Kubernetes manifests (`k8s/`).

```sh
docker run -p 8080:8080 --env-file luna-sandbox.env alexandershibisty/luna-sandbox:latest
```

Commands: no argument — the server; `healthcheck` — the image's health check (`GET /healthz`).

## Environment

| Variable | |
| --- | --- |
| `SANDBOX_TOKENS` | who may call it (luna-scripts) |
| `SANDBOX_CONCURRENCY`, `SANDBOX_WAITING`, `SANDBOX_WAIT` | runs at once (8), how many may wait (32) and for how long (`2s`) |
| `SANDBOX_DEFAULT_TIMEOUT`, `SANDBOX_MAX_TIMEOUT` | a run's time: `5s`, at most `30s` |
| `SANDBOX_DEFAULT_MEMORY`, `SANDBOX_MAX_MEMORY` | a run's memory, MB: 64, at most 256 |
| `SANDBOX_MAX_CODE`, `SANDBOX_MAX_ARGS`, `SANDBOX_MAX_RESULT` | sizes of what goes in and comes out |

Common to the Go services: `APP_ENV` (production), `APP_URL` (its address),
`HTTP_ADDR` (`:8080`), `HTTP_TRUSTED_PROXIES` (`private`: client addresses from the
cluster's proxies), `API_DOCS` (`true`: the OpenAPI docs), `LOG_LEVEL`.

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

Source: https://github.com/shibisty/luna-kubs (the stack) · https://github.com/shibisty/luna-sandbox
