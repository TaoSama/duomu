#!/bin/sh
# Duomu CLI installer — https://duomu.taoai.site
#
#   安装 duomu 命令：
#     curl -fsSL https://duomu.taoai.site/install.sh | sh
#
#   把这台电脑加入 hub，并作为后台服务常驻（macOS: launchd，Linux: systemd --user）：
#     curl -fsSL https://duomu.taoai.site/install.sh | sh -s -- node --hub http://<hub>:7788 --code <配对码>
#
#   让这台电脑做 hub，并作为后台服务常驻：
#     curl -fsSL https://duomu.taoai.site/install.sh | sh -s -- hub [--url http://<本机内网 IP>:7788]
#
#   从源码安装（需要 Go 1.25+）：在仓库里运行这个脚本，会用本地源码编译，不下载：
#     git clone https://github.com/TaoSama/duomu.git ~/duomu && cd ~/duomu
#     sh docs/install.sh [hub | node …]
#
# 环境变量：DUOMU_BIN_DIR（默认 ~/.local/bin）、DUOMU_BINARY（直接安装这个现成的文件）、
# DUOMU_VERSION（下载时的版本，默认 latest）、DUOMU_NO_HERDR（设为 1 跳过 herdr 检查、安装、启动和集成）、
# DUOMU_NO_INTEGRATION（设为 1 跳过自动装 herdr 的 agent 集成）、
# DUOMU_NO_OPEN（设为 1 不在 macOS 桌面自动打开浏览器）。（兼容旧 COLLIE_* 变量名）
set -eu

REPO=TaoSama/duomu
VERSION=${DUOMU_VERSION:-${COLLIE_VERSION:-latest}}
BIN_DIR=${DUOMU_BIN_DIR:-${COLLIE_BIN_DIR:-$HOME/.local/bin}}
BINARY_OVERRIDE=${DUOMU_BINARY:-${COLLIE_BINARY:-}}
NO_HERDR=${DUOMU_NO_HERDR:-${COLLIE_NO_HERDR:-}}
NO_INTEGRATION=${DUOMU_NO_INTEGRATION:-${COLLIE_NO_INTEGRATION:-}}
NO_OPEN=${DUOMU_NO_OPEN:-${COLLIE_NO_OPEN:-}}
DRY_SERVICE=${DUOMU_DRY_SERVICE:-${COLLIE_DRY_SERVICE:-}}
BIN=$BIN_DIR/duomu

say() { printf '%s\n' "$*"; }
step() { printf '\033[1m==>\033[0m %s\n' "$*"; }
die() { printf '\033[31mduomu:\033[0m %s\n' "$*" >&2; exit 1; }

# ------------------------------------------------------------------ platform
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) die "暂时只支持 macOS 和 Linux（这台是 $(uname -s)）" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) die "暂时只支持 amd64 和 arm64（这台是 $(uname -m)）" ;;
esac

fetch() { # fetch <url> <file>
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 2 -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1"
  else
    die "需要 curl 或 wget"
  fi
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1
  else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# ------------------------------------------------------------------ binary
# checkout: the repository this script was run from (sh docs/install.sh),
# if any. Piped from curl, $0 is the shell, so this never matches.
checkout() {
  case "$0" in *install.sh) ;; *) return 1 ;; esac
  d=$(cd "$(dirname "$0")/.." 2>/dev/null && pwd) || return 1
  grep -q '^module github.com/TaoSama/duomu$' "$d/go.mod" 2>/dev/null || return 1
  printf '%s\n' "$d"
}

