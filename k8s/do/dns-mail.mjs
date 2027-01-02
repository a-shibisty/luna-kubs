#!/usr/bin/env node
/**
 * The mail records of MAIL_DOMAIN in Cloudflare: A of the mail host, MX,
 * SPF, DKIM and DMARC. Shows what it would do; writes only with --apply.
 *
 *   node k8s/do/dns-mail.mjs --mail-ip <luna-mail's address> --send-ip <node address> [--send-ip …]
 *                            --dkim-file dkim.txt [--dmarc none|quarantine|reject] [--apply]
 *
 *   --mail-ip    kubectl -n luna get svc luna-mail   (EXTERNAL-IP): where letters arrive
 *   --send-ip    kubectl get nodes -o wide           (EXTERNAL-IP of every node): where letters
 *                leave from. Pods send through their node, not through the load balancer, so
 *                SPF has to name the nodes. They change when a node is replaced: run this again.
 *   --dkim-file  the key the mail server signs with, as it prints it:
 *                kubectl -n luna exec luna-mail-0 -- sh -c "cat /var/mail/vhosts/.luna/dkim/*.luna.txt" > dkim.txt
 *
 * Reads MAIL_DOMAIN and MAIL_HOST from settings.env and the token from
 * cloudflare.env (the one cert-manager uses: Zone / DNS / Edit) next to this
 * file. The token is never printed. Only these five records are touched; an
 * MX that points elsewhere is reported and left alone (two mail servers for
 * one domain is a decision, not a default). Records are "DNS only": mail
 * cannot go through Cloudflare's proxy. No dependencies, Node 18+.
 */
