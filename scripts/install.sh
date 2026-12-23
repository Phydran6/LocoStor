#!/bin/sh
# LocoStor installer.
#
# Run it on the Proxmox VE host. It asks for everything it needs, creates a
# suitable container (or uses an existing one) and installs LocoStor into it:
#
#   curl -fsSL https://raw.githubusercontent.com/Phydran6/LocoStor/main/scripts/install.sh | sh
#   curl -fsSL .../install.sh | sh -s -- 104      # use this existing container
#   curl -fsSL .../install.sh | sh -s -- new      # create a new container
#
# The host part detects the mdadm arrays, bind-mounts their mount points,
# passes the member disks through for SMART and allows raw disk access.
# Run inside a Debian/Ubuntu container, it only installs LocoStor there.
#
# Unattended use (inside the container): LOCOSTOR_HTTPS=1..5 (see below),
# LOCOSTOR_DOMAIN, LOCOSTOR_CERT, LOCOSTOR_KEY, and LOCOSTOR_PW_STDIN=1 with
# "username\npassword\n" on stdin.
set -eu

# The host's language is passed on to the container, where it is usually not
# installed (perl and apt then print warnings). C.UTF-8 always exists.
export LC_ALL=C.UTF-8
unset LANGUAGE

REPO="Phydran6/LocoStor"
RAW="https://raw.githubusercontent.com/$REPO/main"
BIN=/usr/local/bin/locostor
CONFIG=/etc/locostor/config.json
HTTPS_TIMEOUT=10

say() { printf '\033[1;33m==>\033[0m %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() {
  printf '\033[1;31merror:\033[0m %s\n' "$*" >&2
  exit 1
}

has() { command -v "$1" >/dev/null 2>&1; }

fetch() { # url dest
  if has curl; then
    curl -fsSL -o "$2" "$1"
  elif has wget; then
    wget -qO "$2" "$1"
  else
    die "neither curl nor wget is installed"
  fi
}

# In a subshell: dash exits when a redirection of ":" fails.
tty_ok() { (: </dev/tty) 2>/dev/null; }

ask() { # prompt -> $REPLY
  tty_ok || die "no terminal for input - pass the container ID: ... | sh -s -- <ID>"
  printf '%s' "$1" >/dev/tty
  read -r REPLY </dev/tty
}

# ask_timeout seconds prompt -> $REPLY ("" when nothing was typed in time)
ask_timeout() {
  printf '%s' "$2" >/dev/tty
  # --foreground: otherwise the read is a background job and never gets input
  if ! REPLY=$(timeout --foreground "$1" sh -c 'IFS= read -r l </dev/tty && printf %s "$l"' 2>/dev/null); then
    REPLY=""
    printf '\n' >/dev/tty
  fi
}

ask_secret() { # prompt -> $REPLY
  printf '%s' "$1" >/dev/tty
  stty -echo </dev/tty
  read -r REPLY </dev/tty || true
  stty echo </dev/tty
  printf '\n' >/dev/tty
}

valid_user() { printf '%s' "$1" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$'; }
valid_domain() { printf '%s' "$1" | grep -Eq '^[A-Za-z0-9]([A-Za-z0-9-]{0,62}\.)+[A-Za-z]{2,63}$'; }

# ask_credentials -> ADMIN_USER, ADMIN_PW
ask_credentials() {
  say "Admin login for the web UI"
  while :; do
    ask "Username [admin]: "
    ADMIN_USER=${REPLY:-admin}
    valid_user "$ADMIN_USER" && break
    warn "letters, digits, '.', '_', '@' and '-' only"
  done
  while :; do
    ask_secret "Password (8+ characters): "
    ADMIN_PW=$REPLY
    ask_secret "Repeat password: "
    if [ "$ADMIN_PW" != "$REPLY" ]; then
      warn "passwords do not match"
    elif [ "${#ADMIN_PW}" -lt 8 ] || [ "${#ADMIN_PW}" -gt 72 ]; then
      warn "8 to 72 characters, please"
    else
      break
    fi
  done
}

# ask_https fresh|existing -> HTTPS_MODE ("" = keep current setting),
# DOMAIN, CERT, KEY. Continues with the default after HTTPS_TIMEOUT seconds.
ask_https() {
  HTTPS_MODE="" DOMAIN="" CERT="" KEY=""
  tty_ok || return 0
  if [ "$1" = fresh ]; then
    default="1" dtext="1"
  else
    default="" dtext="keep the current setting"
  fi
  say "How should the web UI be reached?"
  info "1) HTTP on port 8080 - e.g. behind a reverse proxy on another machine (default)"
  info "2) HTTPS on port 443 by LocoStor itself, self-signed certificate"
  info "3) HTTPS on port 443 by LocoStor itself, your own certificate files"
  info "4) Caddy in this container: Let's Encrypt for a public domain, else a local certificate"
  info "5) Nginx Proxy Manager in this container (Docker, admin UI on port 81)"
  ask_timeout "$HTTPS_TIMEOUT" "    Choice [1-5] - continues with $dtext in ${HTTPS_TIMEOUT}s: "
  case "$REPLY" in
    1 | 2 | 3 | 4 | 5) HTTPS_MODE=$REPLY ;;
    "") HTTPS_MODE=$default ;;
    *) warn "unknown choice '$REPLY' - using $dtext" && HTTPS_MODE=$default ;;
  esac
  case "$HTTPS_MODE" in
    3)
      while :; do
        ask "Certificate file (PEM, full chain): "
        CERT=$REPLY
        ask "Private key file (PEM): "
        KEY=$REPLY
        [ -r "$CERT" ] && [ -r "$KEY" ] && break
        warn "cannot read these files"
      done
      ;;
    4)
      while :; do
        ask "Public domain for Let's Encrypt (empty = local certificate): "
        DOMAIN=$REPLY
        [ -z "$DOMAIN" ] || valid_domain "$DOMAIN" && break
        warn "not a valid domain name"
      done
      ;;
  esac
}