from_source=""
install_binary() {
  asset=duomu-$os-$arch
  legacy_asset=collie-$os-$arch
  if [ "$VERSION" = latest ]; then
    base=https://github.com/$REPO/releases/latest/download
  else
    base=https://github.com/$REPO/releases/download/$VERSION
  fi
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT

  if [ -n "$BINARY_OVERRIDE" ]; then # a file built elsewhere
    cp "$BINARY_OVERRIDE" "$tmp/$asset"
  elif src=$(checkout); then
    command -v go >/dev/null 2>&1 || die "从源码安装需要 Go 1.25+：https://go.dev/dl/"
    v=$(git -C "$src" describe --tags --always --dirty 2>/dev/null || echo dev)
    step "从源码编译（${src}，${v}）"
    from_source=1
    (cd "$src" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$v" -o "$tmp/$asset" .) || die "编译失败"
  else
    step "下载 ${asset}（${VERSION}）"
    picked=$asset
    if ! fetch "$base/$asset" "$tmp/$asset" 2>/dev/null; then
      picked=$legacy_asset
      fetch "$base/$legacy_asset" "$tmp/$asset" || die "下载失败：$base/$asset"
    fi
    if fetch "$base/checksums.txt" "$tmp/checksums.txt" 2>/dev/null; then
      want=$(grep " $picked\$" "$tmp/checksums.txt" | cut -d' ' -f1)
      [ -n "$want" ] && [ "$want" = "$(sha256 "$tmp/$asset")" ] || die "校验和对不上，没有安装"
    fi
  fi

  mkdir -p "$BIN_DIR"
  chmod 755 "$tmp/$asset"
  # Replace atomically: a running node or hub keeps its old file until restart.
  mv -f "$tmp/$asset" "$BIN.new" && mv -f "$BIN.new" "$BIN"
  step "已安装 $("$BIN" version 2>/dev/null || echo duomu) → $BIN"
  case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *) say "    提示：$BIN_DIR 不在 PATH 里。把这行加到 ~/.zshrc 或 ~/.bashrc：
      export PATH=\"$BIN_DIR:\$PATH\"" ;;
  esac
}

# ------------------------------------------------------------------ services
xml() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }

write_file_0600() { # write_file_0600 <dest> (reads stdin)
  dest=$1; dir=$(dirname "$dest")
  [ ! -L "$dir" ] && [ ! -L "$dest" ] || return 1
  (umask 077 && tmp=$(mktemp "$dir/.duomu.XXXXXX") && { cat > "$tmp" && chmod 0600 "$tmp" && mv -f "$tmp" "$dest" || { rm -f "$tmp"; exit 1; }; })
}

