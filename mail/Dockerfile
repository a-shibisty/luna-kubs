# luna-mail-api: the API of the projects' mailboxes (api/README.md). The
# standard library only, so the build needs no network.
FROM golang:1.24-bookworm AS api
WORKDIR /src
COPY api/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /luna-mail-api .

FROM debian:bookworm-slim

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
        postfix \
        dovecot-core \
        dovecot-imapd \
        dovecot-lmtpd \
        dovecot-sieve \
        rspamd \
        mailutils \
        supervisor \
        gettext-base \
        ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# The owner of every mailbox's letters (dovecot.conf: mail_uid).
RUN groupadd -g 5000 vmail \
    && useradd -u 5000 -g vmail -d /var/mail/vhosts -s /usr/sbin/nologin vmail

COPY --from=api /luna-mail-api /usr/local/bin/luna-mail-api
COPY postfix/main.cf.template  /etc/postfix/main.cf.template
COPY postfix/master.cf         /etc/postfix/master.cf
COPY dovecot/dovecot.conf.template /etc/dovecot/dovecot.conf.template
# rspamd: the spam filter and the DKIM signer, as Postfix's milter.
COPY rspamd/local.d/ /etc/rspamd/local.d/
COPY rspamd/override.d/ /etc/rspamd/override.d/
# What rspamd marked as spam goes to Junk.
COPY dovecot/sieve/ /etc/dovecot/sieve/
RUN sievec /etc/dovecot/sieve/spam.sieve
COPY supervisord.conf /etc/supervisor/conf.d/mail.conf
COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

# 25 — приём почты (SMTP), 587 — авторизованная отправка (Submission),
# 993 — IMAP/TLS, если захотите читать почту почтовым клиентом.
# 8080 — luna-mail-api, for the stack's own network only: never publish it.
EXPOSE 25 587 993 8080

ENTRYPOINT ["/entrypoint.sh"]
CMD ["/usr/bin/supervisord", "-n", "-c", "/etc/supervisor/supervisord.conf"]