# install_binary: download the latest release for this machine to $BIN and
# verify it against SHA256SUMS.
install_binary() {
  case "$(uname -m)" in
    x86_64) ARCH=amd64 ;;
    aarch64 | arm64) ARCH=arm64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
  say "Downloading LocoStor (linux/$ARCH)"
  dl=$(mktemp -d)
  URL="https://github.com/$REPO/releases/latest/download"
  fetch "$URL/locostor-linux-$ARCH" "$dl/locostor-linux-$ARCH"
  fetch "$URL/SHA256SUMS" "$dl/SHA256SUMS"
  if ! (cd "$dl" && grep " locostor-linux-$ARCH\$" SHA256SUMS | sha256sum -c --quiet -); then
    rm -rf "$dl"
    die "checksum mismatch"
  fi
  install -m 0755 "$dl/locostor-linux-$ARCH" "$BIN"
  rm -rf "$dl"
  info "installed $("$BIN" version) to $BIN"
}

# ---------------------------------------------------------------------------
# Inside the container
# ---------------------------------------------------------------------------

setup_caddy() {
  say "Configuring Caddy"
  if [ -n "$DOMAIN" ]; then
    printf '# Written by the LocoStor installer\n%s {\n\treverse_proxy 127.0.0.1:8080\n}\n' "$DOMAIN" >/etc/caddy/Caddyfile
  else
    printf '# Written by the LocoStor installer\nhttps:// {\n\ttls internal {\n\t\ton_demand\n\t}\n\treverse_proxy 127.0.0.1:8080\n}\n' >/etc/caddy/Caddyfile
  fi
  systemctl enable caddy >/dev/null 2>&1
  systemctl restart caddy
}

setup_npm() {
  say "Starting Nginx Proxy Manager"
  systemctl enable --now docker >/dev/null 2>&1 || true
  if ! docker info >/dev/null 2>&1; then
    warn "Docker does not run in this container. On the Proxmox host run: pct set <ID> -features nesting=1"
    warn "then restart the container and run this installer again."
    return 0
  fi
  if docker ps -a --format '{{.Names}}' | grep -qx nginx-proxy-manager; then
    docker start nginx-proxy-manager >/dev/null
    info "already installed"
    return 0
  fi
  mkdir -p /opt/nginx-proxy-manager/data /opt/nginx-proxy-manager/letsencrypt
  docker run -d --name nginx-proxy-manager --restart unless-stopped --network host \
    -v /opt/nginx-proxy-manager/data:/data \
    -v /opt/nginx-proxy-manager/letsencrypt:/etc/letsencrypt \
    jc21/nginx-proxy-manager:latest >/dev/null
}

apply_https() {
  case "$HTTPS_MODE" in
    "") ;;
    1) "$BIN" tls off -config "$CONFIG" -listen :8080 ;;
    2) "$BIN" tls self-signed -config "$CONFIG" ;;
    3) "$BIN" tls files "$CERT" "$KEY" -config "$CONFIG" ;;
    4)
      # Only Caddy talks to LocoStor; plain HTTP is not reachable from outside.
      "$BIN" tls off -config "$CONFIG" -listen 127.0.0.1:8080
      setup_caddy
      ;;
    5)
      "$BIN" tls off -config "$CONFIG" -listen :8080
      setup_npm
      ;;
  esac
}

