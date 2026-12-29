#!/bin/sh
# Install the verified sibling binary, never fetch or execute remote code.
set -eu
umask 077
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
bin="$HOME/.local/bin/zashboard-recorder"
os=$(uname -s)
case "$os" in
 Darwin) config="$HOME/Library/Application Support/zashboard-recorder/config.json";;
 Linux) config="${XDG_CONFIG_HOME:-$HOME/.config}/zashboard-recorder/config.json";;
 *) echo "Unsupported OS" >&2;exit 1;;
esac
noninteractive=false update=false controller= id=local secret_env= connections=false checksum=
while [ "$#" -gt 0 ]; do
 case "$1" in
 --non-interactive) noninteractive=true;shift;;
 --update) update=true;noninteractive=true;shift;;
 --controller) controller="${2:?missing Controller URL}";shift 2;;
 --id) id="${2:?missing backend ID}";shift 2;;
 --secret-env) secret_env="${2:?missing secret environment name}";shift 2;;
 --connections) connections=true;shift;;
 --sha256) checksum="${2:?missing SHA256}";shift 2;;
 --help|-h) printf '%s\n' 'Install.command [--non-interactive | --update] --sha256 SHA256 [--controller URL --id ID --secret-env ENV --connections]' 'Install/update only this per-user Recorder. --update preserves its existing service and configuration.';exit 0;;
 *) echo "Unknown installer option" >&2;exit 2;;
 esac
done
candidate="$here/zashboard-recorder"
if [ "$noninteractive" = true ] && [ -z "$checksum" ]; then echo "--sha256 of the released raw binary is required" >&2;exit 2;fi
if [ -n "$checksum" ]; then
 case "$os" in Darwin) got=$(shasum -a 256 "$candidate");; Linux) got=$(sha256sum "$candidate");; esac
 if [ "${got%% *}" != "$checksum" ]; then echo "Binary SHA256 mismatch" >&2;exit 1;fi
fi
if [ "$update" = true ] && { [ ! -f "$bin" ] || [ ! -f "$config" ] || [ -n "$controller" ] || [ -n "$secret_env" ] || [ "$connections" = true ]; }; then
 echo "--update requires existing installation without new binding options" >&2;exit 2
fi
if [ "$noninteractive" = false ]; then
 printf 'Controller base URL (empty = keep existing bindings): '; IFS= read -r controller
 if [ -n "$controller" ]; then
  printf 'Stable backend ID [local]: '; IFS= read -r id;id=${id:-local}
  printf 'Controller secret (hidden; empty if none): '
  old=$(stty -g);trap 'stty "$old"' EXIT HUP INT TERM;stty -echo;IFS= read -r ZASHBOARD_SETUP_SECRET;stty "$old";trap - EXIT HUP INT TERM;printf '\n'
  if [ -n "$ZASHBOARD_SETUP_SECRET" ]; then export ZASHBOARD_SETUP_SECRET;secret_env=ZASHBOARD_SETUP_SECRET;fi
  printf 'Record sampled connection destinations and processes for this device? [y/N] ';IFS= read -r yes
  case "$yes" in y|Y) connections=true;;esac
 fi
fi
if [ ! -f "$config" ] && [ -z "$controller" ]; then echo "A new installation requires --controller and an authorized binding" >&2;exit 2;fi
# Validate ownership of an existing supervisor before modifying any files.
case "$os" in
 Darwin)
  label=io.zashboard.recorder; file="$HOME/Library/LaunchAgents/$label.plist"
  if [ "$update" = true ] && [ ! -f "$file" ]; then echo "Existing per-user LaunchAgent not found" >&2;exit 1;fi
  if [ -f "$file" ]; then
   [ "$(plutil -extract ProgramArguments.0 raw "$file")" = "$bin" ] &&
   [ "$(plutil -extract ProgramArguments.3 raw "$file")" = "$config" ] ||
   { echo "Existing LaunchAgent does not belong to this installer" >&2;exit 1; }
  fi;;
 Linux)
  command -v systemctl >/dev/null 2>&1 || { echo "No systemd; use the documented procd or container service." >&2;exit 1; }
  service="$HOME/.config/systemd/user/zashboard-recorder.service"
  if [ "$update" = true ] && [ ! -f "$service" ]; then echo "Existing per-user systemd unit not found" >&2;exit 1;fi
  if [ -f "$service" ] && ! grep -Fq 'ExecStart=%h/.local/bin/zashboard-recorder serve' "$service"; then
   echo "Existing unit does not belong to this installer" >&2;exit 1
  fi;;
