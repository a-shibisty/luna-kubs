#!/usr/bin/env bash
# Отправляет все форки a-shibisty/luna-* одним запуском: сначала микросервисы,
# потом luna-kubs со ссылками на их новые коммиты, luna-studio и luna-admin.
#
#   push-all.sh                 отправить то, что уже закоммичено
#   push-all.sh -m "сообщение"  сначала закоммитить все изменения, потом отправить
#   push-all.sh -n              только показать, что было бы сделано
#   push-all.sh -w              взять и рабочие копии из ../fork-work (по умолчанию не трогаются)
#
# Лежит в luna-kubs. Копии ищутся в его сабмодулях и рядом с ним (../luna-*).
# Отправка идёт только в a-shibisty, без --force; в оригиналы shibisty ничего не уходит.
set -uo pipefail

FORK_OWNER=a-shibisty
UPSTREAM_OWNER=shibisty
STACK=luna-kubs
SERVICES=(luna-auth luna-cli luna-dashboard luna-events luna-files luna-forms luna-jobs luna-keys luna-pages luna-sandbox luna-scripts luna-vault)
APPS=(luna-studio luna-admin)

usage() { sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; }
MSG='' DRY=0 WORK=0
while getopts 'm:nwh' o; do
  case $o in
    m) MSG=$OPTARG; [ -n "$MSG" ] || { echo "пустое сообщение коммита"; exit 2; } ;;
    n) DRY=1 ;;
    w) WORK=1 ;;
    h) usage; exit 0 ;;
    *) usage; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