print_url() {
  IP=$(hostname -I 2>/dev/null | awk '{print $1}')
  IP=${IP:-<container-ip>}
  case "$HTTPS_MODE" in
    4) say "Done. Open https://${DOMAIN:-$IP}" ;;
    5)
      say "Done. LocoStor: http://$IP:8080"
      info "Nginx Proxy Manager: http://$IP:81 - create the admin account there, then add a"
      info "proxy host for your domain pointing to 127.0.0.1:8080 and request a certificate."
      ;;
    *)
      port=$(sed -n 's/.*"listen": *"[^"]*:\([0-9]*\)".*/\1/p' "$CONFIG" 2>/dev/null)
      if grep -q '"tls_cert"' "$CONFIG" 2>/dev/null; then
        [ "$port" = 443 ] && port="" || port=":$port"
        say "Done. Open https://$IP$port"
        [ "$HTTPS_MODE" = 2 ] && info "The certificate is self-signed - confirm the browser warning once."
      else
        say "Done. Open http://$IP:${port:-8080}"
      fi
      ;;
  esac
}

install_container() {
  has apt-get || die "only Debian/Ubuntu (apt) is supported"
  case "$(uname -m)" in
    x86_64) ARCH=amd64 ;;
    aarch64 | arm64) ARCH=arm64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac

  FRESH=1
  grep -q '"password_hash"' "$CONFIG" 2>/dev/null && FRESH=""

  # --- all questions first, the rest runs unattended ---------------------
  if [ "${LOCOSTOR_HTTPS+set}" = set ]; then
    HTTPS_MODE=$LOCOSTOR_HTTPS DOMAIN=${LOCOSTOR_DOMAIN:-} CERT=${LOCOSTOR_CERT:-} KEY=${LOCOSTOR_KEY:-}
  else
    ask_https "$([ -n "$FRESH" ] && echo fresh || echo existing)"
  fi
  case "$HTTPS_MODE" in "" | 1 | 2 | 3 | 4 | 5) ;; *) die "LOCOSTOR_HTTPS must be 1-5" ;; esac
  [ -z "$DOMAIN" ] || valid_domain "$DOMAIN" || die "invalid domain: $DOMAIN"

  ADMIN_USER="" ADMIN_PW=""
  if [ -n "$FRESH" ]; then
    if [ -n "${LOCOSTOR_PW_STDIN:-}" ]; then
      IFS= read -r ADMIN_USER || true
      IFS= read -r ADMIN_PW || true
    elif tty_ok; then
      ask_credentials
    fi
  fi

  # --- packages ------------------------------------------------------------
  extra=""
  [ "$HTTPS_MODE" = 4 ] && extra="caddy"
  [ "$HTTPS_MODE" = 5 ] && extra="docker.io"
  say "Installing packages (samba, nfs-ganesha, smartmontools${extra:+, $extra})"
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  # acl: folder permissions for shares; smbclient: login test of SMB users
  # shellcheck disable=SC2086
  apt-get install -y -qq --no-install-recommends \
    samba smbclient acl nfs-ganesha nfs-ganesha-vfs smartmontools curl ca-certificates $extra >/dev/null </dev/null
  # WS-Discovery, so Windows 10/11 lists the server (not in every release).
  apt-get install -y -qq --no-install-recommends wsdd >/dev/null 2>&1 </dev/null || true

  install_binary

  # Shares with "guest ok" need guests mapped to the guest account.
  if [ -f /etc/samba/smb.conf ] && ! grep -qi '^[[:space:]]*map to guest' /etc/samba/smb.conf; then
    sed -i '/^\[global\]/a\   map to guest = bad user' /etc/samba/smb.conf
  fi

  say "Installing systemd service"
  cat >/etc/systemd/system/locostor.service <<'EOF'
[Unit]
Description=LocoStor storage management web UI
Documentation=https://github.com/Phydran6/LocoStor
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/locostor -config /etc/locostor/config.json
Restart=always
RestartSec=3
UMask=0077

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload

  if [ -n "$ADMIN_PW" ]; then
    printf '%s\n' "$ADMIN_PW" | "$BIN" passwd -config "$CONFIG" -user "$ADMIN_USER" >/dev/null 2>&1 ||
      die "could not save the admin login"
    info "admin login saved for user '$ADMIN_USER'"
  elif [ -n "$FRESH" ]; then
    warn "no terminal - a random password is printed to: journalctl -u locostor"
  fi

  apply_https

  systemctl enable --now smbd nfs-ganesha >/dev/null 2>&1 || true
  systemctl enable locostor >/dev/null 2>&1
  systemctl restart locostor

  if [ -z "${LOCOSTOR_HOST:-}" ] && ! ls /dev/sd? /dev/nvme? >/dev/null 2>&1; then
    warn "no disks are visible in this container, so SMART will be empty."
    info "Run the same one-liner on the Proxmox host to pass them through."
  fi
  print_url
}

# ---------------------------------------------------------------------------
# On the Proxmox VE host
# ---------------------------------------------------------------------------

AGENT_DIR=/var/lib/locostor-host     # on the host; holds the agent socket
AGENT_MP=/var/lib/locostor/host      # the same directory inside the container

