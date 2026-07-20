package apply

const prepareStageScript = `set -eu
stage=$(mktemp -d /var/tmp/onecat-stage.XXXXXXXX)
chmod 700 "$stage"
printf '%s\n' "$stage"
`

const acquireRemoteLockScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
gateway_id=$(decode "$1")
owner_token=$(decode "$2")
case "$gateway_id" in ''|*[!a-z0-9-]*) echo "invalid gateway ID" >&2; exit 2;; esac
lock="/var/lock/onecat-$gateway_id"
if [ -d "$lock" ]; then
  if [ -r "$lock/owner" ] && [ "$(cat "$lock/owner")" = "$owner_token" ]; then
    touch "$lock"
    exit 0
  fi
  if find "$lock" -maxdepth 0 -mmin +10 -print -quit | grep -q .; then
    rm -rf "$lock"
  else
    echo "remote apply lock is held for gateway $gateway_id" >&2
    exit 3
  fi
fi
mkdir -m 700 "$lock"
printf '%s' "$owner_token" > "$lock/owner"
chmod 600 "$lock/owner"
`

const installGatewayScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
stage=$(decode "$1")
gateway_id=$(decode "$2")
owner_token=$(decode "$3")
control_port=$(decode "$4")
case "$stage" in /var/tmp/onecat-stage.*) ;;
  *) echo "invalid stage path" >&2; exit 2;;
esac
case "$gateway_id" in ''|*[!a-z0-9-]*) echo "invalid gateway ID" >&2; exit 2;; esac
case "$control_port" in ''|*[!0-9]*) echo "invalid control port" >&2; exit 2;; esac
[ "$control_port" -ge 1 ] && [ "$control_port" -le 65535 ] || { echo "invalid control port" >&2; exit 2; }
[ -d "$stage" ] && [ ! -L "$stage" ] || { echo "stage is unavailable" >&2; exit 2; }
lock="/var/lock/onecat-$gateway_id"
[ -r "$lock/owner" ] && [ "$(cat "$lock/owner")" = "$owner_token" ] || { echo "remote apply lock ownership lost" >&2; exit 3; }
touch "$lock"

cd "$stage"
if ! sha256sum -c checksums.sha256; then
  echo "staged file checksum validation failed" >&2
  exit 10
fi
chmod 755 caddy frps
if ! ./frps verify -c frps.verify.toml; then
  echo "frps candidate validation failed" >&2
  exit 11
fi
if ! ./caddy validate --config Caddyfile --adapter caddyfile; then
  echo "Caddy candidate validation failed" >&2
  exit 12
fi

owned=0
if [ -r /etc/onecat/gateway-id ]; then
  [ "$(tr -d '\r\n' < /etc/onecat/gateway-id)" = "$gateway_id" ] || { echo "OWNERSHIP_CONFLICT: gateway ID differs" >&2; exit 4; }
  owned=1
elif [ -e /etc/onecat ]; then
  echo "OWNERSHIP_CONFLICT: /etc/onecat exists without provenance" >&2
  exit 4
else
  for existing in /etc/caddy /etc/frp /etc/systemd/system/caddy.service /etc/systemd/system/frps.service /etc/systemd/system/onecat-caddy.service /etc/systemd/system/onecat-frps.service; do
    [ ! -e "$existing" ] || { echo "OWNERSHIP_CONFLICT: $existing already exists" >&2; exit 4; }
  done
  command -v caddy >/dev/null 2>&1 && { echo "OWNERSHIP_CONFLICT: caddy is already installed" >&2; exit 4; }
  command -v frps >/dev/null 2>&1 && { echo "OWNERSHIP_CONFLICT: frps is already installed" >&2; exit 4; }
  id onecat >/dev/null 2>&1 && { echo "OWNERSHIP_CONFLICT: system user onecat already exists" >&2; exit 4; }
  for port in 80 443 "$control_port" 8080; do
    if ss -H -ltn "sport = :$port" 2>/dev/null | grep -q .; then
      echo "OWNERSHIP_CONFLICT: TCP port $port is already listening" >&2
      exit 4
    fi
  done
fi

if ! id onecat >/dev/null 2>&1; then
  useradd --system --home-dir /var/lib/onecat --create-home --shell /usr/sbin/nologin onecat
fi
install -d -o root -g onecat -m 0750 /etc/onecat
install -d -o onecat -g onecat -m 0700 /etc/onecat/secrets /etc/onecat/pki
install -d -o root -g root -m 0755 /usr/local/lib/onecat/bin
install -d -o onecat -g onecat -m 0700 /var/lib/onecat/caddy /var/lib/onecat/caddy/config
printf '%s\n' "$gateway_id" > /etc/onecat/gateway-id
chown root:onecat /etc/onecat/gateway-id
chmod 0640 /etc/onecat/gateway-id

backup=
if [ "$owned" -eq 1 ]; then
  backup=$(mktemp -d /var/lib/onecat/backup.XXXXXXXX)
  chown root:root "$backup"
  chmod 0700 "$backup"
  for existing in \
    /etc/onecat/frps.toml \
    /etc/onecat/provenance.json \
    /etc/onecat/secrets/frp.token \
    /etc/onecat/pki/ca.crt \
    /etc/onecat/pki/frps.crt \
    /etc/onecat/pki/frps.key \
    /etc/systemd/system/onecat-frps.service \
    /etc/systemd/system/onecat-caddy.service \
    /usr/local/lib/onecat/bin/frps \
    /usr/local/lib/onecat/bin/caddy
  do
    if [ -f "$existing" ]; then
      cp -a "$existing" "$backup/$(basename "$existing")"
    fi
  done
fi

atomic_install() {
  source=$1 destination=$2 owner=$3 group=$4 mode=$5
  temporary="${destination}.onecat-new"
  install -o "$owner" -g "$group" -m "$mode" "$source" "$temporary"
  mv -f "$temporary" "$destination"
}

restore_gateway() {
  status=$?
  trap - EXIT
  if [ "$status" -ne 0 ] && [ "$owned" -eq 1 ] && [ -n "$backup" ]; then
    restore_file() {
      saved=$1 destination=$2 owner=$3 group=$4 mode=$5
      if [ -f "$backup/$saved" ]; then
        atomic_install "$backup/$saved" "$destination" "$owner" "$group" "$mode"
      else
        rm -f "$destination"
      fi
    }
    restore_file frps /usr/local/lib/onecat/bin/frps root root 0755
    restore_file caddy /usr/local/lib/onecat/bin/caddy root root 0755
    restore_file frps.toml /etc/onecat/frps.toml onecat onecat 0640
    restore_file frp.token /etc/onecat/secrets/frp.token onecat onecat 0600
    restore_file ca.crt /etc/onecat/pki/ca.crt onecat onecat 0644
    restore_file frps.crt /etc/onecat/pki/frps.crt onecat onecat 0644
    restore_file frps.key /etc/onecat/pki/frps.key onecat onecat 0600
    restore_file onecat-frps.service /etc/systemd/system/onecat-frps.service root root 0644
    restore_file onecat-caddy.service /etc/systemd/system/onecat-caddy.service root root 0644
    restore_file provenance.json /etc/onecat/provenance.json root onecat 0640
    systemctl daemon-reload || true
    systemctl restart onecat-frps.service || true
    echo "frps update failed; previous OneCat-owned gateway state restored" >&2
  fi
  exit "$status"
}
trap restore_gateway EXIT

atomic_install frps /usr/local/lib/onecat/bin/frps root root 0755
atomic_install caddy /usr/local/lib/onecat/bin/caddy root root 0755
atomic_install frps.toml /etc/onecat/frps.toml onecat onecat 0640
atomic_install frp.token /etc/onecat/secrets/frp.token onecat onecat 0600
atomic_install ca.crt /etc/onecat/pki/ca.crt onecat onecat 0644
atomic_install frps.crt /etc/onecat/pki/frps.crt onecat onecat 0644
atomic_install frps.key /etc/onecat/pki/frps.key onecat onecat 0600
atomic_install onecat-frps.service /etc/systemd/system/onecat-frps.service root root 0644
atomic_install onecat-caddy.service /etc/systemd/system/onecat-caddy.service root root 0644
atomic_install provenance.json /etc/onecat/provenance.json root onecat 0640

systemd-analyze verify /etc/systemd/system/onecat-frps.service /etc/systemd/system/onecat-caddy.service >/dev/null
systemctl daemon-reload
systemctl enable onecat-frps.service >/dev/null
if ! systemctl restart onecat-frps.service; then
  echo "frps failed to start" >&2
  systemctl status onecat-frps.service --no-pager >&2 || true
  exit 5
fi
systemctl is-active --quiet onecat-frps.service
for attempt in 1 2 3 4 5; do
  if ss -H -ltn "sport = :$control_port" | grep -q . && ss -H -ltn "sport = :8080" | grep -q '127.0.0.1:8080'; then
    [ -z "$backup" ] || rm -rf "$backup"
    trap - EXIT
    exit 0
  fi
  sleep 1
done
echo "frps listeners did not become ready" >&2
exit 5
`

const publishCaddyScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
stage=$(decode "$1")
gateway_id=$(decode "$2")
owner_token=$(decode "$3")
expect_public=$(decode "$4")
case "$stage" in /var/tmp/onecat-stage.*) ;;
  *) echo "invalid stage path" >&2; exit 2;;
esac
lock="/var/lock/onecat-$gateway_id"
[ -r "$lock/owner" ] && [ "$(cat "$lock/owner")" = "$owner_token" ] || { echo "remote apply lock ownership lost" >&2; exit 3; }
[ "$(tr -d '\r\n' < /etc/onecat/gateway-id)" = "$gateway_id" ] || { echo "gateway ownership lost" >&2; exit 4; }
case "$expect_public" in 0|1) ;; *) echo "invalid public listener expectation" >&2; exit 2;; esac
touch "$lock"

(cd "$stage" && sha256sum -c checksums.sha256)
"$stage/caddy" validate --config "$stage/Caddyfile" --adapter caddyfile >/dev/null

old_config=
was_active=0
if [ -f /etc/onecat/Caddyfile ]; then
  old_config="$stage/Caddyfile.previous"
  cp -a /etc/onecat/Caddyfile "$old_config"
else
  : > "$stage/Caddyfile.absent"
fi
if [ -f /etc/onecat/provenance.json ]; then
  cp -a /etc/onecat/provenance.json "$stage/provenance.json.previous"
