# Настройка

- [Что понадобится](#что-понадобится)
- [Первый запуск](#первый-запуск)
- [Домены](#домены)
- [Сертификаты](#сертификаты)
- [Переменные .env](#переменные-env)
- [Почта](#почта)
- [Хранение файлов](#хранение-файлов)
- [Администратор](#администратор)
- [Обновление](#обновление)
- [Резервные копии](#резервные-копии)
- [Если что-то не работает](#если-что-то-не-работает)
- [Kubernetes](#kubernetes)

## Что понадобится

- Docker с Compose и git.
- Токен GitHub: сборка скачивает пакеты через GitHub API, а без токена там только 60 запросов в час.
  Подойдёт любой, даже без прав. В образы он не попадает.
- Свободные порты 80 и 443. База слушает только `127.0.0.1:5433`.

Go и [gtr](https://github.com/shibisty/gtr-manager) нужны только для разработки и проверки `smoke`.

## Первый запуск

**1. Скачайте репозиторий вместе с сервисами.**

```bash
git clone --recurse-submodules https://github.com/a-shibisty/luna-kubs.git
cd luna-kubs
cp .env.example .env
```

**2. Создайте секреты.** Каждая команда выводит новое случайное значение, вставьте его в `.env`:

```bash
openssl rand -hex 32                  # отдельное для каждого секрета и пароля из списка ниже
echo "v1:$(openssl rand -base64 32)"  # VAULT_MASTER_KEYS
```

Без этих значений система не запустится:

| Переменная | Что это |
| --- | --- |
| `AUTH_JWT_SECRET` | подпись токенов пользователей |
| `LUNA_SERVICE_TOKEN` | общий токен, по которому сервисы узнают друг друга |
| `VAULT_DASHBOARD_TOKEN` | токен дашборда для хранилища секретов |
| `VAULT_MASTER_KEYS` | главный ключ хранилища секретов |
| `VAULT_SCRIPTS_TOKEN` | токен скриптов для хранилища секретов |
| `SCRIPTS_DASHBOARD_TOKEN` | токен дашборда для скриптов |
| `SCRIPTS_EVENTS_TOKEN` | токен, с которым сервисы сообщают скриптам о событиях |
| `JOBS_SCRIPTS_TOKEN`, `JOBS_DASHBOARD_TOKEN` | токены скриптов и дашборда для очереди заданий |
| `JOBS_TARGET_TOKEN` | токен, с которым очередь запускает скрипты |
| `SANDBOX_TOKEN` | токен скриптов для песочницы |

Туда же впишите `GITHUB_TOKEN` и, если это не локальная проба, свои пароли баз: `POSTGRES_PASSWORD`,
`AUTH_DB_PASSWORD`, `DASHBOARD_DB_PASSWORD`, `PAGES_DB_PASSWORD`, `FILES_DB_PASSWORD`,
`FORMS_DB_PASSWORD`, `VAULT_DB_PASSWORD`, `JOBS_DB_PASSWORD`, `SCRIPTS_DB_PASSWORD`. Они входят в строку подключения, поэтому берите только буквы,
цифры, `-` и `_`.

> Сохраните `VAULT_MASTER_KEYS` отдельно от сервера и от копий базы. Без него обычные хранилища
> секретов не расшифровать.

**3. Настройте имена.** Для локального запуска добавьте строку в `/etc/hosts` (в Windows —
`C:\Windows\System32\drivers\etc\hosts`):

```
127.0.0.1 dashboard.luna.local auth.luna.local pages.luna.local files.luna.local forms.luna.local hooks.luna.local
```

Для сервера выполните разделы [Домены](#домены) и [Сертификаты](#сертификаты).

**4. Соберите и запустите.**

```bash
docker compose build
docker compose up -d nginx luna-vault luna-jobs luna-sandbox
```

Вторая команда запускает всё, кроме почтового сервера и веб-почты. Базы создаются и обновляются сами.

**5. Проверьте.**

```bash
docker compose ps
curl -k https://dashboard.luna.local/healthz
```

Откройте `https://dashboard.luna.local`, зарегистрируйтесь и создайте проект. Локальный сертификат
самоподписанный, поэтому браузер предупредит о нём.

## Домены

Каждому публичному сервису нужно своё имя. В форке дашборд сам стоит на поддомене, поэтому сервисы
получают **приставку**, а не ещё один уровень:

| Переменная | Значение в форке | Сервис |
| --- | --- | --- |
| `DASHBOARD_DOMAIN` | `sasha.experthomecleaners.com` | дашборд |
| `AUTH_DOMAIN` | `auth-sasha.experthomecleaners.com` | пользователи |
| `PAGES_DOMAIN` | `pages-sasha.experthomecleaners.com` | страницы |
| `FILES_DOMAIN` | `files-sasha.experthomecleaners.com` | файлы |
| `FORMS_DOMAIN` | `forms-sasha.experthomecleaners.com` | формы |
| `HOOKS_DOMAIN` | `hooks-sasha.experthomecleaners.com` | вебхуки скриптов |

Так один сертификат `*.experthomecleaners.com` подходит всем. Имя `auth.sasha.experthomecleaners.com`
он бы не покрыл.

1. Создайте в DNS запись `A` для каждого имени с адресом сервера.
2. Впишите имена в `.env` (в `.env.example` они уже есть, закомментированы).
3. **Для другого домена** замените имена ещё и в строках `server_name` файлов
   `nginx/sites/*.luna.conf`: nginx в Docker берёт их оттуда, а не из `.env`.
4. Примените: `docker compose up -d nginx luna-vault luna-jobs luna-sandbox`, затем `docker compose restart nginx`.

У `luna-vault`, `luna-jobs`, `luna-sandbox` и `luna-scripts` публичных имён нет и быть не должно. Имя `hooks-…`
открывает только адреса `/hooks/…`, которые запускают скрипты.

## Сертификаты

При первом запуске nginx создаёт самоподписанный сертификат `nginx/ssl/default.crt` с ключом
`nginx/ssl/default.key`. Для сервера замените оба файла настоящими, под теми же именами:

- `default.crt` — сертификат вместе с промежуточными (полная цепочка);
- `default.key` — закрытый ключ.

```bash
docker compose exec nginx nginx -t
docker compose restart nginx
```

Сертификат должен покрывать все шесть имён. Docker-вариант сам его не получает и не продлевает: после
продления замените файлы и перезапустите nginx. Папка `nginx/ssl` не попадает в git.

## Переменные .env

После изменения `.env` примените его:

```bash
docker compose up -d nginx luna-vault luna-jobs luna-sandbox
docker compose restart nginx
```

Перезапуск nginx нужен, чтобы он нашёл пересозданные сервисы по новым внутренним адресам.

| Переменная | По умолчанию | Для чего |
| --- | --- | --- |
| `APP_ENV` | `local` | `production` для сервера |
| `*_DOMAIN` | `*.luna.local` | [имена сервисов](#домены) |
| `AUTH_MAIL_*` | пусто | [письма для сброса пароля](#почта) |
| `FILES_*` | диск сервера | [хранение файлов](#хранение-файлов) |
| `FILES_QUOTA` | `1GiB` | место на один проект |
| `FILES_KEEP_VERSIONS` | `10` | сколько старых версий файла хранить, `0` — не хранить |
| `VAULT_MASTER_KEY_ACTIVE` | пусто | какой главный ключ использовать, если их несколько |
| `MAIL_DOMAIN`, `MAIL_USERNAME`, `MAIL_PASSWORD` | `mail.luna.local`, пусто | встроенный почтовый сервер |
| `MAIL_API_TOKEN` | пусто | раздел **Сообщения** и отправка писем из скриптов; пусто — выключено |
| `MAIL_SEND_LIMIT_HOUR`, `MAIL_SEND_LIMIT_DAY` | `100`, `500` | скольким получателям ящик может написать за час и за сутки |
| `RECAPTCHA_SITE_KEY`, `RECAPTCHA_SECRET_KEY` | пусто | reCAPTCHA при входе, регистрации и сбросе пароля; пусто — выключена |
| `A11Y_WIDGET` | `on` | кнопка специальных возможностей. Это скрипт стороннего сайта; `off` — не загружать |
| `CO2_BADGE` | `on` | значок углеродного следа внизу страниц; `off` — убрать |

У сервисов есть и другие настройки: сроки входа, лимиты форм и загрузок. Они перечислены с пояснениями в
`luna-<сервис>/.env.example`. В `docker-compose.yml` их нет, поэтому добавляйте их в файл
`docker-compose.override.yml` рядом с ним и не коммитьте его, если там есть секреты:

```yaml
services:
  luna-dashboard:
    environment:
      AUTH_SESSION_TTL: 1h
      LEGAL_OPERATOR: "Название компании"   # для /terms и /privacy
      LEGAL_EMAIL: "legal@example.com"
  luna-forms:
    environment:
      FORMS_RATE: "20"
```

**Смена паролей баз.** Пароли сервисов обновятся при следующем запуске. `POSTGRES_PASSWORD`
действует только при создании базы: на работающей системе сначала смените пароль роли `auth` в
PostgreSQL, потом значение в `.env`.

**Смена главного ключа хранилища.** Добавьте новый ключ через запятую
(`VAULT_MASTER_KEYS=v1:…,v2:…`), укажите `VAULT_MASTER_KEY_ACTIVE=v2`, перезапустите и выполните:

```bash
docker compose exec luna-vault /app vault:rotate-master
```

После этого `v1` можно убрать.

## Почта

Письма нужны для сброса пароля пользователей. Подойдёт любой почтовый сервис с SMTP:

```
AUTH_MAIL_HOST=smtp.example.com
AUTH_MAIL_PORT=587
AUTH_MAIL_USERNAME=<логин>
AUTH_MAIL_PASSWORD=<пароль>
AUTH_MAIL_FROM=Luna <no-reply@example.com>
```

Пока `AUTH_MAIL_HOST` пуст, при `APP_ENV=local` письма только пишутся в журнал
(`docker compose logs luna-auth`), а при `APP_ENV=production` не отправляются вовсе.

В репозитории есть и свой почтовый сервер с веб-почтой (`docker compose up -d mail roundcube`).
Сначала заполните `MAIL_DOMAIN`, `MAIL_USERNAME` и `MAIL_PASSWORD`. Он займёт порты 25, 587, 993 и 8081.

## Хранение файлов

По умолчанию (`FILES_STORAGE=disk`) файлы лежат на сервере, в томе Docker `files-data`. Чтобы хранить их
в DigitalOcean Spaces или другом S3-хранилище:

```
FILES_STORAGE=s3
FILES_S3_ENDPOINT=https://fra1.digitaloceanspaces.com
FILES_S3_REGION=fra1
FILES_S3_BUCKET=<имя бакета>
FILES_S3_KEY=<ключ>
FILES_S3_SECRET=<секрет>
FILES_PUBLIC_URL=https://<имя бакета>.fra1.cdn.digitaloceanspaces.com
```

В настройках CORS бакета разрешите с адреса дашборда методы `PUT` и `GET` и заголовки `Content-Type` и
`x-amz-acl`, иначе не загрузятся файлы больше 10 МиБ. Уже загруженные файлы при смене хранилища сами
не переносятся.

## Администратор

Обычный аккаунт видит только свои проекты. Администратор через приложение Luna Admin видит все.
Сначала зарегистрируйте аккаунт в дашборде, затем выполните:

```bash
docker compose exec luna-dashboard /app admin:grant you@example.com
```

`admin:revoke` снимает право, `admin:list` показывает администраторов.

> Команда `db:seed --only Platform` для запуска не нужна. Она создаёт аккаунт владельца, записанный в
> `luna-dashboard/database/seeders/platform.go`, и делает его администратором. Если она вам нужна,
> сначала впишите туда себя.

## Обновление

Сначала сделайте [резервную копию](#резервные-копии), затем:

```bash
git pull --ff-only
git submodule sync
git submodule update --init
docker compose build
docker compose up -d nginx luna-vault luna-jobs luna-sandbox
docker compose restart nginx
```

Если в `.env.example` появились новые обязательные секреты, сначала добавьте их в `.env`: без них
`docker compose` остановится с сообщением `set … in .env`. Для новых сервисов нужна и новая запись DNS.

Изменения в базах применяются сами до запуска новой версии. `git submodule sync` нужен, чтобы сервисы
брались по адресам из этого репозитория.

## Резервные копии

Нужно сохранять три вещи:

1. **Базы** всех сервисов:

   ```bash
   docker compose exec -T postgres pg_dumpall -U auth | gzip > luna-db.sql.gz
   ```

2. **Файлы**, если они на диске (при S3 они в бакете). Полное имя тома покажет `docker volume ls`,
   обычно это `luna-kubs_files-data`:

   ```bash
   docker run --rm -v luna-kubs_files-data:/data:ro -v "$PWD":/backup alpine tar czf /backup/luna-files.tgz -C /data .
   ```

3. **`.env`** — отдельно от копий базы, в защищённом месте. Без `VAULT_MASTER_KEYS` обычные хранилища
   секретов не восстановить.

Команда `docker compose down` данные сохраняет, а `docker compose down -v` удаляет их безвозвратно.

## Если что-то не работает

Начните с `docker compose ps` и `docker compose logs <сервис>`.

| Что видно | Причина и решение |
| --- | --- |
| `set … in .env` при запуске | не заполнен обязательный секрет, см. [Первый запуск](#первый-запуск) |
| сборка падает на загрузке пакетов | проверьте `GITHUB_TOKEN` |
| папки `luna-*` пустые | `git submodule update --init` |
| браузер ругается на сертификат | стоит самоподписанный или имя не входит в сертификат, см. [Сертификаты](#сертификаты) |
| `502 Bad Gateway` от nginx | сервис пересоздан или не запущен: `docker compose restart nginx`, затем журнал сервиса |
| открывается не тот сервис | имени нет в `server_name` в `nginx/sites` |
| в разделе дашборда «Сервис недоступен» | остановлен нужный сервис: auth, pages, files, forms, vault, scripts, jobs или mail |
| скрипт стоит в очереди и не выполняется | не запущен `luna-jobs`; если падает только узел **Code**, не запущен `luna-sandbox` |
| `mail` постоянно перезапускается | не заданы `MAIL_USERNAME` и `MAIL_PASSWORD`; если он не нужен: `docker compose stop mail roundcube` |
| не приходит письмо для сброса пароля | проверьте [почту](#почта) и **URL сброса пароля** в проекте |
| ключ отвечает `401` или `403` | ключ отозван, не хватает права или сайта нет в разрешённых источниках |

Сквозная проверка с Go и gtr регистрирует разработчика, создаёт проект и ключ и проверяет вход:

```bash
gtr install
cd luna-cli
go run . smoke --insecure
```

Для сервера вместо `--insecure` укажите `--dashboard https://<дашборд> --auth https://<auth>`. Проект
она удаляет, а аккаунт `smoke-…@luna.local` остаётся, его можно удалить через Luna Admin.

## Kubernetes

Порядок для minikube и DigitalOcean описан в [k8s/README.md](../k8s/README.md) (на английском). Имена
для DigitalOcean задаются в `k8s/do/settings.env`, секреты в `secrets.env`, `vault.env` и
`cloudflare.env`. Примеры лежат рядом с окончанием `.example`, сами файлы в git не попадают.
