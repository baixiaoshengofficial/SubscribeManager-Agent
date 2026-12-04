#!/bin/sh
set -eu

release='https://github.com/baixiaoshengofficial/SubscribeManager-Agent/releases/download/@VERSION@'
server=
token=
assets=
allow_private=
allow_private_set=0
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo "Missing argument for $1" >&2; exit 1; }
  case "$1" in
    --server) server=$2 ;;
    --token) token=$2 ;;
    --assets) assets=$2 ;;
    --allow-private) allow_private=$2; allow_private_set=1 ;;
    *) echo "Unknown argument $1" >&2; exit 1 ;;
  esac
  shift 2
done
case "$server" in
  https://*|http://127.0.0.1:*|http://localhost:*) ;;
  *) echo "Use your SubscribeManager HTTPS address." >&2; exit 1 ;;
esac
printf '%s\n' "$server" | LC_ALL=C grep -Exq '[][a-zA-Z0-9:/._%-]+' || exit 1
printf '%s\n' "$token" | LC_ALL=C grep -Exq '[0-9a-f-]{36}\.[A-Za-z0-9_-]{43}' || {
  echo "Use the installation command from Agent 管理." >&2
  exit 1
}

printf '%s\n' "$allow_private" | LC_ALL=C grep -Exq '[0-9a-fA-F:., ]*' || {
  echo "Use a comma-separated list of private IP addresses." >&2
  exit 1
}