dropin_has_proxy() { # dropin_has_proxy <dropin_dir>
  d=$1
  [ -e "$d/10-proxy.conf" ] || [ -L "$d/10-proxy.conf" ] || [ -e "$d/10-proxy.env" ] || [ -L "$d/10-proxy.env" ] && return 0
  [ -d "$d" ] || return 1
  for conf in "$d"/*.conf; do
    [ -f "$conf" ] || continue
    grep -Ev '^[[:space:]]*#' "$conf" 2>/dev/null | grep -Eq '(^|[[:space:]"'"'"'=])(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy)=' && return 0
    ef_lines=$(grep -E '^[[:space:]]*EnvironmentFile[[:space:]]*=' "$conf" 2>/dev/null || true)
    [ -n "$ef_lines" ] || continue
    printf '%s\n' "$ef_lines" | {
      while IFS= read -r ef; do
        p=$(printf '%s' "$ef" | sed -e 's/^[[:space:]]*EnvironmentFile[[:space:]]*=[[:space:]]*//' -e 's/[[:space:]]*$//' -e 's/^-//' -e 's/^["'"'"']//' -e 's/["'"'"']$//' -e 's/%%/%/g')
        case "$p" in %h/*) p="$HOME/${p#%h/}" ;; esac
        [ -e "$p" ] || continue
        [ ! -r "$p" ] && exit 0
        grep -Ev '^[[:space:]]*#' "$p" 2>/dev/null | grep -Eq '^[[:space:]]*(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy)=' && exit 0
      done
      exit 1
    } && return 0
  done
  return 1
}

needs_linux_headless_ssh() {
  [ "$os" = linux ] && [ -z "${SSH_CONNECTION:-}${SSH_CLIENT:-}" ] || return 1
  [ -z "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] && return 0
  for f in antigravity-oauth-token antigravity-oauth-token-unified auth-tokens.json auth-tokens-v2.json; do
    [ -s "$HOME/.gemini/antigravity-cli/$f" ] && return 0
  done
  return 1
}

# migrate_dropin_conf <src> <dst>: preserve 0600 perms and rewrite COLLIE_*;
# move authenticated proxy Environment= (respecting empty reset & quotes) to 0600 EnvironmentFile.
migrate_dropin_conf() {
  src=$1; dst=$2; env_dst="${dst%.conf}.env"
  rewritten=$(sed -e '/^[[:space:]]*Environment[[:space:]]*=/s/\([^A-Za-z0-9_]\)COLLIE_\([A-Z0-9_][A-Z0-9_]*=\)/\1DUOMU_\2/g' "$src")
  rc=0
  parsed=$(printf '%s\n' "$rewritten" | awk '
    function flush_env(s,   i, n, ch, q, esc, tok, k, v, eq) {
      sub(/^[[:space:]]*Environment[[:space:]]*=[[:space:]]*/, "", s); gsub(/^[ \t]+|[ \t]+$/, "", s)
      if (s == "") { delete vals; delete seen; nkeys = 0; return }
      n = length(s); i = 1
      while (i <= n) {
        while (i <= n && substr(s, i, 1) ~ /[ \t]/) i++
        if (i > n) break
        tok = ""; q = ""; esc = 0
        while (i <= n) {
          ch = substr(s, i, 1); i++
          if (esc) { tok = tok ch; esc = 0; continue }
          if (ch == "\\") { esc = 1; continue }
          if (q != "") { if (ch == q) { q = ""; continue }; tok = tok ch; continue }
          if (ch == "\"" || ch == "\047") { q = ch; continue }
          if (ch ~ /[ \t]/) break
          tok = tok ch
        }
        eq = index(tok, "=")
        if (eq > 1) {
          k = substr(tok, 1, eq - 1); v = substr(tok, eq + 1); sub(/^COLLIE_/, "DUOMU_", k)
          if (k ~ /^(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy)$/ && v ~ /:\/\/[^\/@]+@/) saw_auth = 1
          if (!(k in seen)) { keys[++nkeys] = k; seen[k] = 1 }
          vals[k] = v
        }
      }
    }
    { if (cont) { buf = buf " " $0; if (sub(/\\$/, "", buf)) next; cont = 0; flush_env(buf); buf = ""; next }
      if ($0 ~ /^[[:space:]]*Environment[[:space:]]*=/) { buf = $0; if (sub(/\\$/, "", buf)) { cont = 1; next }; flush_env(buf); buf = "" } }
    END { if (cont) flush_env(buf); if (!saw_auth) exit 3
      for (i = 1; i <= nkeys; i++) { k = keys[i]; v = vals[k]; gsub(/%%/, "%", v); gsub(/\\/, "\\\\", v); gsub(/"/, "\\\"", v); print k "=\"" v "\"" } }
  ') || rc=$?
  if [ "$rc" -eq 3 ]; then printf '%s\n' "$rewritten" | write_file_0600 "$dst"; return; fi
  [ "$rc" -eq 0 ] || return 1
  [ ! -e "$env_dst" ] && [ ! -L "$env_dst" ] || return 0
  env_ref=$(printf '%s' "$env_dst" | sed -e 's/%/%%/g')
  conf_out=$(printf '%s\n' "$rewritten" | awk -v ref="$env_ref" -v has_env="${parsed:+1}" '
    { if (cont) { if ($0 !~ /\\$/) cont = 0; next }
      if ($0 ~ /^[[:space:]]*Environment[[:space:]]*=/) { if (has_env && !emitted) { print "EnvironmentFile=-" ref; emitted = 1 }; if ($0 ~ /\\$/) cont = 1; next }
      print $0 }
  ')
  if [ -n "$parsed" ]; then printf '%s\n' "$parsed" | write_file_0600 "$env_dst" && printf '%s\n' "$conf_out" | write_file_0600 "$dst"
  else printf '%s\n' "$conf_out" | write_file_0600 "$dst"; fi
}

HERDR_HOST=herdr-host
HERDR_HOST_PLIST=$HOME/Library/LaunchAgents/com.duomu.$HERDR_HOST.plist

# service <name> <args…>: run `duomu <args…>` in the background, now and
# after every login (macOS) or boot (Linux, with linger).
service() {
  name=$1; shift
  path=$PATH
  for dir in "$BIN_DIR" /opt/homebrew/bin /usr/local/bin /usr/bin /bin /usr/sbin /sbin; do
    case ":$path:" in
      *":$dir:"*) ;;
      *) path=${path:+$path:}$dir ;;
    esac
  done
  if [ "$os" = darwin ]; then
    label=com.duomu.$name
    plist=$HOME/Library/LaunchAgents/$label.plist
    log=$HOME/Library/Logs/duomu-$name.log
    process_type=Background
    [ "$name" != "$HERDR_HOST" ] || process_type=Interactive # agents run below it: no throttling
    args="    <string>$(xml "$BIN")</string>"
    for a in "$@"; do args="$args
    <string>$(xml "$a")</string>"; done
    unit="<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<plist version=\"1.0\">
