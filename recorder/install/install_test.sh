#!/bin/sh
# Synthetic service manager only: never touches a real service.
set -eu
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
mkdir -p "$tmp/package" "$tmp/fake" "$tmp/home"
cp "$here/install.sh" "$tmp/package/"
cat > "$tmp/package/zashboard-recorder" <<'BIN'
#!/bin/sh
cmd=$1;shift
case "$cmd" in
 init) [ "$1" = --config ];mkdir -p "$(dirname "$2")";printf '{}\n' > "$2";;
 add) :;;
 status) printf '{"healthy":true}\n';;
 *) exit 1;;
esac
BIN
cat > "$tmp/fake/systemctl" <<'SYSTEM'
#!/bin/sh
printf '%s\n' "$*" >> "$SERVICE_LOG"
SYSTEM
chmod +x "$tmp/package/zashboard-recorder" "$tmp/fake/systemctl"
# Force the Linux fixture on macOS too.
printf '#!/bin/sh\nprintf "Linux\\n"\n' > "$tmp/fake/uname"
chmod +x "$tmp/fake/uname"
export HOME="$tmp/home" XDG_CONFIG_HOME="$tmp/home/.config" SERVICE_LOG="$tmp/service-log"
export PATH="$tmp/fake:$PATH"
sha=$(sha256sum "$tmp/package/zashboard-recorder");sha=${sha%% *}
if sh "$tmp/package/install.sh" --non-interactive --sha256 bad --controller http://127.0.0.1;then exit 1;fi
[ ! -e "$SERVICE_LOG" ]
result=$(sh "$tmp/package/install.sh" --non-interactive --sha256 "$sha" --controller http://127.0.0.1)
[ "$result" = '{"healthy":true}' ]
service="$HOME/.config/systemd/user/zashboard-recorder.service"
printf '# Existing recovery settings\n' >> "$service"
cp "$service" "$tmp/original-service"
cp "$XDG_CONFIG_HOME/zashboard-recorder/config.json" "$tmp/original-config"
result=$(sh "$tmp/package/install.sh" --update --sha256 "$sha")
[ "$result" = '{"healthy":true}' ]
cmp "$service" "$tmp/original-service"
cmp "$XDG_CONFIG_HOME/zashboard-recorder/config.json" "$tmp/original-config"
grep -q 'stop zashboard-recorder.service' "$SERVICE_LOG"
grep -q 'start zashboard-recorder.service' "$SERVICE_LOG"
printf 'POSIX noninteractive/update fixture passed\n'