# setup_host_agent installs (or updates) the agent that lets LocoStor show
# and edit this host's own SMB/NFS shares. It only listens on a Unix socket
# in $AGENT_DIR, which is bind-mounted into the container.
setup_host_agent() {
  install_binary
  # Folder permissions of host shares use POSIX ACLs.
  if ! command -v setfacl >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq acl >/dev/null 2>&1 </dev/null || true
  fi
  mkdir -p "$AGENT_DIR"
  chmod 700 "$AGENT_DIR"
  cat >/etc/systemd/system/locostor-host.service <<'EOF'
[Unit]
Description=LocoStor host agent (SMB/NFS shares of this host for the LocoStor container)
Documentation=https://github.com/Phydran6/LocoStor
After=network.target

[Service]
Type=simple
ExecStart=/usr/local/bin/locostor host-agent -socket /var/lib/locostor-host/agent.sock
Restart=always
RestartSec=3
UMask=0077

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable locostor-host >/dev/null 2>&1
  systemctl restart locostor-host
}

# pick prompt list -> $REPLY: choose one line of "value description" lines
# and return its value. The first line is the default.
pick() {
  count=$(printf '%s\n' "$2" | wc -l)
  if [ "$count" -eq 1 ]; then
    info "$1: $2"
    REPLY=${2%% *}
    return 0
  fi
  info "$1:"
  printf '%s\n' "$2" | awk '{ print "      " NR ") " $0 }'
  while :; do
    ask "    Choice [1]: "
    REPLY=${REPLY:-1}
    if is_number "$REPLY" 1 "$count"; then
      REPLY=$(printf '%s\n' "$2" | sed -n "${REPLY}p")
      REPLY=${REPLY%% *}
      return 0
    fi
    warn "please enter a number from 1 to $count"
  done
}

is_number() { # value min max
  case "$1" in '' | 0?* | *[!0-9]* | ??????????*) return 1 ;; esac
  [ "$1" -ge "$2" ] && [ "$1" -le "$3" ]
}

ask_number() { # prompt default min max -> $REPLY
  while :; do
    ask "    $1 [$2]: "
    REPLY=${REPLY:-$2}
    is_number "$REPLY" "$3" "$4" && return 0
    warn "please enter a number from $3 to $4"
  done
}

valid_hostname() { printf '%s' "$1" | grep -Eq '^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$'; }
valid_ipv4() {
  printf '%s' "$1" | awk -F. 'NF != 4 { exit 1 }
    { for (i = 1; i <= 4; i++) if ($i !~ /^[0-9][0-9]?[0-9]?$/ || $i > 255) exit 1; ok = 1 }
    END { exit !ok }'
}
valid_cidr() {
  case "$1" in */*) valid_ipv4 "${1%/*}" && is_number "${1#*/}" 1 32 ;; *) return 1 ;; esac
}

