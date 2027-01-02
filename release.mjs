#!/usr/bin/env node
/**
 * A release of everything, in the order it has to go: git, npm, JSR, the
 * images, the cluster, the registry. Each step is a few commands; the first
 * one that fails stops the run, and the run can go on from that step.
 *
 *   node release.mjs                      the steps and what each would run
 *   node release.mjs all                  every step, in order
 *   node release.mjs all --from images    from a step to the end
 *   node release.mjs git npm              only these, in the order below
 *   node release.mjs all --skip jsr,hub   all but these
 *   node release.mjs all --dry            show the commands, run nothing
 *
 * Steps: check build git npm jsr images hub deploy registry smoke
 *
 * What is read, so nothing here has to be edited for the next release:
 *   k8s/do/kustomization.yaml   the DigitalOcean registry and every image's tag
 *   k8s/do/settings.env         DASHBOARD_HOST, AUTH_HOST for the smoke check
 *   ../luna-studio/package.json, ../gtr-registry/k8s/do/kustomization.yaml   their versions
 *   docker/hub/NAMESPACE (or --hub <namespace>, DOCKERHUB_NAMESPACE)   Docker Hub's namespace
 *   DOCKERHUB_TOKEN                                 with it the repositories' pages are updated too
 *
 * Before: docker is running, `docker login`, `doctl auth init`, `npm login`,
 * kubectl points at the DigitalOcean cluster (the check step looks at all of
 * it). The neighbours are ../luna-studio, ../blueprintsjs-mono, ../gtr-registry
 * (another folder for them: LUNA_NEIGHBOURS).
 * The mail records of the domain are a step of their own, with addresses
 * only the cluster knows: k8s/do/dns-mail.mjs.
 *
 * No dependencies, Node 18+. Windows (cmd/PowerShell) and bash.
 */
import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = dirname(fileURLToPath(import.meta.url));
const WIN = process.platform === 'win32';
const args = process.argv.slice(2);
const flag = (n) => args.includes('--' + n);
const value = (n) => { const i = args.indexOf('--' + n); return i >= 0 ? args[i + 1] : undefined; };
const DRY = flag('dry');
const withValue = new Set(['from', 'skip', 'hub']);
const names = args.filter((a, i) => !a.startsWith('--') && !(i > 0 && args[i - 1].startsWith('--') && withValue.has(args[i - 1].slice(2))));
const die = (m) => { console.error('release: ' + m); process.exit(1); };

// The neighbours: the folder this one lies in, or LUNA_NEIGHBOURS.
const near = (name) => join(process.env.LUNA_NEIGHBOURS || join(ROOT, '..'), name);
const read = (p) => (existsSync(p) ? readFileSync(p, 'utf8') : '');
const envFile = (p) => Object.fromEntries(read(p).split(/\r?\n/).map((l) => l.match(/^\s*([A-Z_]+)\s*=\s*(.*?)\s*$/)).filter(Boolean).map((m) => [m[1], m[2]]));