[ $# = 0 ] || { usage; exit 2; }

HERE="$(dirname "$(readlink -f "$0")")"
ROOT="$(dirname "$HERE")"
STACK_DIR="$(basename "$HERE")"
cd "$ROOT" || exit 1
export GIT_TERMINAL_PROMPT=0
TMP=$(mktemp -d) || exit 1

# Все локальные копии репозитория $1
copies() {
  local d here=$1
  [ "$1" = "$STACK" ] && here=$STACK_DIR
  for d in "$here" "$STACK_DIR/$1"; do [ -e "$d/.git" ] && echo "$d"; done
  [ "$WORK" = 1 ] || return 0
  for d in "fork-work/$1" "fork-work/$STACK/$1"; do [ -e "$d/.git" ] && echo "$d"; done
}

# При запуске от root git не доверяет папкам другого владельца: разрешаем только эти копии
# и только на время работы скрипта.
n=0
ALL=()
for r in "${SERVICES[@]}" "${APPS[@]}" "$STACK"; do
  while read -r d; do
    ALL+=("$d")
    export "GIT_CONFIG_KEY_$n=safe.directory" "GIT_CONFIG_VALUE_$n=$ROOT/$d"
    n=$((n + 1))
  done < <(copies "$r")
done
export GIT_CONFIG_COUNT=$n

finish() {
  rm -rf "$TMP"
  # После запуска через sudo вернуть файлы владельцу папки
  if [ "$(id -u)" = 0 ]; then
    for d in "${ALL[@]}"; do chown -R "$(stat -c %u:%g "$ROOT")" "$d"; done
  fi
}
trap finish EXIT

fork_url() { echo "https://github.com/$FORK_OWNER/$1.git"; }
orig_url() { echo "https://github.com/$UPSTREAM_OWNER/$1.git"; }

identity() { # аргументы git с именем автора, если оно не настроено в копии $1
  git -C "$1" config user.email >/dev/null 2>&1 \
    || printf '%s\n' -c user.name=RootOne1337 -c user.email=98689681+RootOne1337@users.noreply.github.com
}

# Изменённые файлы копии $1, кроме тех, где отличаются только переносы строк
changed() {
  local st f
  git -C "$1" status --porcelain -z --no-renames --ignore-submodules=all 2>/dev/null | while IFS= read -r -d '' line; do
    st=${line:0:2} f=${line:3}
    if [[ $st == *M* && $st != *[AD?U]* ]] \
      && [ -z "$(git -C "$1" diff HEAD --ignore-cr-at-eol -- ":(top,literal)$f" 2>/dev/null)" ]; then continue; fi
    printf '%s\n' "$f"
  done
}

commit_changes() { # $1 копия
  local d=$1 id f files
  files=$(changed "$d")
  [ -n "$files" ] || return 0
  if [ -z "$MSG" ]; then
    echo "  не закоммичено, не отправляю ($d):"; sed 's/^/    /' <<<"$files" | head -20
    return 0
  fi
  echo "  коммит в $d:"; sed 's/^/    /' <<<"$files"
  [ "$DRY" = 1 ] && return 0
  mapfile -t id < <(identity "$d")
  while IFS= read -r f; do git -C "$d" add -A -- ":(top,literal)$f" || return 1; done <<<"$files"
  git -C "$d" "${id[@]}" commit -q -m "$MSG" || return 1
}

# Ветка по умолчанию форка $1 -> $branch
fork_branch() {
  branch=$(git ls-remote --symref "$(fork_url "$1")" HEAD | sed -n 's|^ref: refs/heads/\(.*\)[[:space:]]HEAD$|\1|p')
  [ -n "$branch" ] || { echo "  нет форка $FORK_OWNER/$1 или нет доступа"; return 1; }
}

# В форках микросервисов должны быть все коммиты, на которые ссылается коммит $2 копии $1
pins_ok() {
  local d=$1 sha pin path bad=0
  sha=$(git -C "$d" rev-parse "$2") || return 1
  while read -r _ _ pin path; do
    [ -d "$TMP/$path" ] || { echo "  сабмодуль $path не проверен"; bad=1; continue; }
    [ -n "$(git -C "$TMP/$path" for-each-ref --contains "$pin" refs/fork 2>/dev/null)" ] \
      || { echo "  в форке $path нет коммита ${pin:0:9}, на который ссылается $STACK"; bad=1; }
  done < <(git -C "$d" ls-tree -r "$sha" | awk '$2=="commit"')
  return $bad
}

# Отправляет все копии репозитория $1
push_repo() {
  local r=$1 branch d head cur tip bad=0 found=0
  fork_branch "$r" || return 1
  while read -r d; do
    found=1
    cur=$(git -C "$d" symbolic-ref --short -q HEAD)
    if [ -n "$cur" ] && [ "$cur" != "$branch" ]; then
      echo "  $d: открыта ветка $cur, а не $branch, пропускаю"; bad=1; continue
    fi
    commit_changes "$d" || { echo "  $d: не удалось закоммитить"; bad=1; continue; }
    git -C "$d" fetch -q "$(fork_url "$r")" "refs/heads/$branch" || { echo "  $d: не удалось получить форк"; bad=1; continue; }
    tip=$(git -C "$d" rev-parse FETCH_HEAD) head=$(git -C "$d" rev-parse HEAD)
    if git -C "$d" merge-base --is-ancestor "$head" "$tip"; then echo "  $d: отправлять нечего"; continue; fi
    if ! git -C "$d" merge-base --is-ancestor "$tip" "$head"; then
      echo "  $d: в форке есть коммиты, которых нет в этой копии. Сначала: git -C $ROOT/$d pull --rebase $(fork_url "$r") $branch"
      bad=1; continue
    fi
    if [ "$r" = "$STACK" ] && ! pins_ok "$d" HEAD; then echo "  $d: не отправляю"; bad=1; continue; fi
    echo "  $d: новые коммиты"; git -C "$d" log --format='    %h %s' "$tip..$head"
    [ "$DRY" = 1 ] && continue
    git -C "$d" push -q "$(fork_url "$r")" "$head:refs/heads/$branch" \
      || { echo "  $d: не удалось отправить, проверьте вход в GitHub"; bad=1; }
  done < <(copies "$r")
  [ "$found" = 1 ] || echo "  локальной копии нет"
  return $bad
}

# Состояние форка и оригинала микросервиса $1 во временную папку
fetch_service() {
  local branch
  git init -q --bare "$TMP/$1" && fork_branch "$1" || { rm -rf "${TMP:?}/$1"; return 1; }
  git -C "$TMP/$1" fetch -q "$(fork_url "$1")" "+refs/heads/*:refs/fork/*" \
    && git -C "$TMP/$1" update-ref refs/tip "refs/fork/$branch" \
    && git -C "$TMP/$1" fetch -q "$(orig_url "$1")" "+refs/heads/*:refs/orig/*" \
    || { echo "  не удалось проверить $1"; rm -rf "${TMP:?}/$1"; return 1; }
}

# Записывает в luna-kubs новые коммиты микросервисов. Только те, где в форке есть
# собственные коммиты: остальные версии подобраны автором оригинала.
update_links() {
  local branch t="$TMP/stack" base tree new s pin tip d id moved=()
  fork_branch "$STACK" || return 1
  git init -q --bare "$t" && git -C "$t" fetch -q "$(fork_url "$STACK")" "refs/heads/$branch" || return 1
  base=$(git -C "$t" rev-parse FETCH_HEAD) && git -C "$t" read-tree "$base" || return 1
  for s in "${SERVICES[@]}"; do
    [ -d "$TMP/$s" ] || continue
    pin=$(git -C "$t" rev-parse -q --verify "$base:$s") || continue
    tip=$(git -C "$TMP/$s" rev-parse refs/tip)
    [ "$pin" != "$tip" ] || continue
    git -C "$TMP/$s" merge-base --is-ancestor "$pin" "$tip" 2>/dev/null || continue
    [ -z "$(git -C "$TMP/$s" for-each-ref --contains "$tip" refs/orig)" ] || continue
    git -C "$t" update-index --cacheinfo "160000,$tip,$s" || return 1
    moved+=("$s")
  done
  if [ ${#moved[@]} -gt 0 ]; then
    echo "  новые ссылки на сабмодули: ${moved[*]}"
    [ "$DRY" = 1 ] && return 0
    mapfile -t id < <(identity "$(copies "$STACK" | head -1)")
    tree=$(git -C "$t" write-tree) \
      && new=$(git -C "$t" "${id[@]}" commit-tree "$tree" -p "$base" -m "Update submodules: ${moved[*]}") \
      && git -C "$t" push -q "$(fork_url "$STACK")" "$new:refs/heads/$branch" \
      || { echo "  не удалось отправить ссылки"; return 1; }
  fi
  [ "$DRY" = 1 ] && return 0
  # Подтянуть локальные копии luna-kubs, если это простая перемотка вперёд
  while read -r d; do
    [ "$(git -C "$d" symbolic-ref --short -q HEAD)" = "$branch" ] || continue
    git -C "$d" fetch -q "$(fork_url "$STACK")" "refs/heads/$branch" \
      && git -C "$d" merge -q --ff-only FETCH_HEAD >/dev/null 2>&1 || echo "  $d: копия не обновлена, сделайте git pull сами"
  done < <(copies "$STACK")
}

# В скобках, чтобы bash прочитал всё заранее: файл может обновиться во время работы.
{
failed=()
for r in "${SERVICES[@]}"; do
  echo "== $r"
  push_repo "$r" || failed+=("$r")
  fetch_service "$r" >/dev/null || failed+=("$r")
done
echo "== $STACK"
if push_repo "$STACK"; then update_links || failed+=("$STACK"); else failed+=("$STACK"); fi
for r in "${APPS[@]}"; do
  echo "== $r"
  push_repo "$r" || failed+=("$r")
done

echo
if [ ${#failed[@]} -gt 0 ]; then echo "Есть проблемы: $(printf '%s\n' "${failed[@]}" | sort -u | xargs)"; exit 1; fi
if [ "$DRY" = 1 ]; then echo "Проверка закончена, ничего не отправлено."; else echo "Всё отправлено."; fi
exit 0
}
