#!/bin/sh
# Install the verified sibling binary, never fetch or execute remote code.
set -eu
umask 077
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
bin="$HOME/.local/bin/zashboard-recorder"
case "$(uname -s)" in
 Darwin) config="$HOME/Library/Application Support/zashboard-recorder/config.json";;
 Linux) config="${XDG_CONFIG_HOME:-$HOME/.config}/zashboard-recorder/config.json";;
 *) echo "Unsupported OS" >&2;exit 1;;
esac
mkdir -p "$(dirname "$bin")" "$(dirname "$config")"
cp "$here/zashboard-recorder" "$bin.new";chmod 700 "$bin.new";mv -f "$bin.new" "$bin"
if [ ! -f "$config" ]; then
 "$bin" init --config "$config"
fi
printf 'Controller base URL (empty = keep existing bindings): '
IFS= read -r controller
if [ -n "$controller" ]; then
 printf 'Stable backend ID [local]: '; IFS= read -r id;id=${id:-local}
 printf 'Controller secret (hidden; empty if none): '
 old=$(stty -g);trap 'stty "$old"' EXIT HUP INT TERM;stty -echo;IFS= read -r ZASHBOARD_SETUP_SECRET;stty "$old";trap - EXIT HUP INT TERM;printf '\n'
 printf 'Record sampled connection destinations and processes for this device? [y/N] ';IFS= read -r yes
 set -- add --config "$config" --id "$id" --url "$controller"
 case "$yes" in y|Y) set -- "$@" --connections;; esac
 if [ -n "$ZASHBOARD_SETUP_SECRET" ];then export ZASHBOARD_SETUP_SECRET;set -- "$@" --secret-env ZASHBOARD_SETUP_SECRET;fi
 "$bin" "$@";unset ZASHBOARD_SETUP_SECRET
fi
case "$(uname -s)" in
 Darwin)
  label=io.zashboard.recorder
  mkdir -p "$HOME/Library/LaunchAgents"
  file="$HOME/Library/LaunchAgents/$label.plist"
  # plutil builds the plist without interpolating arbitrary home paths as XML.
  plutil -create xml1 "$file.new";plutil -insert Label -string "$label" "$file.new"
  plutil -insert ProgramArguments -json '[]' "$file.new"
  plutil -insert ProgramArguments.0 -string "$bin" "$file.new"
  plutil -insert ProgramArguments.1 -string serve "$file.new"
  plutil -insert ProgramArguments.2 -string --config "$file.new"
  plutil -insert ProgramArguments.3 -string "$config" "$file.new"
  plutil -insert RunAtLoad -bool YES "$file.new";plutil -insert KeepAlive -bool YES "$file.new"
  mv "$file.new" "$file";launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
  launchctl bootstrap "gui/$(id -u)" "$file";;
 Linux)
  if ! command -v systemctl >/dev/null 2>&1;then echo "Binary installed; use the documented procd or container service. Not running.";exit 0;fi
  service="$HOME/.config/systemd/user/zashboard-recorder.service";mkdir -p "$(dirname "$service")"
  cat > "$service" <<'UNIT'
[Unit]
Description=Zashboard runtime history
[Service]
ExecStart=%h/.local/bin/zashboard-recorder serve
Restart=on-failure
NoNewPrivileges=yes
UMask=0077
[Install]
WantedBy=default.target
UNIT
  systemctl --user daemon-reload;systemctl --user enable zashboard-recorder.service;systemctl --user restart zashboard-recorder.service;;
esac
printf 'Recorder service started. Authorized local deployment: verify service, then issue/open privately: %s pair --id <backend> --origin <loopback-origin> --dashboard <dashboard-url> --managed-link\n' "$bin"