// The images: registry.digitalocean.com/<registry>/luna with tags <service>-<version>.
const kust = read(join(ROOT, 'k8s', 'do', 'kustomization.yaml'));
const registry = (kust.match(/newName:\s*registry\.digitalocean\.com\/([^/\s]+)\/luna\b/) || [])[1];
const images = [...kust.matchAll(/newTag:\s*"?([a-z]+)-(\d[\w.]*)"?/g)].map((m) => ({ service: m[1], version: m[2] })).filter((i) => i.service !== 'postgres');
if (!registry || !images.length) die('k8s/do/kustomization.yaml names no registry or no image tags');
const byVersion = new Map();
for (const i of images) byVersion.set(i.version, [...(byVersion.get(i.version) || []), i.service]);
const settings = envFile(join(ROOT, 'k8s', 'do', 'settings.env'));
const studio = JSON.parse(read(join(near('luna-studio'), 'package.json')) || '{}');
const registryTag = (read(join(near('gtr-registry'), 'k8s', 'do', 'kustomization.yaml')).match(/newTag:\s*"?([\w.]+)"?/) || [])[1];
if (!studio.version) die(`${near('luna-studio')} has no package.json with a version`);
if (!registryTag) die(`${near('gtr-registry')}/k8s/do/kustomization.yaml names no image tag`);
// Docker Hub: --hub, DOCKERHUB_NAMESPACE, or the namespace the repositories' pages are written for.
const hub = value('hub') || process.env.DOCKERHUB_NAMESPACE || read(join(ROOT, 'docker', 'hub', 'NAMESPACE')).trim();
const initdb = join('postgres', 'docker-entrypoint-initdb.d', '10-luna.sh');
const bat = (p) => (WIN ? p.replace(/\//g, '\\') : null);

// A command: [cwd, text] or [cwd, text, {ok: "why a failure is not one"}].
const STEPS = [
  { id: 'check', what: 'the tools are there and signed in; nothing is left uncommitted', run: () => [
    [ROOT, 'node repos.mjs status'],
    [ROOT, 'docker version --format "docker {{.Server.Version}}"'],
    [ROOT, 'doctl account get'],
    [ROOT, 'npm whoami'],
    [ROOT, 'kubectl config current-context', { check: (out) => (/minikube|docker-desktop/i.test(out) ? 'kubectl points at a local cluster, not at DigitalOcean' : '') }],
  ] },
  { id: 'build', what: 'the workspace and every image, locally', run: () => [
    [ROOT, 'gtr install'],
    [ROOT, 'docker compose build'],
  ] },
  { id: 'git', what: 'push: the submodules, this repository, luna-studio (with its tag), blueprintsjs, gtr-registry', run: () => [
    // New submodules have no upstream branch yet (their repositories must exist on GitHub: an empty one is enough);
    // repos.mjs pushes the rest, submodules first. -u: a branch that was never pushed from here gets its upstream.
    [join(ROOT, 'luna-events'), 'git push -u origin HEAD'],
    [join(ROOT, 'luna-vault'), 'git push -u origin HEAD'],
    [ROOT, 'node repos.mjs push'],
    ...(studio.version ? [[near('luna-studio'), `git tag v${studio.version}`, { ok: 'the tag is there already' }]] : []),
    [near('luna-studio'), 'git push -u origin HEAD'],
    [near('luna-studio'), 'git push --tags'],
    [near('blueprintsjs-mono'), 'git push -u origin HEAD'],
    [near('gtr-registry'), 'git push -u origin HEAD'],
  ] },
  { id: 'npm', what: `npm: the @blueprintsjs packages that are new (checks and build first), luna-studio ${studio.version || ''}`, run: () => [
    [near('blueprintsjs-mono'), 'npm run release'],
    [near('luna-studio'), `npm view luna-studio@${studio.version} version`, { skipNextIfOk: 'this version of luna-studio is on npm already' }],
    [near('luna-studio'), 'npm publish'],
  ] },
  { id: 'jsr', what: 'JSR: the @blueprintsjs packages (needs deno)', run: () => [
    [near('blueprintsjs-mono'), 'npm run jsr:publish'],
  ] },
  { id: 'images', what: `the images to DigitalOcean (${registry})`, run: () => [
    [ROOT, 'doctl registry login'],
    ...[...byVersion].map(([version, services]) => [ROOT, WIN ? `${bat('k8s/do/push.bat')} ${registry} ${version} ${services.join(' ')}` : null, { windowsOnly: `k8s/do/push.bat ${registry} ${version} ${services.join(' ')}` }]),
  ] },
  { id: 'hub', what: hub ? `the same images to Docker Hub (${hub}), every service with its version and :latest; the repositories' pages with DOCKERHUB_TOKEN` : 'Docker Hub: passed by (no --hub <namespace>, no DOCKERHUB_NAMESPACE, no docker/hub/NAMESPACE)', run: () => (hub ? [
    ...[...byVersion].map(([version, services]) => [ROOT, `node dockerhub.mjs ${hub} ${version} ${services.join(' ')} --latest`]),
    [ROOT, `node dockerhub.mjs ${hub} 18 postgres`],
    // The descriptions and overviews (docker/hub/*.md) need a personal access token; without it the images are still pushed.
    ...(process.env.DOCKERHUB_TOKEN ? [[ROOT, `node dockerhub.mjs ${hub} --readme`]] : []),
  ] : []) },
  { id: 'deploy', what: 'the cluster: apply, databases of new services, wait until everything is up', run: () => [
    [ROOT, 'kubectl config current-context', { check: (out) => (/minikube|docker-desktop/i.test(out) ? 'kubectl points at a local cluster, not at DigitalOcean' : '') }],
    [ROOT, 'kubectl apply -k k8s/do'],
    [ROOT, 'kubectl -n luna rollout status statefulset/postgres --timeout=300s'],
    // A service that is new on an existing volume gets its database (the script changes nothing that is there).
    [ROOT, WIN ? `powershell -NoProfile -Command "Get-Content ${bat(initdb)} -Raw | kubectl -n luna exec -i postgres-0 -- bash -s"` : `kubectl -n luna exec -i postgres-0 -- bash -s < ${initdb}`],
    [ROOT, 'kubectl -n luna rollout restart deployment/luna-scripts deployment/luna-jobs'],
    [ROOT, 'kubectl -n luna wait --for=condition=Available deployment --all --timeout=600s'],
    [ROOT, 'kubectl -n luna rollout status statefulset/luna-mail --timeout=300s'],
    [ROOT, 'kubectl -n luna get pods'],
  ] },
  { id: 'registry', what: `gtr-registry ${registryTag || ''}: its tests, image and rollout (after luna-pages is up)`, run: () => [
    [near('gtr-registry'), 'go test ./...'],
    [near('gtr-registry'), WIN ? `${bat('k8s/do/deploy.bat')} ${registry} ${registryTag}` : null, { windowsOnly: `k8s/do/deploy.bat ${registry} ${registryTag}` }],
  ] },
  { id: 'smoke', what: 'the deployed Luna answers', run: () => [
    [join(ROOT, 'luna-cli'), `go run . smoke --dashboard https://${settings.DASHBOARD_HOST || '<DASHBOARD_HOST>'} --auth https://${settings.AUTH_HOST || '<AUTH_HOST>'}`],
    [ROOT, `kubectl -n luna get svc luna-nginx luna-mail`],
  ] },
];

const ids = STEPS.map((s) => s.id);
for (const n of [...names.filter((n) => n !== 'all'), value('from'), ...(value('skip') || '').split(',')].filter(Boolean)) if (!ids.includes(n)) die(`no step "${n}" (steps: ${ids.join(' ')})`);
let chosen = names.includes('all') || value('from') ? STEPS : STEPS.filter((s) => names.includes(s.id));
if (value('from')) chosen = chosen.slice(chosen.findIndex((s) => s.id === value('from')));
chosen = chosen.filter((s) => !(value('skip') || '').split(',').includes(s.id));

if (!chosen.length) {
  console.log('steps (node release.mjs all | <step>… | all --from <step> | --dry):\n');
  for (const s of STEPS) {
    console.log(`  ${s.id.padEnd(9)} ${s.what}`);
    for (const [cwd, cmd, o] of s.run()) console.log(`              ${cwd === ROOT ? '' : '[' + relative(ROOT, cwd).replace(/\\/g, '/') + '] '}${cmd || o.windowsOnly + '   (Windows)'}`);
  }
  process.exit(0);
}

const started = Date.now();
for (const s of chosen) {
  console.log(`\n=== ${s.id}: ${s.what}`);
  let skipNext = false;
  for (const [cwd, cmd, o = {}] of s.run()) {
    if (skipNext) { console.log(`  (passed by: ${skipNext})`); skipNext = false; continue; }
    if (!cmd) die(`step ${s.id}: "${o.windowsOnly}" is a Windows script; run it there, then: node release.mjs all --from ${ids[ids.indexOf(s.id) + 1] || s.id}`);
    if (!existsSync(cwd)) die(`step ${s.id}: ${cwd} is not there`);
    console.log(`  $ ${cmd}${cwd === ROOT ? '' : '      [' + cwd + ']'}`);
    if (DRY) continue;
    const capture = !!o.check || !!o.skipNextIfOk;
    const r = spawnSync(cmd, { cwd, shell: true, stdio: capture ? ['inherit', 'pipe', 'inherit'] : 'inherit', encoding: 'utf8' });
    if (o.check && r.stdout) process.stdout.write(r.stdout);
    if (r.error) die(`step ${s.id}: ${r.error.message}`);
    if (o.skipNextIfOk) { if (r.status === 0 && String(r.stdout ?? '').trim() !== '') skipNext = o.skipNextIfOk; continue; }
    if (r.status !== 0) {
      if (o.ok) { console.log(`  (${o.ok})`); continue; }
      die(`step ${s.id} stopped at: ${cmd}\n         when it is put right: node release.mjs all --from ${s.id}`);
    }
    const bad = o.check && o.check(String(r.stdout || ''));
    if (bad) die(`step ${s.id}: ${bad}`);
  }
}
console.log(`\n${DRY ? 'dry run: nothing was done' : 'done'}: ${chosen.map((s) => s.id).join(' ')} (${Math.round((Date.now() - started) / 1000)} s)`);
if (!DRY && chosen.some((s) => s.id === 'deploy')) console.log('the mail records of the domain: node k8s/do/dns-mail.mjs (see its head)');
