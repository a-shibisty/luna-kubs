# Runs before a letter is put into a mailbox (dovecot.conf: sieve_before).
# What rspamd marked as spam goes to Junk — "Spam" in the dashboard's
# Messages. Letters there start no scripts ("A letter came" is about Inbox).
require ["fileinto"];
if header :contains "X-Spam" "Yes" {
    fileinto "Junk";
    stop;
}
