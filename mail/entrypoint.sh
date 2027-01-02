#!/bin/sh
set -e

: "${MAIL_DOMAIN:?MAIL_DOMAIN env var is required}"
: "${MAIL_USERNAME:?MAIL_USERNAME env var is required (e.g. noreply)}"
: "${MAIL_PASSWORD:?MAIL_PASSWORD env var is required}"

# The mail server's own name; k8s/do sets it (mail-sasha.…).
: "${MAIL_HOST:=mail.${MAIL_DOMAIN}}"
export MAIL_DOMAIN MAIL_HOST

# TLS files: certbot's by default (compose), cert-manager's Secret in Kubernetes.
: "${MAIL_TLS_CERT:=/etc/letsencrypt/live/${MAIL_DOMAIN}/fullchain.pem}"
: "${MAIL_TLS_KEY:=/etc/letsencrypt/live/${MAIL_DOMAIN}/privkey.pem}"
export MAIL_TLS_CERT MAIL_TLS_KEY

# --- Сертификаты ---
# main.cf/dovecot.conf ссылаются на /etc/letsencrypt/live/$MAIL_DOMAIN/*.
# При самом первом запуске (до того как certbot вообще успел отработать)
# этих файлов ещё не существует — postfix/dovecot просто не стартанут.
# Кладём временный self-signed сертификат, чтобы сервисы поднялись; после
# первого успешного certbot-релиза (см. сервис certbot в docker-compose)
# реальный сертификат окажется по тому же пути и его подхватят при рестарте.
CERT_DIR="/etc/letsencrypt/live/${MAIL_DOMAIN}"
# if [ ! -f "${CERT_DIR}/fullchain.pem" ]; then
#     echo "No Let's Encrypt cert yet for ${MAIL_DOMAIN} — generating a temporary self-signed one."
#     mkdir -p "${CERT_DIR}"
#     openssl req -x509 -nodes -newkey rsa:2048 -days 1 \
#         -subj "/CN=${MAIL_DOMAIN}" \
#         -keyout "${CERT_DIR}/privkey.pem" \
#         -out "${CERT_DIR}/fullchain.pem"
# fi

# --- Подстановка домена в конфиги ---
envsubst '${MAIL_DOMAIN} ${MAIL_HOST} ${MAIL_TLS_CERT} ${MAIL_TLS_KEY}' < /etc/postfix/main.cf.template > /etc/postfix/main.cf
envsubst '${MAIL_DOMAIN} ${MAIL_TLS_CERT} ${MAIL_TLS_KEY}' < /etc/dovecot/dovecot.conf.template > /etc/dovecot/dovecot.conf

# --- Почтовый пользователь (dovecot passwd-file) ---
mkdir -p "/var/mail/vhosts/${MAIL_DOMAIN}/${MAIL_USERNAME}"
if [ ! -f /etc/dovecot/users ]; then
    HASH=$(doveadm pw -s SHA512-CRYPT -p "${MAIL_PASSWORD}")
    echo "${MAIL_USERNAME}@${MAIL_DOMAIN}:${HASH}::::::" > /etc/dovecot/users
fi
chown dovecot:dovecot /etc/dovecot/users
chmod 600 /etc/dovecot/users

# --- Incoming mail ---
# Postfix's list of the mail server's own mailbox, and the lists of the
# projects' mailboxes (luna-mail-api rewrites them; they are made empty here
# so that Postfix and Dovecot start before there is any).
echo "${MAIL_USERNAME}@${MAIL_DOMAIN} OK" > /etc/postfix/luna-people
mkdir -p /var/mail/vhosts/.luna
[ -f /var/mail/vhosts/.luna/mailboxes ] || : > /var/mail/vhosts/.luna/mailboxes
[ -f /var/mail/vhosts/.luna/postfix-mailboxes ] || : > /var/mail/vhosts/.luna/postfix-mailboxes
# The letters are the virtual mail user's (dovecot.conf: mail_uid).
chown -R vmail:vmail /var/mail/vhosts

# --- DKIM ---
# The key letters of this domain are signed with (rspamd/local.d/dkim_signing.conf):
# made once, kept on the mail volume. Its public half is a DNS record the
# owner of the domain publishes; it is said here on every start.
DKIM_DIR=/var/mail/vhosts/.luna/dkim
DKIM_KEY="${DKIM_DIR}/${MAIL_DOMAIN}.luna.key"
mkdir -p "${DKIM_DIR}"
if [ ! -s "${DKIM_KEY}" ]; then
    rspamadm dkim_keygen -s luna -b 2048 -d "${MAIL_DOMAIN}" -k "${DKIM_KEY}" > "${DKIM_DIR}/${MAIL_DOMAIN}.luna.txt"
fi
chown -R _rspamd:_rspamd "${DKIM_DIR}"
chmod 750 "${DKIM_DIR}"
chmod 640 "${DKIM_KEY}"
chmod 644 "${DKIM_DIR}/${MAIL_DOMAIN}.luna.txt"
echo "DKIM: publish this TXT record for luna._domainkey.${MAIL_DOMAIN} (also: the mail API's GET /internal/v1/dns):"
cat "${DKIM_DIR}/${MAIL_DOMAIN}.luna.txt"

# rspamd keeps its pid and sockets here (no systemd in the container to make it).
mkdir -p /run/rspamd
chown _rspamd:_rspamd /run/rspamd

# --- Postfix требует свою chroot-структуру и владельцев на первом старте ---
postfix set-permissions 2>/dev/null || true
mkdir -p /var/spool/postfix/private
newaliases || true

exec "$@"