esac
mkdir -p "$(dirname "$bin")" "$(dirname "$config")"
# A sibling already verified with release SHA256 is safe to run for this
# owner-scoped setup. No live service is touched until configuration succeeds.
chmod u+x "$candidate"
if [ ! -f "$config" ]; then "$candidate" init --config "$config";fi
if [ -n "$controller" ]; then
 set -- add --config "$config" --id "$id" --url "$controller"
 [ "$connections" = false ] || set -- "$@" --connections
 [ -z "$secret_env" ] || set -- "$@" --secret-env "$secret_env"
 "$candidate" "$@"
fi
unset ZASHBOARD_SETUP_SECRET
# Stage the verified binary before stopping only this Recorder.
cp "$candidate" "$bin.new";chmod 700 "$bin.new"
trap 'rm -f "$bin.new"' EXIT HUP INT TERM
# Stop and replace only the native Recorder; preserve its unit settings.
case "$os" in
 Darwin)
  if [ -f "$file" ]; then launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true;fi;;
 Linux)
  if [ -f "$service" ]; then systemctl --user stop zashboard-recorder.service;fi;;
esac
mv -f "$bin.new" "$bin"
trap - EXIT HUP INT TERM
case "$os" in
 Darwin)
  if [ ! -f "$file" ]; then
   mkdir -p "$HOME/Library/LaunchAgents"
   plutil -create xml1 "$file.new";plutil -insert Label -string "$label" "$file.new"
   plutil -insert ProgramArguments -json '[]' "$file.new"
   plutil -insert ProgramArguments.0 -string "$bin" "$file.new"
   plutil -insert ProgramArguments.1 -string serve "$file.new"
   plutil -insert ProgramArguments.2 -string --config "$file.new"
   plutil -insert ProgramArguments.3 -string "$config" "$file.new"
   plutil -insert RunAtLoad -bool YES "$file.new";plutil -insert KeepAlive -bool YES "$file.new"
   mv "$file.new" "$file"
  fi
  launchctl bootstrap "gui/$(id -u)" "$file";;
 Linux)
  if [ ! -f "$service" ]; then
   mkdir -p "$(dirname "$service")"
   unit_config=$(printf '%s' "$config" | sed 's/\\/\\\\/g; s/"/\\"/g; s/%/%%/g; s/\$/$$/g')
   cat > "$service" <<UNIT
[Unit]
Description=Zashboard runtime history
[Service]
ExecStart=%h/.local/bin/zashboard-recorder serve --config "$unit_config"
Restart=on-failure
NoNewPrivileges=yes
UMask=0077
[Install]
WantedBy=default.target
UNIT
  fi
  systemctl --user daemon-reload;systemctl --user enable zashboard-recorder.service;systemctl --user start zashboard-recorder.service;;
esac
# Live status distinguishes an installed process from functioning collection.
# Expect transient unready states during the first poll; do not claim success
# until all configured backends have a fresh observation and storage is healthy.
i=0
while [ "$i" -lt 15 ]; do
 if result=$("$bin" status --config "$config" 2>/dev/null); then printf '%s\n' "$result";exit 0;fi
 i=$((i+1));sleep 4
done
"$bin" status --config "$config"