if [ -n "$assets" ]; then
  case "$assets" in
    "$server"/api/agent-install/*) release=$assets ;;
    *) echo "Use the installation address from your SubscribeManager." >&2; exit 1 ;;
  esac
fi

fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 2 -o "$2" "$1"
  else
    wget -qO "$2" "$1"
  fi
}
verify() {
  expected=$(awk -v file="$1" '$2 == file { print $1 }' "$temp/SHA256SUMS")
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$temp/$1")
  else
    actual=$(shasum -a 256 "$temp/$1")
  fi
  [ "${actual%% *}" = "$expected" ] || { echo "Checksum validation failed for $1" >&2; exit 1; }
}

system=$(uname -s)
machine=$(uname -m)
profile=$system
if [ "$system" = Linux ] && [ -f /etc/openwrt_release ]; then
  profile=OpenWrt
fi
case "$system/$machine" in
  Darwin/x86_64)
    if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then arch=darwin-arm64
    else arch=darwin-amd64; fi ;;
  Darwin/arm64) arch=darwin-arm64 ;;
  Linux/x86_64) arch=linux-amd64 ;;
  Linux/aarch64|Linux/arm64) arch=linux-arm64 ;;
  Linux/armv5*) arch=linux-armv5 ;;
  Linux/armv6*) arch=linux-armv6 ;;
  Linux/armv7*|Linux/armv8l) arch=linux-armv7 ;;
  Linux/mips|Linux/mips64|Linux/mipsle|Linux/mips64le)
    case "$machine" in
      *le) arch="linux-$machine" ;;
      *)
        # ELF EI_DATA distinguishes MIPS and MIPSEL even when uname returns mips.
        byte_order=$(od -An -tu1 -j 5 -N 1 /bin/sh | tr -d '[:space:]')
        if [ "$byte_order" = 1 ]; then arch="linux-${machine}le"
        else arch="linux-$machine"; fi ;;
    esac ;;
  Linux/riscv64) arch=linux-riscv64 ;;
  *) echo "No Agent build for $system $machine." >&2; exit 1 ;;
esac

umask 077
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT
file="subscribemanager-agent-$arch"
fetch "$release/SHA256SUMS" "$temp/SHA256SUMS"
fetch "$release/$file" "$temp/$file"
verify "$file"
chmod 755 "$temp/$file"

if [ "$profile" = OpenWrt ]; then
  [ "$(id -u)" -eq 0 ] || { echo "Run the command in the router's root SSH session." >&2; exit 1; }
  init=subscribemanager-agent.init
  fetch "$release/$init" "$temp/$init"
  verify "$init"
  chmod 755 "$temp/$init"
  cp "$temp/$file" /usr/bin/subscribemanager-agent.new
  mv -f /usr/bin/subscribemanager-agent.new /usr/bin/subscribemanager-agent
  cp "$temp/$init" /etc/init.d/subscribemanager-agent
  chmod 755 /etc/init.d/subscribemanager-agent
  printf '%s\n' "$token" > /etc/subscribemanager-agent.token
  chmod 600 /etc/subscribemanager-agent.token
  [ -f /etc/config/subscribemanager-agent ] || touch /etc/config/subscribemanager-agent
  uci set subscribemanager-agent.main=agent
  uci set "subscribemanager-agent.main.server=$server"
  uci set subscribemanager-agent.main.token_file=/etc/subscribemanager-agent.token
  if [ "$allow_private_set" -eq 1 ]; then
    uci set "subscribemanager-agent.main.allow_private=$allow_private"
  fi
  uci commit subscribemanager-agent
  service=/etc/init.d/subscribemanager-agent
  "$service" enable
  # procd starts a new service and reloads a registered service whose files changed.
  if ! "$service" start; then
    echo "Agent service could not start. Run: logread -e subscribemanager-agent" >&2
    exit 1
  fi
  for attempt in 1 2 3 4 5 6 7 8 9 10 11 12; do
    if "$service" running; then
      echo "Agent service is running. Check its online status in SubscribeManager."
      exit 0
    fi
    sleep 1
  done
  echo "Agent service did not stay running. Run: logread -e subscribemanager-agent" >&2
  exit 1
fi

if [ "$profile" = Darwin ]; then
  home_dir="$HOME/Library/Application Support/SubscribeManager Agent"
  plist="$HOME/Library/LaunchAgents/org.subscribemanager.agent.plist"
else
  home_dir="${XDG_DATA_HOME:-$HOME/.local/share}/subscribemanager-agent"
  unit="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/subscribemanager-agent.service"
fi
mkdir -p "$home_dir"
install_path="$home_dir/subscribemanager-agent"
token_path="$home_dir/token"
log_path="$home_dir/agent.log"
if [ "$profile" = Darwin ]; then
  launchctl bootout "gui/$(id -u)/org.subscribemanager.agent" >/dev/null 2>&1 || true
elif [ -r "$home_dir/agent.pid" ]; then
  read -r pid < "$home_dir/agent.pid"
  case "$pid" in
    ''|*[!0-9]*) ;;
    *) if [ "$(readlink "/proc/$pid/exe" 2>/dev/null || true)" = "$install_path" ]; then kill "$pid" || true; fi ;;
  esac
  rm -f "$home_dir/agent.pid"
fi
cp "$temp/$file" "$install_path.new"
mv -f "$install_path.new" "$install_path"
printf '%s\n' "$token" > "$token_path.new"
mv -f "$token_path.new" "$token_path"

if [ "$profile" = Darwin ]; then
  xml_escape() { printf '%s' "$1" | sed -e 's/\&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }
  mkdir -p "$(dirname "$plist")"
  cat > "$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>org.subscribemanager.agent</string>
  <key>ProgramArguments</key><array>
    <string>$(xml_escape "$install_path")</string>
    <string>--server</string><string>$(xml_escape "$server")</string>
    <string>--token-file</string><string>$(xml_escape "$token_path")</string>
    <string>--allow-private</string><string>$allow_private</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$(xml_escape "$log_path")</string>
  <key>StandardErrorPath</key><string>$(xml_escape "$log_path")</string>
</dict></plist>
PLIST
  launchctl bootstrap "gui/$(id -u)" "$plist"
elif command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
  unit_escape() { printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/%/%%/g' -e 's/\$/$$/g'; }
  mkdir -p "$(dirname "$unit")"
  cat > "$unit" <<UNIT
[Unit]
Description=SubscribeManager Agent
After=network.target

[Service]
ExecStart="$(unit_escape "$install_path")" --server "$(unit_escape "$server")" --token-file "$(unit_escape "$token_path")" --allow-private "$allow_private"
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
UNIT
  systemctl --user daemon-reload
  systemctl --user enable subscribemanager-agent.service
  systemctl --user restart subscribemanager-agent.service
else
  nohup "$install_path" --server "$server" --token-file "$token_path" --allow-private "$allow_private" >> "$log_path" 2>&1 </dev/null &
  printf '%s\n' "$!" > "$home_dir/agent.pid"
fi
echo "Agent installed. Check its status in SubscribeManager."