<dict>
  <key>Label</key><string>$label</string>
  <key>ProgramArguments</key>
  <array>
$args
  </array>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>$(xml "$path")</string></dict>
  <key>WorkingDirectory</key><string>$(xml "$HOME")</string>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>30</integer>
  <key>ProcessType</key><string>$process_type</string>
  <key>StandardOutPath</key><string>$(xml "$log")</string>
  <key>StandardErrorPath</key><string>$(xml "$log")</string>
</dict>
</plist>"
    if [ -n "$DRY_SERVICE" ]; then say "$unit"; return; fi
    old_plist=$HOME/Library/LaunchAgents/com.collie.$name.plist
    mkdir -p "$(dirname "$plist")"
    # Never unload herdr-host: that would cut the running herdr off from its
    # permission. Load it only when launchd says it isn't there (113). Node and
    # hub work without it.
    if [ "$name" = "$HERDR_HOST" ]; then
      loaded=0
      launchctl print "gui/$(id -u)/$label" >/dev/null 2>&1 || loaded=$?
      case "$loaded" in
        0)
          printf '%s\n' "$unit" > "$plist"
          step "后台服务已在运行，保持不动（launchd: ${label}）"
          return 0 ;;
        113) ;;
        *)
          warn "查不到 $label 的状态（launchctl print 返回 ${loaded}），没有动它；重跑安装脚本可重试"
          return 1 ;;
      esac
      printf '%s\n' "$unit" > "$plist"
      if ! launchctl bootstrap "gui/$(id -u)" "$plist"; then
        rm -f "$plist" # node and hub leave herdr to it while this file exists
        warn "没能启动 ${label}，读「下载」「文稿」仍会逐个弹窗；重跑安装脚本可重试"
        return 1
      fi
      step "已作为后台服务运行（launchd: ${label}）"
      return 0
    fi
    printf '%s\n' "$unit" > "$plist"
    launchctl bootout "gui/$(id -u)/com.collie.$name" 2>/dev/null || true
    launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
    launchctl bootstrap "gui/$(id -u)" "$plist"
    if [ -f "$old_plist" ]; then
      mv -f "$old_plist" "$old_plist.migrated"
    fi
    step "已作为后台服务运行（launchd: ${label}）"
    say "    日志：tail -f $log"
  else
    unitdir=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
    file=$unitdir/duomu-$name.service
    quoted=""
    for a in "$@"; do quoted="$quoted \"$a\""; done
    unit_path=$(printf '%s' "$path" | sed -e 's/[\\"]/\\&/g' -e 's/%/%%/g')
    unit="[Unit]
Description=Duomu $name
After=network-online.target

[Service]
ExecStart=\"$BIN\"$quoted
WorkingDirectory=%h
Environment=\"PATH=$unit_path\"
KillMode=process
Restart=always
RestartSec=5