else
  : > "$stage/provenance.json.absent"
fi
if systemctl is-active --quiet onecat-caddy.service; then
  was_active=1
fi
restore_caddy() {
  if [ -n "$old_config" ]; then
    cp -a "$old_config" /etc/onecat/Caddyfile
  else
    rm -f /etc/onecat/Caddyfile
  fi
  if [ "$was_active" -eq 1 ]; then
    systemctl reload onecat-caddy.service || systemctl restart onecat-caddy.service || true
  else
    systemctl stop onecat-caddy.service || true
  fi
}
install -o onecat -g onecat -m 0640 "$stage/Caddyfile" /etc/onecat/Caddyfile.onecat-new
mv -f /etc/onecat/Caddyfile.onecat-new /etc/onecat/Caddyfile
systemctl daemon-reload
systemctl enable onecat-caddy.service >/dev/null
if [ "$was_active" -eq 1 ]; then
  if ! systemctl reload onecat-caddy.service; then
    restore_caddy
    echo "Caddy reload failed; previous config restored" >&2
    exit 6
  fi
else
  if ! systemctl start onecat-caddy.service; then
    restore_caddy
    echo "Caddy failed to start" >&2
    systemctl status onecat-caddy.service --no-pager >&2 || true
    exit 6
  fi
fi
if ! systemctl is-active --quiet onecat-caddy.service; then
  restore_caddy
  echo "Caddy did not remain active; previous config restored" >&2
  exit 6
fi
if [ "$expect_public" -eq 1 ]; then
  listeners_ready=0
  for attempt in 1 2 3 4 5; do
    if ss -H -ltn "sport = :80" | grep -q . && ss -H -ltn "sport = :443" | grep -q .; then
      listeners_ready=1
      break
    fi
    sleep 1
  done
  if [ "$listeners_ready" -ne 1 ]; then
    restore_caddy
    echo "Caddy listeners did not become ready" >&2
    exit 6
  fi
fi
if ! install -o root -g onecat -m 0640 "$stage/provenance.json" /etc/onecat/provenance.json.onecat-new; then
  restore_caddy
  exit 6
fi
mv -f /etc/onecat/provenance.json.onecat-new /etc/onecat/provenance.json
exit 0
`

const rollbackCaddyScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
stage=$(decode "$1")
gateway_id=$(decode "$2")
owner_token=$(decode "$3")
case "$stage" in /var/tmp/onecat-stage.*) ;;
  *) echo "invalid stage path" >&2; exit 2;;
esac
lock="/var/lock/onecat-$gateway_id"
[ -r "$lock/owner" ] && [ "$(cat "$lock/owner")" = "$owner_token" ] || { echo "remote apply lock ownership lost" >&2; exit 3; }
[ "$(tr -d '\r\n' < /etc/onecat/gateway-id)" = "$gateway_id" ] || { echo "gateway ownership lost" >&2; exit 4; }

if [ -f "$stage/Caddyfile.previous" ]; then
  install -o onecat -g onecat -m 0640 "$stage/Caddyfile.previous" /etc/onecat/Caddyfile.onecat-rollback
  mv -f /etc/onecat/Caddyfile.onecat-rollback /etc/onecat/Caddyfile
  systemctl reload onecat-caddy.service || systemctl restart onecat-caddy.service
elif [ -f "$stage/Caddyfile.absent" ]; then
  rm -f /etc/onecat/Caddyfile
  systemctl stop onecat-caddy.service || true
fi
if [ -f "$stage/provenance.json.previous" ]; then
  install -o root -g onecat -m 0640 "$stage/provenance.json.previous" /etc/onecat/provenance.json.onecat-rollback
  mv -f /etc/onecat/provenance.json.onecat-rollback /etc/onecat/provenance.json
elif [ -f "$stage/provenance.json.absent" ]; then
  rm -f /etc/onecat/provenance.json
fi
echo "previous OneCat-owned route state restored" >&2
`

const tunnelProbeScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
domain=$(decode "$1")
health_path=$(decode "$2")
accepted=$(decode "$3")
case "$domain" in ''|*[!a-z0-9.-]*) echo "invalid domain" >&2; exit 2;; esac
case "$health_path" in /*) ;; *) echo "invalid health path" >&2; exit 2;; esac
status=$(curl --silent --show-error --output /dev/null --max-time 5 --write-out '%{http_code}' --header "Host: $domain" "http://127.0.0.1:8080$health_path")
case ",$accepted," in *",$status,"*) printf '%s\t%s\n' "$domain" "$status";;
  *) echo "tunnel returned HTTP $status for $domain" >&2; exit 7;;
esac
`

const cleanupRemoteScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
stage=$(decode "$1")
gateway_id=$(decode "$2")
owner_token=$(decode "$3")
case "$stage" in /var/tmp/onecat-stage.*) ;;
  *) echo "invalid stage path" >&2; exit 2;;
esac
lock="/var/lock/onecat-$gateway_id"
if [ -r "$lock/owner" ] && [ "$(cat "$lock/owner")" = "$owner_token" ]; then
  rm -rf "$lock"
fi
if [ -d "$stage" ] && [ ! -L "$stage" ]; then
  rm -rf "$stage"
fi
`

const deleteGatewayScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
gateway_id=$(decode "$1")
owner_token=$(decode "$2")
purge=$(decode "$3")
case "$gateway_id" in ''|*[!a-z0-9-]*) echo "invalid gateway ID" >&2; exit 2;; esac
case "$purge" in 0|1) ;; *) echo "invalid purge mode" >&2; exit 2;; esac
lock="/var/lock/onecat-$gateway_id"
[ -r "$lock/owner" ] && [ "$(cat "$lock/owner")" = "$owner_token" ] || { echo "remote delete lock ownership lost" >&2; exit 3; }
[ -r /etc/onecat/gateway-id ] || { echo "OWNERSHIP_CONFLICT: gateway owner marker is absent" >&2; exit 4; }
[ "$(tr -d '\r\n' < /etc/onecat/gateway-id)" = "$gateway_id" ] || { echo "OWNERSHIP_CONFLICT: gateway ID differs" >&2; exit 4; }

systemctl disable --now onecat-caddy.service onecat-frps.service >/dev/null 2>&1 || true
rm -f /etc/systemd/system/onecat-caddy.service /etc/systemd/system/onecat-frps.service
systemctl daemon-reload
rm -rf /usr/local/lib/onecat
if [ "$purge" -eq 1 ]; then
  rm -rf /etc/onecat /var/lib/onecat
  if id onecat >/dev/null 2>&1; then
    userdel onecat
  fi
else
  rm -f /etc/onecat/Caddyfile /etc/onecat/frps.toml /etc/onecat/provenance.json
fi
[ ! -e /etc/systemd/system/onecat-caddy.service ]
[ ! -e /etc/systemd/system/onecat-frps.service ]
[ ! -e /usr/local/lib/onecat ]
if systemctl is-active --quiet onecat-caddy.service || systemctl is-active --quiet onecat-frps.service; then
  echo "OneCat service remained active after delete" >&2
  exit 8
fi
`

const logsScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
mode=$(decode "$1")
domain=$(decode "$2")
lines=$(decode "$3")
case "$lines" in ''|*[!0-9]*) echo "invalid log line count" >&2; exit 2;; esac
[ "$lines" -ge 1 ] && [ "$lines" -le 1000 ] || { echo "log line count must be 1-1000" >&2; exit 2; }
case "$mode" in
  gateway)
    journalctl -u onecat-frps.service -u onecat-caddy.service -n "$lines" --no-pager -o short-iso
    ;;
  route)
    case "$domain" in ''|*[!a-z0-9.-]*) echo "invalid route domain" >&2; exit 2;; esac
    journalctl -u onecat-caddy.service -n "$lines" --no-pager -o cat | grep -F "$domain" || true
    ;;
  *) echo "invalid log mode" >&2; exit 2;;
esac
`