import { readFileSync, existsSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const API = process.env.CLOUDFLARE_API || 'https://api.cloudflare.com/client/v4';
const die = (m) => { console.error('dns-mail: ' + m); process.exit(1); };

const env = (file) => {
  const p = join(here, file);
  if (!existsSync(p)) die(`${file} is not next to this script`);
  const out = {};
  for (const line of readFileSync(p, 'utf8').split(/\r?\n/)) {
    const m = line.match(/^\s*([A-Za-z_][\w-]*)\s*=\s*(.*?)\s*$/);
    if (m) out[m[1]] = m[2].replace(/^(['"])(.*)\1$/, '$2');
  }
  return out;
};
const args = process.argv.slice(2);
const all = (name) => args.flatMap((a, i) => (a === `--${name}` && args[i + 1] ? [args[i + 1]] : []));
const one = (name) => all(name).pop();
const APPLY = args.includes('--apply');
const ipv4 = (s) => /^(\d{1,3})(\.\d{1,3}){3}$/.test(s) && s.split('.').every((n) => +n < 256);

const settings = env('settings.env');
const DOMAIN = (settings.MAIL_DOMAIN || '').toLowerCase(), HOST = (settings.MAIL_HOST || '').toLowerCase();
if (!DOMAIN || !HOST) die('MAIL_DOMAIN and MAIL_HOST must be set in settings.env');
const token = env('cloudflare.env')['api-token'];
if (!token) die('api-token is empty in cloudflare.env');
const mailIP = one('mail-ip'), sendIPs = all('send-ip'), dkimFile = one('dkim-file'), dmarc = one('dmarc') || 'none';
for (const ip of [mailIP, ...sendIPs].filter(Boolean)) if (!ipv4(ip)) die(`"${ip}" is not an IPv4 address`);
if (!['none', 'quarantine', 'reject'].includes(dmarc)) die('--dmarc is none, quarantine or reject');

// rspamd prints: luna._domainkey IN TXT ( "v=DKIM1; k=rsa; " "p=MIIB…" "…" ) ;
let dkim = null;
if (dkimFile) {
  const text = readFileSync(dkimFile, 'utf8');
  const selector = (text.match(/^\s*([\w-]+)\._domainkey/m) || [])[1];
  const value = [...text.matchAll(/"([^"]*)"/g)].map((m) => m[1]).join('');
  if (!selector || !/^v=DKIM1;/.test(value) || !/p=[A-Za-z0-9+/=]{200,}/.test(value)) die(`${dkimFile} does not look like the mail server's DKIM record`);
  dkim = { name: `${selector}._domainkey.${DOMAIN}`, value };
}

async function cf(method, path, body) {
  const r = await fetch(API + path, { method, headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined });
  const j = await r.json().catch(() => ({}));
  if (!r.ok || j.success === false) die(`Cloudflare ${method} ${path.replace(/\?.*/, '')}: ${r.status} ${(j.errors || []).map((e) => e.message).join('; ')}`);
  return j.result;
}
// The zone is the domain or one of its parents (mail.example.com lives in example.com).
let zone = null;
for (let labels = DOMAIN.split('.'); labels.length >= 2 && !zone; labels = labels.slice(1)) {
  zone = (await cf('GET', `/zones?name=${encodeURIComponent(labels.join('.'))}`))[0] || null;
}
if (!zone) die(`the token sees no Cloudflare zone for ${DOMAIN}`);
const records = (type, name) => cf('GET', `/zones/${zone.id}/dns_records?type=${type}&name=${encodeURIComponent(name)}&per_page=100`);
const plain = (s) => String(s).replace(/"\s*"/g, '').replace(/^"|"$/g, '');

const plan = [];
// want: one record of this type and name (among those `mine` picks) with this content.
async function want(type, name, content, { mine = () => true, extra = {}, note } = {}) {
  const found = (await records(type, name)).filter((r) => mine(plain(r.content)));
  const body = { type, name, content, ttl: 1, ...(type === 'A' ? { proxied: false } : {}), ...extra };
  const same = (r) => plain(r.content).toLowerCase() === content.toLowerCase() && (type !== 'A' || r.proxied === false) && (extra.priority === undefined || r.priority === extra.priority);
  if (found.some(same)) plan.push({ what: 'ok', type, name, content, note });
  else if (found.length) plan.push({ what: 'change', type, name, content, note, from: plain(found[0].content), run: () => cf('PUT', `/zones/${zone.id}/dns_records/${found[0].id}`, body) });
  else plan.push({ what: 'add', type, name, content, note, run: () => cf('POST', `/zones/${zone.id}/dns_records`, body) });
  for (const r of found.slice(1)) plan.push({ what: 'extra', type, name, content: plain(r.content), note: 'a second record of this kind: remove it by hand' });
}

if (mailIP) await want('A', HOST, mailIP);
else plan.push({ what: 'skip', type: 'A', name: HOST, content: '', note: 'no --mail-ip' });
// MX: ours is added; others are only shown.
const mx = await records('MX', DOMAIN);
const others = mx.filter((r) => r.content.toLowerCase().replace(/\.$/, '') !== HOST);
if (mx.length === others.length) plan.push({ what: 'add', type: 'MX', name: DOMAIN, content: `10 ${HOST}`, run: () => cf('POST', `/zones/${zone.id}/dns_records`, { type: 'MX', name: DOMAIN, content: HOST, priority: 10, ttl: 1 }) });
else plan.push({ what: 'ok', type: 'MX', name: DOMAIN, content: HOST });
for (const r of others) plan.push({ what: 'extra', type: 'MX', name: DOMAIN, content: `${r.priority} ${r.content}`, note: 'another mail server receives for this domain too: letters go to the lowest number first; remove it by hand if Luna is the only one' });
if (sendIPs.length) await want('TXT', DOMAIN, `v=spf1 mx ${sendIPs.map((ip) => 'ip4:' + ip).join(' ')} ~all`, { mine: (c) => /^v=spf1\b/i.test(c) });
else plan.push({ what: 'skip', type: 'TXT', name: DOMAIN, content: 'SPF', note: 'no --send-ip' });
if (dkim) await want('TXT', dkim.name, dkim.value, { mine: (c) => /^v=DKIM1\b/i.test(c) });
else plan.push({ what: 'skip', type: 'TXT', name: `luna._domainkey.${DOMAIN}`, content: 'DKIM', note: 'no --dkim-file' });
await want('TXT', `_dmarc.${DOMAIN}`, `v=DMARC1; p=${dmarc}; rua=mailto:postmaster@${DOMAIN}; adkim=s; aspf=r`, { mine: (c) => /^v=DMARC1\b/i.test(c) });

console.log(`zone ${zone.name}${APPLY ? '' : '  (a dry run: --apply writes)'}`);
const short = (s) => (s.length > 90 ? s.slice(0, 60) + '…' + s.slice(-20) : s);
for (const p of plan) {
  console.log(`  ${p.what.padEnd(6)} ${p.type.padEnd(3)} ${p.name}  ${short(p.content)}${p.from ? `   (now: ${short(p.from)})` : ''}${p.note ? `   — ${p.note}` : ''}`);
  if (APPLY && p.run) await p.run();
}
const todo = plan.filter((p) => p.run).length;
console.log(APPLY ? `${todo} record(s) written` : `${todo} record(s) to write`);