# valid_data_path: a host directory that can be mounted at the same path in
# the container without hiding the container's own system directories.
valid_data_path() {
  case "$1" in
    / | *//* | */. | */./* | */.. | */../*) return 1 ;;
    /bin | /boot | /dev | /etc | /home | /lib* | /media | /mnt | /opt | /proc | /root | /run | /sbin | /srv | /sys | /tmp | /usr | /var | /var/lib | /var/log) return 1 ;;
    /bin/* | /boot/* | /dev/* | /etc/* | /proc/* | /root/* | /run/* | /sbin/* | /sys/* | /usr/*) return 1 ;;
  esac
  printf '%s' "$1" | grep -Eq '^/[A-Za-z0-9._/@+-]+$' && [ -d "$1" ]
}

# ask_paths: let the user add host directories to $MOUNTS
ask_paths() {
  found=$(findmnt -rn -t ext3,ext4,xfs,btrfs,zfs,fuse.mergerfs,nfs,nfs4,cifs -o TARGET,FSTYPE,SIZE 2>/dev/null |
    awk '$1 != "/" && $1 !~ /^\/(boot|etc|run|usr|var)(\/|$)/ && $1 !~ /^\/rpool(\/ROOT.*|\/data)?$/ && $1 !~ /\/(subvol|basevol)-[0-9]+-/' || true)
  if [ -n "$found" ]; then
    info "Mounted file systems on this host:"
    printf '%s\n' "$found" | sed 's/^/      /'
  fi
  [ -n "$MOUNTS" ] && info "Already selected (RAID): $(echo $MOUNTS)"
  while :; do
    ask "    ${MOUNTS:+More }host paths to share, separated by spaces (empty = none): "
    bad=""
    for mp in $REPLY; do
      [ "$mp" = / ] || mp=${mp%/}
      valid_data_path "$mp" || bad="$bad $mp"
    done
    [ -z "$bad" ] && break
    warn "not an existing data directory:$bad"
  done
  for mp in $REPLY; do MOUNTS="$MOUNTS ${mp%/}"; done
  MOUNTS=$(printf '%s\n' $MOUNTS | awk 'NF && !seen[$0]++')
}

# ask_smart_disks: offer the physical disks that are not part of a RAID
ask_smart_disks() {
  others=""
  for name in $(lsblk -dn -o NAME 2>/dev/null | grep -E '^(sd[a-z]+|nvme[0-9]+n[0-9]+)$'); do
    printf '%s\n' $DEVS | grep -qx "/dev/$name" || others="$others /dev/$name"
  done
  [ -n "$others" ] || return 0
  info "Disks outside of a RAID array:"
  # shellcheck disable=SC2086
  lsblk -dn -o PATH,SIZE,MODEL $others 2>/dev/null | sed 's/^/      /'
  ask "    Pass these through as well, to monitor their health (SMART)? [y/N] "
  case "$REPLY" in y* | Y* | j* | J*) DEVS="$DEVS $others" ;; esac
}

# list_storages content: active storages as "name (type, free space)"
list_storages() {
  pvesm status -content "$1" 2>/dev/null |
    awk 'NR > 1 && $3 == "active" { printf "%s (%s, %.0f GB free)\n", $1, $2, $6 / 1048576 }'
}

# disabled_storages content: switched-off storages that would allow it.
# "pvesm status -content" leaves them out, so read the configuration.
disabled_storages() {
  awk -v want="$1" '
    function flush() { if (id != "" && off && allowed) print id }
    /^[a-z]+:/ { flush(); id = $2; off = allowed = 0; next }
    $1 == "disable" { off = ($2 != "0") }
    $1 == "content" {
      n = split($2, types, ",")
      for (i = 1; i <= n; i++) if (types[i] == want) allowed = 1
    }
    END { flush() }' "${STORAGE_CFG:-/etc/pve/storage.cfg}" 2>/dev/null
}

# need_storage content label: stop with the actual reason if none is usable
need_storage() {
  [ -z "$(list_storages "$1")" ] || return 0
  off=$(disabled_storages "$1" | head -n 1)
  [ -z "$off" ] || die "storage '$off' allows $2 but is disabled - tick 'Enable' under Datacenter -> Storage -> $off, or run: pvesm set $off --disable 0"
  down=$(pvesm status -content "$1" 2>/dev/null | awk 'NR > 1 && $3 == "inactive" { print $1; exit }')
  [ -z "$down" ] || die "storage '$down' allows $2 but is not active - check it with: pvesm status"
  die "no storage allows $2 (Datacenter -> Storage -> Edit -> Content)"
}

# list_templates: newest Debian (12+) and Ubuntu LTS templates, downloaded or
# available, Debian first
list_templates() {
  {
    pveam available -section system 2>/dev/null | awk '{ print $2 }'
    for st in $(list_storages vztmpl | awk '{ print $1 }'); do
      pveam list "$st" 2>/dev/null | awk '{ print $1 }' | sed -n 's|^.*:vztmpl/||p'
    done
  } | grep -E '^(debian-(1[2-9]|[2-9][0-9])|ubuntu-(2[2468]|[3-9][02468])\.04)-standard_.*_amd64\.tar\.' |
    sort -Vru | awk -F- '{ key = $1 "-" $2 } !seen[key]++' | sort -s -t- -k1,1
}

# ask_new_container: all settings of the container to create -> CT, CT_*
ask_new_container() {
  tty_ok || die "no terminal for input - creating a container needs answers"
  [ "$(uname -m)" = x86_64 ] || die "creating a container is only supported on x86_64 - create one yourself and pass its ID"
  need_storage vztmpl "container templates"
  need_storage rootdir "containers"
  say "New container (press Enter to accept the value in brackets)"
  next=$(pvesh get /cluster/nextid 2>/dev/null | tr -cd '0-9')
  while :; do
    ask_number "Container ID" "${next:-100}" 100 999999999
    CT=$REPLY
    pvesh get /cluster/nextid -vmid "$CT" >/dev/null 2>&1 && break
    warn "ID $CT is already in use"
  done
  while :; do
    ask "    Host name [locostor]: "
    CT_NAME=${REPLY:-locostor}
    valid_hostname "$CT_NAME" && break
    warn "letters, digits and '-' only"
  done
  while :; do
    ask_secret "    root password for the console (empty = none, 'pct enter $CT' always works): "
    CT_ROOTPW=$REPLY
    [ -n "$CT_ROOTPW" ] || break
    ask_secret "    Repeat password: "
    if [ "$CT_ROOTPW" != "$REPLY" ]; then
      warn "passwords do not match"
    elif [ "${#CT_ROOTPW}" -lt 8 ]; then
      warn "8 characters or more, please"
    else
      break
    fi
  done

  info "Looking up templates ..."
  pveam update >/dev/null 2>&1 || warn "could not update the template list"
  list=$(list_templates)
  [ -n "$list" ] || die "no Debian or Ubuntu template found - check the host's internet connection"
  pick "Template" "$list"
  CT_TEMPLATE=$REPLY
  # Use the template where it already is, else download it.
  CT_TEMPLATE_VOL=""
  list=$(list_storages vztmpl)
  for st in $(printf '%s\n' "$list" | awk '{ print $1 }'); do
    if pveam list "$st" 2>/dev/null | awk '{ print $1 }' | grep -Fqx "$st:vztmpl/$CT_TEMPLATE"; then
      CT_TEMPLATE_VOL="$st:vztmpl/$CT_TEMPLATE"
      break
    fi
  done
  CT_TEMPLATE_STORAGE=""
  if [ -z "$CT_TEMPLATE_VOL" ]; then
    pick "Storage for the template" "$list"
    CT_TEMPLATE_STORAGE=$REPLY
    CT_TEMPLATE_VOL="$REPLY:vztmpl/$CT_TEMPLATE"
  fi

  list=$(list_storages rootdir)
  pick "Storage for the container" "$list"
  CT_STORAGE=$REPLY
  ask_number "Disk size in GB (system only, your data stays on the host)" 8 4 1000
  CT_DISK=$REPLY
  ask_number "CPU cores" 1 1 "$(nproc)"
  CT_CORES=$REPLY
  ask_number "Memory in MB" 1024 512 1048576
  CT_MEMORY=$REPLY

  list=$(for br in /sys/class/net/*; do
    name=${br##*/}
    case "$name" in fwbr* | docker* | br-*) continue ;; esac
    case "$name" in vmbr*) echo "$name" && continue ;; esac
    if [ -d "$br/bridge" ]; then echo "$name"; fi
  done)
  [ -n "$list" ] || die "no network bridge (vmbr0) found on this host"
  pick "Network bridge" "$list"
  CT_NET="name=eth0,bridge=$REPLY"
  while :; do
    ask "    VLAN tag (empty = none): "
    [ -z "$REPLY" ] && break
    is_number "$REPLY" 1 4094 && CT_NET="$CT_NET,tag=$REPLY" && break
    warn "please enter a number from 1 to 4094"
  done
  while :; do
    ask "    IPv4 address with prefix, e.g. 192.168.1.50/24 (empty = DHCP): "
    [ -z "$REPLY" ] || valid_cidr "$REPLY" && break
    warn "not a valid address - the prefix (e.g. /24) is required"
  done
  CT_DNS=""
  if [ -z "$REPLY" ]; then
    CT_NET="$CT_NET,ip=dhcp"
  else
    CT_NET="$CT_NET,ip=$REPLY"
    gw=$(ip -4 route show default 2>/dev/null | awk '{ print $3; exit }')
    while :; do
      ask "    Gateway${gw:+ [$gw]}: "
      REPLY=${REPLY:-$gw}
      valid_ipv4 "$REPLY" && break
      warn "not a valid IPv4 address"
    done
    CT_NET="$CT_NET,gw=$REPLY"
    while :; do
      ask "    DNS server (empty = same as this host): "
      [ -z "$REPLY" ] || valid_ipv4 "$REPLY" && break
      warn "not a valid IPv4 address"
    done
    CT_DNS=$REPLY
  fi
}