[Install]
WantedBy=default.target"
    if [ -n "$DRY_SERVICE" ]; then say "$unit"; return; fi
    # Containers (cloud dev machines, sandboxes) often have systemctl but no
    # user bus; fall back to a plain background process there.
    if ! command -v systemctl >/dev/null 2>&1 || ! systemctl --user show-environment >/dev/null 2>&1; then
      old_pidf=$HOME/.collie/$name.pid
      if [ -f "$old_pidf" ] && kill "$(cat "$old_pidf")" 2>/dev/null; then sleep 1; fi
      data_dir=${DUOMU_HOME:-${COLLIE_HOME:-$HOME/.duomu}}
      pidf=$data_dir/$name.pid
      if [ -f "$pidf" ] && kill "$(cat "$pidf")" 2>/dev/null; then sleep 1; fi
      if [ -z "${DUOMU_HOME:-}${COLLIE_HOME:-}" ] && [ -d "$HOME/.collie" ] && [ ! -L "$HOME/.collie" ] && [ ! -e "$HOME/.duomu" ]; then
        mv "$HOME/.collie" "$HOME/.duomu"
      fi
      log=$data_dir/$name.log
      mkdir -p "$data_dir"
      PATH=$path nohup "$BIN" "$@" >>"$log" 2>&1 </dev/null &
      echo $! > "$pidf"
      sleep 2
      kill -0 "$(cat "$pidf")" 2>/dev/null || die "没能启动，看日志：tail -n 30 $log"
      step "已在后台运行（这台机器没有 systemd 用户服务，用的 nohup；pid $(cat "$pidf")）"
      say "    日志：tail -f $log"
      say "    机器重启后不会自动起来，重跑这条安装命令即可"
      return
    fi
    old_file=$unitdir/collie-$name.service
    old_dropin=$unitdir/collie-$name.service.d
    new_dropin=$unitdir/duomu-$name.service.d
    mkdir -p "$unitdir"
    printf '%s\n' "$unit" > "$file"
    if [ -d "$old_dropin" ] && [ ! -L "$new_dropin" ]; then
      mkdir -p "$new_dropin"
      for conf in "$old_dropin"/*.conf; do
        [ -f "$conf" ] && [ ! -L "$conf" ] || continue
        base=$(basename "$conf")
        [ "$base" = "99-duomu-migrate.conf" ] && continue
        dst=$new_dropin/$base
        if [ ! -e "$dst" ] && [ ! -L "$dst" ]; then
          migrate_dropin_conf "$conf" "$dst"
        fi
      done
    fi
    # Persist session proxy settings into a 0600 EnvironmentFile without clobbering existing drop-ins.
    if [ ! -L "$new_dropin" ] && ! dropin_has_proxy "$new_dropin" && [ -n "${HTTP_PROXY:-}${HTTPS_PROXY:-}${ALL_PROXY:-}${http_proxy:-}${https_proxy:-}${all_proxy:-}" ]; then
      proxy_lines=""
      for pvar in HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY http_proxy https_proxy all_proxy no_proxy; do
        eval "pval=\${$pvar:-}"
        case "$pval" in "" | *'
'*) continue ;; esac
        proxy_lines="${proxy_lines}${pvar}=\"$(printf '%s' "$pval" | sed -e 's/[\\"]/\\&/g')\"
"
      done
      proxy_env=$new_dropin/10-proxy.env; proxy_conf=$new_dropin/10-proxy.conf
      if [ -n "$proxy_lines" ] && mkdir -p "$new_dropin" && [ ! -e "$proxy_env" ] && [ ! -L "$proxy_env" ] && [ ! -e "$proxy_conf" ] && [ ! -L "$proxy_conf" ]; then
        printf '%s' "$proxy_lines" | write_file_0600 "$proxy_env" &&
          printf '[Service]\nEnvironmentFile=-%s\n' "$(printf '%s' "$proxy_env" | sed -e 's/%/%%/g')" | write_file_0600 "$proxy_conf"
      fi
    fi
    # Migrate legacy collie-<name>.service safely (force KillMode=process before
    # stopping so running herdr/worker processes in its cgroup are never killed).
    if [ -f "$old_file" ] || [ -L "$unitdir/default.target.wants/collie-$name.service" ]; then
      mkdir -p "$old_dropin"
      printf '[Service]\nKillMode=process\n' > "$old_dropin/99-duomu-migrate.conf"
      systemctl --user daemon-reload
      if [ "$(systemctl --user show "collie-$name" -p KillMode --value 2>/dev/null || true)" != "process" ]; then
        rm -f "$old_dropin/99-duomu-migrate.conf"
        rmdir "$old_dropin" 2>/dev/null || true
        systemctl --user daemon-reload 2>/dev/null || true
        die "无法确认旧服务 collie-$name 已生效 KillMode=process，已中止以免影响运行中的进程"
      fi
      systemctl --user disable --now "collie-$name" 2>/dev/null || true
      systemctl --user reset-failed "collie-$name" 2>/dev/null || true
      rm -f "$old_dropin/99-duomu-migrate.conf"
      rmdir "$old_dropin" 2>/dev/null || true
    fi
    # Apply KillMode before stopping a service installed by an older version.
    systemctl --user daemon-reload
    # The README's earlier one-off unit (systemd-run) has the same name.
    systemctl --user stop "duomu-$name" 2>/dev/null || true
    systemctl --user reset-failed "duomu-$name" 2>/dev/null || true
    systemctl --user daemon-reload
    systemctl --user enable --now "duomu-$name" >/dev/null
    systemctl --user restart "duomu-$name"
    step "已作为后台服务运行（systemd --user: duomu-${name}）"
    say "    日志：journalctl --user -u duomu-$name -f"
    if command -v loginctl >/dev/null 2>&1 && ! loginctl show-user "$(id -un)" -p Linger 2>/dev/null | grep -q yes; then
      say "    提示：退出登录后也要继续跑的话，运行一次：loginctl enable-linger"
    fi
  fi
}

# ------------------------------------------------------------------ herdr
warn() { printf '\033[33m!\033[0m %s\n' "$*"; }

herdr_up() { "$1" status 2>/dev/null | grep -q "status: running"; }

# find_herdr: set hb to the herdr CLI, installing it if needed.
find_herdr() {
  hb=$(command -v herdr 2>/dev/null || true)
  [ -z "$hb" ] && [ -x "$HOME/.local/bin/herdr" ] && hb=$HOME/.local/bin/herdr
  # Duomu talks to herdr (the CLI at herdr.dev/install.sh), not to the Herdr
  # app or herdr-core that releases.herdr.dev/app/install.sh puts in.
  if [ -z "$hb" ]; then
    step "安装 herdr（Duomu 通过它看到和管理 agent；不想装就设 DUOMU_NO_HERDR=1）"
    if curl -fsSL https://herdr.dev/install.sh | HERDR_INSTALL_DIR="$HOME/.local/bin" sh >/dev/null; then
      hb=$HOME/.local/bin/herdr
    else
      warn "herdr 没装上，可以稍后自己装：curl -fsSL https://herdr.dev/install.sh | sh"
    fi
  fi
  if [ -z "$hb" ]; then
    note=""
    [ "$mode" != hub ] || note="（hub 本身照常能用）"
    warn "没找到 herdr：没有它，这台电脑上的 agent 不会出现在 Duomu 里${note}。"
    say "    安装：curl -fsSL https://herdr.dev/install.sh | sh"
    return 1
  fi
}

# start_herdr_host <node or hub args…>: on macOS, before node or hub: whoever
# starts herdr first owns its permissions. Only registers it, so that nothing
# here can keep node or hub from starting.
herdr_host=""
start_herdr_host() {
  [ "$os" = darwin ] && [ -z "$NO_HERDR" ] || return 0
  case " $* " in
    *" --socket"* | *" -socket"*) return 0 ;; # someone else runs that herdr
  esac
  if ! "$BIN" "$HERDR_HOST" --help >/dev/null 2>&1; then # an older duomu: it starts herdr itself
    rm -f "$HERDR_HOST_PLIST"
    return 0
  fi
  if service "$HERDR_HOST" "$HERDR_HOST"; then herdr_host=1; fi
}

# check_herdr: Duomu drives agents through herdr. Install herdr, start its
# server, and install missing agent integrations unless opted out.
check_herdr() {
  [ -z "$NO_HERDR" ] || return 0
  find_herdr || return 0
  if [ "$os" = darwin ] && { [ -n "$mode" ] || [ -f "$HERDR_HOST_PLIST" ]; }; then
    # herdr-host starts herdr, or node and hub do when they need it.
    if [ -n "$herdr_host" ] && [ -z "$DRY_SERVICE" ]; then
      w=0
      while [ "$w" -lt 15 ] && ! herdr_up "$hb"; do sleep 1; w=$((w + 1)); done
      herdr_up "$hb" || warn "herdr 服务端还没起来，看日志：tail -n 30 $HOME/Library/Logs/duomu-$HERDR_HOST.log"
      say "    想让 agent 读「下载」「文稿」时不再逐个弹窗：系统设置 → 隐私与安全性 → 完全磁盘访问权限，加入 $BIN"
      say "    安装前就在运行的 herdr，重启它之后才生效"
      [ -z "$from_source" ] || say "    源码编译的版本没有固定签名，换版本后要重新授权；用 DUOMU_BINARY 指定发布版可避免"
    fi
  elif ! herdr_up "$hb"; then
    # Duomu needs herdr's server (its socket), not a terminal UI.
    if needs_linux_headless_ssh; then SSH_CONNECTION="127.0.0.1 0 127.0.0.1 0" nohup "$hb" server >/dev/null 2>&1 </dev/null &
    else nohup "$hb" server >/dev/null 2>&1 </dev/null & fi
    sleep 2
    if herdr_up "$hb"; then
      step "已在后台启动 herdr 服务端（herdr server）；之后运行 herdr 会直接接上它"
    else
      warn "herdr 服务端没起来：运行一次 herdr 或 herdr server（Duomu 连的是它的 socket）。"
    fi
  fi
  st=$("$hb" integration status 2>/dev/null) || return 0
  missing=""
  for pair in claude:claude codex:codex agy:antigravity-cli; do
    command -v "${pair%%:*}" >/dev/null 2>&1 || continue # this agent isn't installed here
    target=${pair#*:}
    line=$(printf '%s\n' "$st" | grep "^$target:" || true)
    case "$line" in
      "" | *": current"*) ;; # unknown to this herdr version, or fine
      *) missing="$missing $target" ;;
    esac
  done
  if [ -n "$missing" ]; then
    if [ -z "$NO_INTEGRATION" ]; then
      list=${missing# }
      step "安装 herdr 的 agent 集成：${list}（不想自动改 agent 配置可设 DUOMU_NO_INTEGRATION=1）"
      failed=""
      for t in $missing; do
        if ! "$hb" integration install "$t" </dev/null; then
          failed="$failed $t"
        fi
      done
      if [ -n "$failed" ]; then
        warn "以下 agent 的 herdr 集成没装上，可以稍后手动运行："
        for t in $failed; do say "      herdr integration install $t"; done
      fi
    else
      warn "这些 agent 还没装 herdr 集成：herdr 认不出它们在干什么，Duomu 也就没法给它们发消息。运行："
      for t in $missing; do say "      herdr integration install $t"; done
    fi
  fi
}

# ------------------------------------------------------------------ urls & browser
detect_ip() {
  ip=""
  if [ "$os" = darwin ]; then
    if command -v route >/dev/null 2>&1 && command -v ipconfig >/dev/null 2>&1; then
      iface=$(route -n get default 2>/dev/null | awk '/interface:/{print $2; exit}' || true)
      if [ -n "$iface" ]; then
        cand=$(ipconfig getifaddr "$iface" 2>/dev/null || true)
        case "$cand" in
          "" | 127.* | 169.254.* | *[!0-9.]*) ;;
          *.*.*.*) ip=$cand ;;
        esac
      fi
    fi
    if [ -z "$ip" ] && command -v ipconfig >/dev/null 2>&1; then
      for iface in en0 en1 en2 en3 en4 en5; do
        cand=$(ipconfig getifaddr "$iface" 2>/dev/null || true)
        case "$cand" in
          "" | 127.* | 169.254.* | *[!0-9.]*) ;;
          *.*.*.*) ip=$cand; break ;;
        esac
      done
    fi
  else
    if command -v ip >/dev/null 2>&1; then
      cand=$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src"){print $(i+1); exit}}' || true)
      case "$cand" in
        "" | 127.* | 169.254.* | *[!0-9.]*) ;;
        *.*.*.*) ip=$cand ;;
      esac
    fi
    if [ -z "$ip" ] && command -v hostname >/dev/null 2>&1; then
      for cand in $(hostname -I 2>/dev/null || true); do
        case "$cand" in
          "" | 127.* | 169.254.* | *[!0-9.]*) ;;
          *.*.*.*) ip=$cand; break ;;
        esac
      done
    fi
  fi
  printf '%s\n' "${ip:-127.0.0.1}"
}

open_browser() { # open_browser <url> [probe_url]
  [ "$os" = darwin ] || return 0
  [ -z "${SSH_CONNECTION:-}" ] && [ -z "${SSH_TTY:-}" ] || return 0
  [ -z "$NO_OPEN" ] || return 0
  [ -z "$DRY_SERVICE" ] || return 0
  command -v open >/dev/null 2>&1 || return 0
  open_target=$1
  probe_url=${2:-$1}
  if command -v curl >/dev/null 2>&1; then
    w=0
    while [ "$w" -lt 6 ]; do
      curl -s --max-time 1 --noproxy '*' -o /dev/null "$probe_url" 2>/dev/null && break
      sleep 0.5 2>/dev/null || sleep 1
      w=$((w + 1))
    done
  fi
  if open "$open_target" >/dev/null 2>&1; then
    say "    已在浏览器打开 ${open_target}（不想自动打开可设 DUOMU_NO_OPEN=1）"
  fi
}

# ------------------------------------------------------------------ main
mode=${1:-}
[ $# -gt 0 ] && shift

case "$mode" in
  "")
    install_binary
    say ""
    say "下一步："
    say "  让这台电脑做 hub：   duomu -url http://<本机内网 IP>:7788"
    say "  把电脑加入 hub：     duomu node --hub http://<hub>:7788 --code <配对码>"
    say "  （加 node / hub 参数重跑这个脚本，会顺便装成后台服务）"
    check_herdr
    ;;
  node)
    install_binary
    case " $* " in
      *" --code "* | *" --code="*)
        step "加入 hub"
        "$BIN" node --pair-only "$@"
        ;;
      *)
        [ -f "$HOME/.duomu/node.json" ] || [ -f "$HOME/.collie/node.json" ] || die "第一次要带上 hub 地址和配对码：sh -s -- node --hub http://<hub>:7788 --code <配对码>
    配对码在 hub 的「设备 → 连接一台电脑」里拿。"
        ;;
    esac
    # The service runs `duomu node` with the saved address and token;
    # --name stays only if given (otherwise the name chosen when joining).
    n=$#
    i=0
    while [ "$i" -lt "$n" ]; do
      a=$1; shift; i=$((i + 1))
      case "$a" in
        --name | --socket) set -- "$@" "$a" "$1"; shift; i=$((i + 1)) ;;
        --name=* | --socket=*) set -- "$@" "$a" ;;
        --hub | --code) shift; i=$((i + 1)) ;;
        *) ;;
      esac
    done
    start_herdr_host "$@"
    service node node "$@"
    say "    在 hub 的侧栏里能看到这台电脑了。"
    say "    本机界面：http://127.0.0.1:17788（用 Chrome 打开可以安装成 app）"
    check_herdr
    open_browser "http://127.0.0.1:17788"
    ;;
  hub)
    install_binary
    start_herdr_host "$@"
    service hub serve "$@"
    hub_url=""
    hub_addr=""
    while [ $# -gt 0 ]; do
      case "$1" in
        -url | --url)
          if [ $# -ge 2 ]; then hub_url=$2; shift 2; else shift; fi ;;
        -url=*) hub_url=${1#-url=}; shift ;;
        --url=*) hub_url=${1#--url=}; shift ;;
        -addr | --addr)
          if [ $# -ge 2 ]; then hub_addr=$2; shift 2; else shift; fi ;;
        -addr=*) hub_addr=${1#-addr=}; shift ;;
        --addr=*) hub_addr=${1#--addr=}; shift ;;
        *) shift ;;
      esac
    done
    hub_port=7788
    case "$hub_addr" in
      *:*)
        p=${hub_addr##*:}
        case "$p" in
          "" | *[!0-9]*) ;;
          *) hub_port=$p ;;
        esac
        ;;
    esac
    local_url="http://127.0.0.1:${hub_port}"
    if [ -n "$hub_url" ]; then
      main_url=$hub_url
      open_url=$hub_url
    else
      case "$hub_addr" in
        127.0.0.1:* | localhost:*) hub_ip=127.0.0.1 ;;
        *) hub_ip=$(detect_ip) ;;
      esac
      main_url="http://${hub_ip}:${hub_port}"
      open_url=$local_url
    fi
    case "$main_url" in
      http://127.0.0.1:* | http://127.0.0.1 | http://127.0.0.1/* | https://127.0.0.1:* | https://127.0.0.1 | https://127.0.0.1/*)
        is_loopback=1 ;;
      *)
        is_loopback=0 ;;
    esac
    say "    打开 hub：${main_url}"
    if [ -z "${SSH_CONNECTION:-}" ] && [ -z "${SSH_TTY:-}" ] && [ "$is_loopback" -eq 0 ]; then
      say "    本机访问：${local_url}"
    fi
    say "    手机配对：duomu pair（或在「设备」页扫码）。"
    say "    首次登录的令牌在 ~/.duomu/token。"
    check_herdr
    open_browser "$open_url" "$local_url"
    ;;
  *)
    die "不认识的参数：${mode}（可以是 node、hub，或者不带参数）"
    ;;
esac
