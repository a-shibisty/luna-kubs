#!/usr/bin/env bash
# Синхронизирует форки a-shibisty/* с оригиналами shibisty/*, включая микросервисы
# (сабмодули luna-kubs). Ничего не перезаписывает принудительно (без --force).
#
# luna-studio, luna-admin и микросервисы: только fast-forward; форк со своими коммитами пропускается.
# luna-kubs: идёт своей веткой, изменения оригинала в него не вливаются.
#
# Лежит в luna-kubs; luna-studio и luna-admin берёт рядом с ним (../), а если их нет, клонирует туда.
set -uo pipefail

FORK_OWNER=a-shibisty
UPSTREAM_OWNER=shibisty
REPOS=(luna-studio luna-admin)
STACK=luna-kubs

HERE="$(dirname "$(readlink -f "$0")")"
ROOT="$(dirname "$HERE")"
STACK_DIR="$(basename "$HERE")"
cd "$ROOT" || exit 1
export GIT_TERMINAL_PROMPT=0
TMP=$(mktemp -d) || exit 1

# При запуске от root git не доверяет папкам другого владельца.
# Разрешаем только эти папки и только на время работы скрипта.
n=0
for r in "${REPOS[@]}" "$STACK_DIR"; do
  export "GIT_CONFIG_KEY_$n=safe.directory" "GIT_CONFIG_VALUE_$n=$ROOT/$r"
  n=$((n + 1))
done
export GIT_CONFIG_COUNT=$n

finish() {
  rm -rf "$TMP"
  # После запуска через sudo вернуть файлы владельцу папки
  if [ "$(id -u)" = 0 ]; then
    for r in "${REPOS[@]}" "$STACK_DIR"; do [ -d "$r/.git" ] && chown -R "$(stat -c %u:%g "$ROOT")" "$r"; done
  fi
}
trap finish EXIT

fork_url() { echo "https://github.com/$FORK_OWNER/$1.git"; }
orig_url() { echo "https://github.com/$UPSTREAM_OWNER/$1.git"; }

# Клонирует при необходимости, получает обе стороны; основная ветка -> $branch
prepare() {
  local r=$1 name=${2:-$1}
  if [ ! -e "$r" ]; then
    git clone "$(fork_url "$name")" "$r" || { echo "не удалось склонировать"; return 1; }
  fi
  [ -d "$r/.git" ] || { echo "папка $r занята, это не git-репозиторий"; return 1; }
  git -C "$r" remote get-url upstream >/dev/null 2>&1 || git -C "$r" remote add upstream "$(orig_url "$name")" || return 1
  git -C "$r" fetch -q origin || { echo "нет доступа к форку"; return 1; }
  git -C "$r" fetch -q upstream || { echo "нет доступа к оригиналу"; return 1; }
  branch=$(git -C "$r" ls-remote --symref upstream HEAD | sed -n 's|^ref: refs/heads/\(.*\)[[:space:]]HEAD$|\1|p')
  [ -n "$branch" ] || { echo "не удалось определить основную ветку"; return 1; }
}

# Отправляет оригинал в форк, только fast-forward. $1 - git-папка с origin и upstream
push_ff() {
  local d=$1
  if ! git -C "$d" merge-base --is-ancestor "origin/$branch" "upstream/$branch"; then
    echo "в форке есть свои коммиты, пропускаю:"
    git -C "$d" log --oneline "upstream/$branch..origin/$branch"
    return 1
  fi
  git -C "$d" push origin "refs/remotes/upstream/$branch:refs/heads/$branch" \
    || { echo "не удалось отправить в форк: проверьте вход в GitHub"; return 1; }
}

sync_repo() {
  local r=$1 branch
  prepare "$r" || return 1
  push_ff "$r" || return 1
  if [ "$(git -C "$r" symbolic-ref --short -q HEAD)" = "$branch" ]; then
    git -C "$r" merge --ff-only "upstream/$branch" || { echo "локальная копия не обновлена"; return 1; }
  else
    echo "открыта другая ветка, локальную копию не трогаю"
  fi
}

# Форк микросервиса
sync_service() {
  local n=$1 branch
  git init -q --bare "$TMP/$n" && git -C "$TMP/$n" remote add origin "$(fork_url "$n")" \
    && git -C "$TMP/$n" remote add upstream "$(orig_url "$n")" || return 1
  git -C "$TMP/$n" fetch -q origin || { echo "нет форка $FORK_OWNER/$n или нет доступа"; return 1; }
  git -C "$TMP/$n" fetch -q upstream || { echo "нет доступа к оригиналу $n"; return 1; }
  branch=$(git -C "$TMP/$n" ls-remote --symref upstream HEAD | sed -n 's|^ref: refs/heads/\(.*\)[[:space:]]HEAD$|\1|p')
  [ -n "$branch" ] || { echo "не удалось определить основную ветку"; return 1; }
  push_ff "$TMP/$n"
}

# luna-kubs развивается отдельно: оригинал в него не вливается, обновляются только
# форки микросервисов и локальная копия.
sync_stack() {
  local branch path url bad=0
  prepare "$STACK_DIR" "$STACK" || return 1
  if [ "$(git -C "$STACK_DIR" symbolic-ref --short -q HEAD)" = "$branch" ]; then
    git -C "$STACK_DIR" merge --ff-only "origin/$branch" || { echo "локальная копия не обновлена"; bad=1; }
  else
    echo "открыта другая ветка, локальную копию не трогаю"
  fi
  while read -r _ path; do
    url=$(git config -f "$STACK_DIR/.gitmodules" "submodule.$path.url")
    echo "-- $path"
    sync_service "$(basename "$url" .git)" </dev/null || bad=1
  done < <(git config -f "$STACK_DIR/.gitmodules" --get-regexp '^submodule\..*\.path$')
  return $bad
}

# В скобках, чтобы bash прочитал всё заранее: файл может обновиться во время работы.
{
failed=()
for r in "${REPOS[@]}"; do
  echo "== $r"
  if sync_repo "$r"; then echo "OK: $r"; else failed+=("$r"); fi
done
echo "== $STACK"
if sync_stack; then echo "OK: $STACK"; else failed+=("$STACK"); fi

echo
if [ ${#failed[@]} -gt 0 ]; then echo "Не синхронизированы: ${failed[*]}"; exit 1; fi
echo "Все форки синхронизированы."
exit 0
}