create_container() {
  if [ -n "$CT_TEMPLATE_STORAGE" ]; then
    say "Downloading $CT_TEMPLATE"
    pveam download "$CT_TEMPLATE_STORAGE" "$CT_TEMPLATE" >/dev/null || die "could not download the template"
  fi
  say "Creating container $CT"
  # Nesting: systemd in Debian 13 and newer needs it to start its services.
  set -- -hostname "$CT_NAME" -unprivileged 0 -features nesting=1 -onboot 1 -timezone host \
    -cores "$CT_CORES" -memory "$CT_MEMORY" -swap 512 -rootfs "$CT_STORAGE:$CT_DISK" -net0 "$CT_NET"
  [ -n "$CT_DNS" ] && set -- "$@" -nameserver "$CT_DNS"
  pct create "$CT" "$CT_TEMPLATE_VOL" "$@" >/dev/null </dev/null || die "could not create container $CT"
}

# next_index <prefix> <conf>: first unused mpN / devN key
next_index() {
  i=0
  while grep -q "^$1$i:" "$2"; do i=$((i + 1)); done
  echo "$i"
}

ct_exec() {
  id=$1
  shift
  pct exec "$id" -- "$@"
}

install_host() {
  CT=${1:-}
  if [ -z "$CT" ]; then
    list=$(pct list)
    if [ -n "$list" ]; then
      say "Containers on this host"
      printf '%s\n' "$list"
      ask "ID of an existing container, or Enter to create a new one: "
      CT=$REPLY
    fi
    CT=${CT:-new}
  fi
  main_conf() { sed '/^\[/,$d' "$CONF"; } # without snapshot sections
  NEW=""
  if [ "$CT" = new ]; then
    NEW=1
    ask_new_container
    CONF=$(mktemp) # nothing is configured yet; replaced after pct create
  else
    case "$CT" in *[!0-9]*) die "invalid container ID: $CT" ;; esac
    CONF=/etc/pve/lxc/$CT.conf
    [ -f "$CONF" ] || die "container $CT does not exist"
    main_conf | grep -q '^unprivileged: *1' &&
      die "container $CT is unprivileged. LocoStor needs direct disk access - run this again and let it create a new container."
    case "$(main_conf | sed -n 's/^ostype: *//p')" in
      debian | ubuntu) ;;
      *) die "container $CT must run Debian or Ubuntu" ;;
    esac
  fi

  # --- detect what to pass through --------------------------------------
  MOUNTS=""
  DEVS=""
  for md in $(awk '/^md[0-9]+ : active/ {print $1}' /proc/mdstat 2>/dev/null); do
    DEVS="$DEVS /dev/$md"
    for mp in $(findmnt -rn -S "/dev/$md" -o TARGET 2>/dev/null); do
      MOUNTS="$MOUNTS $mp"
    done
    for slave in /sys/block/"$md"/slaves/*; do
      [ -e "$slave" ] || continue
      name=$(basename "$slave")
      parent=$(lsblk -no PKNAME "/dev/$name" 2>/dev/null | head -n1)
      DEVS="$DEVS /dev/${parent:-$name}"
    done
  done
  DEVS=$(printf '%s\n' $DEVS | awk 'NF && !seen[$0]++')
  MOUNTS=$(printf '%s\n' $MOUNTS | awk 'NF && !seen[$0]++')

  if [ -n "$NEW" ] || [ -z "$MOUNTS" ]; then
    say "Storage to share"
    [ -n "$MOUNTS" ] || info "No mounted mdadm array found on this host."
    ask_paths
  fi
  [ -n "$NEW" ] && ask_smart_disks
  for mp in $MOUNTS; do
    case "$mp" in /*) ;; *) die "$mp is not an absolute path" ;; esac
    [ -d "$mp" ] || die "$mp does not exist on the host"
  done

  # --- HTTPS (asked now, so container features can change with the rest) --
  RUNNING=""
  [ -z "$NEW" ] && pct status "$CT" | grep -q running && RUNNING=1
  FRESH=1
  [ -n "$RUNNING" ] && ct_exec "$CT" grep -q '"password_hash"' "$CONFIG" 2>/dev/null && FRESH=""
  ask_https "$([ -n "$FRESH" ] && echo fresh || echo existing)"
  if [ "$HTTPS_MODE" = 3 ]; then
    # The files are on the host; they are copied into the container.
    HOST_CERT=$CERT HOST_KEY=$KEY
    CERT=/etc/locostor/custom.crt KEY=/etc/locostor/custom.key
  fi
  ADMIN_USER="" ADMIN_PW=""
  [ -n "$NEW" ] && ask_credentials

  # --- plan ----------------------------------------------------------------
  NEW_MOUNTS=""
  for mp in $MOUNTS; do
    grep -Eq "^mp[0-9]+:.*[ ,]mp=$mp(,|$)" "$CONF" || NEW_MOUNTS="$NEW_MOUNTS $mp"
  done
  NEW_DEVS=""
  for dev in $DEVS; do
    grep -Eq "^dev[0-9]+: *(path=)?$dev(,|$)" "$CONF" || NEW_DEVS="$NEW_DEVS $dev"
  done
  NEED_CAP=1
  main_conf | grep -q '^lxc.cap.drop: *$' && NEED_CAP=""
  FEATURES=$(main_conf | sed -n 's/^features: *//p')
  NEED_NESTING=""
  if [ -z "$NEW" ] && [ "$HTTPS_MODE" = 5 ] && ! printf '%s' "$FEATURES" | grep -q 'nesting=1'; then
    NEED_NESTING=1
  fi
  NEED_AGENT=""
  grep -Eq "^mp[0-9]+:.*[ ,]mp=$AGENT_MP(,|$)" "$CONF" || NEED_AGENT=1

  if [ -n "$NEW" ]; then
    say "New container $CT ($CT_NAME)"
    info "system $CT_TEMPLATE"
    info "size   $CT_CORES core(s), $CT_MEMORY MB memory, $CT_DISK GB disk on $CT_STORAGE"
    info "net    $CT_NET${CT_DNS:+, DNS $CT_DNS}"
    info "type   privileged with nesting, starts when the host boots"
  else
    say "Container $CT ($(main_conf | sed -n 's/^hostname: *//p'))"
  fi
  if [ -n "$NEW_MOUNTS$NEW_DEVS$NEED_CAP$NEED_NESTING$NEED_AGENT" ]; then
    for mp in $NEW_MOUNTS; do info "mount  $mp -> $mp"; done
    for dev in $NEW_DEVS; do info "disk   $dev (for RAID status and SMART)"; done
    [ -n "$NEED_CAP" ] && info "allow  raw disk access (CAP_SYS_RAWIO, needed by smartctl)"
    [ -n "$NEED_NESTING" ] && info "enable nesting (needed by Docker for Nginx Proxy Manager)"
    if [ -n "$NEED_AGENT" ]; then
      info "agent  install the LocoStor host agent, so the web UI can show and edit this"
      info "       host's SMB/NFS shares in place (they stay manageable on the host as before)"
    fi
    [ -n "$RUNNING" ] && info "The container will be restarted."
    ask "Apply these changes? [Y/n] "
    case "$REPLY" in n* | N*)
      [ -n "$NEW" ] && rm -f "$CONF"
      die "aborted - nothing was changed"
      ;;
    esac

    if [ -n "$RUNNING" ]; then
      say "Stopping container $CT"
      pct shutdown "$CT" --timeout 60 || pct stop "$CT"
    fi
    if [ -n "$NEW" ]; then
      rm -f "$CONF"
      create_container
      CONF=/etc/pve/lxc/$CT.conf
    fi
    for mp in $NEW_MOUNTS; do
      pct set "$CT" "-mp$(next_index mp "$CONF")" "$mp,mp=$mp"
    done
    for dev in $NEW_DEVS; do
      pct set "$CT" "-dev$(next_index dev "$CONF")" "$dev" ||
        die "could not pass $dev through (needs Proxmox VE 8.1 or newer)"
    done
    if [ -n "$NEED_NESTING" ]; then
      pct set "$CT" -features "${FEATURES:+$FEATURES,}nesting=1"
    fi
    if [ -n "$NEED_AGENT" ]; then
      mkdir -p "$AGENT_DIR"
      chmod 700 "$AGENT_DIR"
      pct set "$CT" "-mp$(next_index mp "$CONF")" "$AGENT_DIR,mp=$AGENT_MP"
    fi
    if [ -n "$NEED_CAP" ]; then
      # Raw lxc.* keys must go before the first [snapshot] section.
      tmp=$(mktemp)
      awk 'BEGIN { add = "lxc.cap.drop:\nlxc.cap.drop: mac_admin mac_override sys_time sys_module" }
        /^\[/ && !done { print add; done = 1 }
        { print }
        END { if (!done) print add }' "$CONF" >"$tmp"
      cat "$tmp" >"$CONF"
      rm -f "$tmp"
    fi
  else
    info "already set up"
  fi

  # Install or update the host agent on every run.
  say "Installing the LocoStor host agent"
  setup_host_agent

  if ! pct status "$CT" | grep -q running; then
    say "Starting container $CT"
    pct start "$CT"
  fi
  say "Waiting for the network in container $CT"
  n=0
  until ct_exec "$CT" sh -c 'ip -4 route | grep -q default' 2>/dev/null; do
    n=$((n + 1))
    [ "$n" -lt 60 ] || die "container $CT has no network"
    sleep 1
  done

  if [ -n "$NEW" ] && [ -n "$CT_ROOTPW" ]; then
    printf 'root:%s\n' "$CT_ROOTPW" | ct_exec "$CT" chpasswd || warn "could not set the root password"
  fi

  # --- credentials, then the unattended install inside --------------------
  FRESH=1
  ct_exec "$CT" grep -q '"password_hash"' "$CONFIG" 2>/dev/null && FRESH=""
  if [ -n "$FRESH" ] && [ -z "$ADMIN_PW" ]; then
    if tty_ok; then
      ask_credentials
    else
      warn "no terminal - a random password is printed to: pct exec $CT -- journalctl -u locostor"
    fi
  fi

  tmp=$(mktemp)
  fetch "$RAW/scripts/install.sh" "$tmp"
  pct push "$CT" "$tmp" /root/locostor-install.sh
  rm -f "$tmp"
  if [ "$HTTPS_MODE" = 3 ]; then
    ct_exec "$CT" mkdir -p /etc/locostor
    pct push "$CT" "$HOST_CERT" "$CERT" --perms 0644
    pct push "$CT" "$HOST_KEY" "$KEY" --perms 0600
  fi

  set -- env LOCOSTOR_HOST=1 LOCOSTOR_HTTPS="$HTTPS_MODE" LOCOSTOR_DOMAIN="$DOMAIN" LOCOSTOR_CERT="$CERT" LOCOSTOR_KEY="$KEY"
  if [ -n "$ADMIN_PW" ]; then
    printf '%s\n%s\n' "$ADMIN_USER" "$ADMIN_PW" | ct_exec "$CT" "$@" LOCOSTOR_PW_STDIN=1 sh /root/locostor-install.sh
  else
    ct_exec "$CT" "$@" sh /root/locostor-install.sh </dev/null
  fi
  ct_exec "$CT" rm -f /root/locostor-install.sh
}

# ---------------------------------------------------------------------------

[ "$(id -u)" -eq 0 ] || die "please run as root"

if has pct && [ -d /etc/pve ]; then
  install_host "$@"
else
  install_container
fi
