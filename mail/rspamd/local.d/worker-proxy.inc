# Postfix talks to rspamd here as a milter (main.cf: smtpd_milters); the
# proxy scans the letters itself.
milter = yes;
bind_socket = "127.0.0.1:11332";
timeout = 120s;
upstream "local" {
  default = yes;
  self_scan = yes;
}
