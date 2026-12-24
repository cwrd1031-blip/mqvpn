#!/usr/bin/env bash
# install-mqvpn.sh — install an mqvpn VPN server with the mqvpn-admin web page
# (status, connections, device sign-in) on Ubuntu/Debian.
#
#   curl -fsSL https://raw.githubusercontent.com/cwrd1031-blip/mqvpn/wifi-only/admin/install-mqvpn.sh -o install-mqvpn.sh
#   sudo bash install-mqvpn.sh            # asks the questions, then installs
#   sudo bash install-mqvpn.sh update     # newer mqvpn-admin (and mqvpn), keeps everything
#   sudo bash install-mqvpn.sh --uninstall
#
# Run it again after a failure: it continues at the step that failed.
set -Eeuo pipefail

ADMIN_VERSION="${ADMIN_VERSION:-0.1.4}"
MQVPN_VERSION="${MQVPN_VERSION:-0.25.0}"
FORK_REPO="cwrd1031-blip/mqvpn"
UPSTREAM_REPO="mqvpn/mqvpn"

STATE_DIR=/var/lib/mqvpn-installer
ANSWERS=$STATE_DIR/answers.env
DONE=$STATE_DIR/done
ADMIN_ETC=/etc/mqvpn-admin
ADMIN_CFG=$ADMIN_ETC/config.json
ADMIN_DATA=/var/lib/mqvpn-admin
ADMIN_BIN=/usr/local/bin/mqvpn-admin
ADMIN_UNIT=/etc/systemd/system/mqvpn-admin.service
DIRECT_BIN=/usr/local/sbin/mqvpn-direct
DIRECT_CONF=$ADMIN_ETC/direct.conf
DIRECT_UNIT=/etc/systemd/system/mqvpn-direct.service
SERVER_CONF=/etc/mqvpn/server.conf
INFO_FILE=/root/mqvpn-install-info.txt
CONTROL_ADDR=127.0.0.1:9090

# ---------- output ----------
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
    C_B=$'\e[1m'; C_G=$'\e[32m'; C_Y=$'\e[33m'; C_R=$'\e[31m'; C_C=$'\e[36m'; C_0=$'\e[0m'
else
    C_B=; C_G=; C_Y=; C_R=; C_C=; C_0=
fi
say()  { echo "${C_C}==>${C_0} $*"; }
ok()   { echo "${C_G}[ok]${C_0} $*"; }
warn() { echo "${C_Y}[!]${C_0} $*" >&2; }
die()  { echo "${C_R}[x]${C_0} $*" >&2; exit 1; }

usage() {
    cat <<EOF
Usage: sudo bash install-mqvpn.sh [options]
       sudo bash install-mqvpn.sh update
       sudo bash install-mqvpn.sh --uninstall | --purge

Installs mqvpn-server ${MQVPN_VERSION} and mqvpn-admin ${ADMIN_VERSION}. Every question can be
answered in advance with an option; the others are asked.

  --host NAME          domain name for links and HTTPS ("" = use the public IP)
  --ip ADDR            public IPv4 address (default: detected)
  --nat | --no-nat     behind a router with port forwarding (default: yes)
  --internal-ip ADDR   this machine's address on the router's network
  --direct | --no-direct   behind a router: VPN devices that call the public address reach
                       this machine directly, not through the router (asked; default: yes)
  --fec | --no-fec     experimental: repair data for downloads (server scheduler backup_fec);
                       only for clients that use backup_fec too, slower downloads for all
                       others (asked; default: no, or what server.conf already has). Not
                       needed for the app's own error correction of uploads
  --port N             VPN port, UDP (default 443)
  --web-port N         web port, TCP (default 443)
  --behind-proxy       run the web page behind an existing web server (nginx)
  --base-path PATH     URL path when behind a web server, e.g. /vpn
  --subnet CIDR        VPN subnet (default 10.0.0.0/24)
  --admin-user NAME    admin username (default admin)
  --admin-password PW  admin password (default: random, printed at the end)
  --enroll | --no-enroll   device sign-in with a shared account (default: on)
  --enroll-user NAME   shared account username (default user)
  --enroll-password PW shared account password (default: random)
  --approval | --no-approval   new devices wait for approval (default: no)
  --enroll-limit N     new devices per day, 0 = no limit (default 10)
  --email ADDR         e-mail for Let's Encrypt ("" = none)
  --admin-binary FILE  use this mqvpn-admin binary instead of downloading it; it is kept by
                       later runs and by update ("release" = back to the published one)
  --from N             run again from step N
  --restart            forget the saved answers and progress, ask everything again
  -y, --yes            do not ask "Proceed with installation?"
  -h, --help           this help
EOF
}

# ---------- prompts ----------
# Without a terminal (e.g. run by another script) every question takes its default.
have_tty() { { : </dev/tty; } 2>/dev/null; }
read_tty() { # read_tty VAR "prompt" [-s]
    local __v=$1 __p=$2 __s=${3:-}
    if ! have_tty; then printf -v "$__v" '%s' ""; echo "$__p(no terminal: default)"; return 0; fi
    # shellcheck disable=SC2229
    read -r $__s -p "$__p" "$__v" </dev/tty || die "no answer"
}
ask() { # ask VAR "Prompt" default
    local __var=$1 __prompt=$2 __def=${3:-} __ans
    if [ -n "${!__var:-}" ]; then return 0; fi
    read_tty __ans "${C_B}${__prompt}${C_0}${__def:+ [${__def}]}: "
    printf -v "$__var" '%s' "${__ans:-$__def}"
}
ask_secret() { # ask_secret VAR "Prompt"  (Enter = random)
    local __var=$1 __prompt=$2 __a __b
    if [ -n "${!__var:-}" ]; then return 0; fi
    read_tty __a "${C_B}${__prompt}${C_0} [Enter = random]: " -s
    have_tty && echo
    if [ -z "$__a" ]; then
        __a=$(openssl rand -base64 18 | tr -d '/+=' | cut -c1-16)
        printf -v "${__var}_GENERATED" '%s' 1
    else
        read_tty __b "${C_B}Again${C_0}: " -s
        echo
        [ "$__a" = "$__b" ] || die "The two passwords are different."
    fi
    printf -v "$__var" '%s' "$__a"
}
yesno() { # yesno VAR "Prompt" y|n
    local __var=$1 __prompt=$2 __def=$3 __ans __hint
    if [ -n "${!__var:-}" ]; then return 0; fi
    if [ "$__def" = y ]; then __hint="(Y/n)"; else __hint="(y/N)"; fi
    read_tty __ans "${C_B}${__prompt}${C_0} ${__hint}: "
    __ans=${__ans:-$__def}
    case "${__ans,,}" in
        y|yes) printf -v "$__var" yes ;;
        n|no)  printf -v "$__var" no ;;
        *) die "Answer y or n." ;;
    esac
}

# ---------- checks ----------
valid_port() { [[ "$1" =~ ^[0-9]{1,5}$ ]] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]; }
valid_ipv4() {
    local o
    [[ "$1" =~ ^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$ ]] || return 1
    for o in "${BASH_REMATCH[@]:1:4}"; do (( 10#$o <= 255 )) || return 1; done
}
valid_fqdn() { [[ "$1" =~ ^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$ ]]; }
valid_subnet() {
    [[ "$1" =~ ^([0-9.]+)/([0-9]{1,2})$ ]] || return 1
    local addr=${BASH_REMATCH[1]} bits=$((10#${BASH_REMATCH[2]}))
    valid_ipv4 "$addr" && (( bits >= 16 && bits <= 30 ))
}
valid_name() { [[ "$1" =~ ^[A-Za-z0-9._@-]{1,64}$ ]]; }
valid_email() { [[ "$1" =~ ^[^@[:space:]]+@[^@[:space:]]+\.[^@[:space:]]+$ ]]; }
valid_base() { [[ "$1" =~ ^/[A-Za-z0-9._~/-]*$ ]] && [[ "$1" != *//* ]]; }

detect_ip() {
    local ip u
    for u in https://api.ipify.org https://ifconfig.me/ip https://ipv4.icanhazip.com; do
        ip=$(curl -4 -fsS --max-time 5 "$u" 2>/dev/null | tr -d '[:space:]') || true
        if valid_ipv4 "$ip"; then echo "$ip"; return 0; fi
    done
    return 1
}
detect_internal_ip() {
    ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -1
}

# ---------- answers ----------
ANSWER_VARS=(HOST PUBLIC_IP NAT INTERNAL_IP VPN_PORT WEB_PORT BEHIND_PROXY BASE_PATH SUBNET
             ADMIN_USER ADMIN_PASSWORD ADMIN_PASSWORD_GENERATED ENROLL ENROLL_USER ENROLL_PASSWORD
             ENROLL_PASSWORD_GENERATED APPROVAL ENROLL_LIMIT ACME_EMAIL DIRECT FEC FEC_DONE ADMIN_CUSTOM)

save_answers() {
    mkdir -p "$STATE_DIR"
    chmod 700 "$STATE_DIR"
    ( umask 077
      : > "$ANSWERS.tmp"
      for v in "${ANSWER_VARS[@]}"; do printf '%s=%q\n' "$v" "${!v:-}" >> "$ANSWERS.tmp"; done
      mv "$ANSWERS.tmp" "$ANSWERS" )
}

load_answers() {
    # Values given as options win over saved ones.
    local v
    declare -A given=()
    for v in "${ANSWER_VARS[@]}"; do [ -n "${!v:-}" ] && given[$v]=${!v}; done
    # shellcheck disable=SC1090
    . "$ANSWERS"
    for v in "${!given[@]}"; do printf -v "$v" '%s' "${given[$v]}"; done
}

ask_direct() {
    # The public address is this machine's own: there is no router to go around.
    if [ "$PUBLIC_IP" = "$INTERNAL_IP" ]; then DIRECT=no; return 0; fi
    if [ -z "${DIRECT:-}" ]; then
        echo "  VPN devices that call the public address $PUBLIC_IP would go out to the router and"
        echo "  back in (NAT loopback: slow, and many routers cannot do it). A direct path hands"
        echo "  those packets straight to this machine."
        echo "  Note: VPN devices that call the public address then reach only this server, on every"
        echo "  port. Ports that the router forwards to another machine (for example a camera"
        echo "  recorder), or to a different port number, will not work for them: answer n if they"
        echo "  need those. If the router forwards ports only to this server, nothing is lost."
    fi
    yesno DIRECT "Add the direct path for VPN devices?" y
}

ask_fec() {
    # The default is what server.conf says now, so Enter (or no terminal) changes nothing.
    local def=n
    if [ "$(conf_scheduler)" = backup_fec ]; then def=y; fi
    if [ -z "${FEC:-}" ]; then
        echo "  FEC (experimental) sends repair data along with downloads, so a device can rebuild"
        echo "  lost packets by itself. It works only for clients that use the scheduler backup_fec"
        echo "  too. The mqvpn Wi-Fi app does not: its own \"Error correction\" switch protects what"
        echo "  the phone sends, and a server package from this branch's server-v... releases accepts"
        echo "  that without this setting. With this setting on, every device pays: downloads no"
        echo "  longer add up Wi-Fi and 4G, and the app's choice of how to split the traffic is"
        echo "  ignored for downloads."
    fi
    yesno FEC "Use FEC on the VPN?" "$def"
}

ask_all() {
    local existing_host=""
    if [ -f "$ADMIN_CFG" ]; then
        existing_host=$(sed -n 's/^[[:space:]]*"host":[[:space:]]*"\([^"]*\)".*/\1/p' "$ADMIN_CFG" | head -1)
    fi
    say "A few questions. Press Enter to keep the value in [brackets]."
    local def_host=""
    if [ -n "$existing_host" ] && ! valid_ipv4 "$existing_host"; then def_host=$existing_host; fi
    if [ -z "${HOST+x}" ]; then
        HOST=
        read_tty HOST "${C_B}Domain name for this server (leave empty to use the IP address)${C_0}${def_host:+ [${def_host}]}: "
        HOST=${HOST:-$def_host}
    fi
    HOST=${HOST,,}
    if [ -n "$HOST" ] && ! valid_fqdn "$HOST"; then die "Not a valid domain name: $HOST"; fi

    if [ -z "${PUBLIC_IP:-}" ]; then
        say "Detecting the public IP address..."
        local d; d=$(detect_ip || true)
        ask PUBLIC_IP "Public IPv4 address" "$d"
    fi
    valid_ipv4 "$PUBLIC_IP" || die "Not an IPv4 address: $PUBLIC_IP"

    yesno NAT "Behind a router / port forwarding?" y
    if [ "$NAT" = yes ]; then
        ask INTERNAL_IP "This machine's address on the router's network" "$(detect_internal_ip)"
        valid_ipv4 "$INTERNAL_IP" || die "Not an IPv4 address: $INTERNAL_IP"
        # Without a terminal and without --direct nothing is added.
        have_tty || DIRECT=${DIRECT:-no}
        ask_direct
    else
        INTERNAL_IP=
        DIRECT=no
    fi

    ask VPN_PORT "VPN port (UDP)" 443
    valid_port "$VPN_PORT" || die "The port must be 1-65535: $VPN_PORT"

    yesno BEHIND_PROXY "Run the web page behind an existing web server (nginx, e.g. Strix)?" n
    if [ "$BEHIND_PROXY" = yes ]; then
        ask WEB_PORT "Local port for the web page (the web server forwards to 127.0.0.1:PORT)" 8088
        ask BASE_PATH "URL path on that web server" /vpn
        BASE_PATH="/${BASE_PATH#/}"; BASE_PATH="${BASE_PATH%/}"; BASE_PATH=${BASE_PATH:-/}
        valid_base "$BASE_PATH" || die "Not a valid path: $BASE_PATH"
    else
        ask WEB_PORT "Web port (HTTPS, TCP)" 443
        BASE_PATH=/
    fi
    valid_port "$WEB_PORT" || die "The port must be 1-65535: $WEB_PORT"

    ask_fec

    ask SUBNET "VPN subnet" 10.0.0.0/24
    valid_subnet "$SUBNET" || die "Not an IPv4 subnet from /16 to /30: $SUBNET"

    ask ADMIN_USER "Admin username" admin
    valid_name "$ADMIN_USER" || die "The username may hold letters, digits and . _ @ - (1-64)."
    ask_secret ADMIN_PASSWORD "Admin password (at least 10 characters)"
    [ "${#ADMIN_PASSWORD}" -ge 10 ] || die "The admin password needs at least 10 characters."

    yesno ENROLL "Let devices sign in with a shared account and get a connection by themselves?" y
    if [ "$ENROLL" = yes ]; then
        ask ENROLL_USER "Shared account username" user
        valid_name "$ENROLL_USER" || die "The username may hold letters, digits and . _ @ - (1-64)."
        ask_secret ENROLL_PASSWORD "Shared account password (at least 8 characters)"
        [ "${#ENROLL_PASSWORD}" -ge 8 ] || die "The shared password needs at least 8 characters."
        yesno APPROVAL "Must new devices wait for your approval?" n
        ask ENROLL_LIMIT "Most new devices per day (0 = no limit)" 10
        [[ "$ENROLL_LIMIT" =~ ^[0-9]{1,4}$ ]] || die "Enter a number."
    else
        ENROLL_USER=${ENROLL_USER:-user}; ENROLL_PASSWORD=${ENROLL_PASSWORD:-}; APPROVAL=no; ENROLL_LIMIT=${ENROLL_LIMIT:-10}
    fi

    if [ "$BEHIND_PROXY" != yes ]; then
        if [ -z "${ACME_EMAIL+x}" ]; then
            if [ -d "$ADMIN_DATA/certmagic/acme" ] && [ -n "$(ls -A "$ADMIN_DATA/certmagic/acme" 2>/dev/null)" ]; then
                ACME_EMAIL=${ACME_EMAIL:-}
                ok "Let's Encrypt account already registered; not asking for an e-mail."
            else
                ACME_EMAIL=
                read_tty ACME_EMAIL "${C_B}E-mail for Let's Encrypt (optional, for expiry notices)${C_0}: "
            fi
        fi
        if [ -n "$ACME_EMAIL" ]; then valid_email "$ACME_EMAIL" || die "Not an e-mail address: $ACME_EMAIL"; fi
    else
        ACME_EMAIL=
    fi
}

cfg_json() { # cfg_json KEY: the value of KEY in config.json as written there (a string keeps its quotes)
    sed -n 's/^[[:space:]]*"'"$1"'":[[:space:]]*\(.*[^,[:space:]]\)[,[:space:]]*$/\1/p' "$ADMIN_CFG" | head -1
}

# The Settings page of mqvpn-admin can change the address, the sign-in switch,
# its user, the approval switch and the daily limit after the install. On a
# later run those values win over the saved answers, unless an option of this
# run sets them. $1: the names of the answers given as options.
adopt_web_settings() {
    [ -f "$ADMIN_CFG" ] || return 0
    local given=" $1 " v kept=""
    if [[ "$given" != *" HOST "* ]]; then
        v=$(cfg_json host); v=${v#\"}; v=${v%\"}
        if valid_fqdn "$v" && [ "$v" != "${HOST:-}" ]; then
            HOST=$v; kept="$kept address $v,"
        elif valid_ipv4 "$v" && [ "$v" = "${PUBLIC_IP:-}" ] && [ -n "${HOST:-}" ]; then
            HOST=; kept="$kept address $v (no domain),"
        elif valid_ipv4 "$v" && [ "$v" != "${PUBLIC_IP:-}" ] && [ "$IP_GIVEN" = 0 ]; then
            warn "The Settings page has the address $v, the installer knows ${HOST:-${PUBLIC_IP:-none}}. The installer's one is written again; to change the public address run with --ip $v."
        fi
    fi
    if [[ "$given" != *" ENROLL "* ]]; then
        v=$(cfg_json enroll_enabled)
        if [ "$v" = false ] && [ "${ENROLL:-}" = yes ]; then
            ENROLL=no; kept="$kept sign-in off,"
        elif [ "$v" = true ] && [ "${ENROLL:-}" = no ] && [ "$(cfg_json enroll_hash)" != '""' ] && [ -n "$(cfg_json enroll_hash)" ]; then
            ENROLL=yes; kept="$kept sign-in on,"
        fi
    fi
    if [[ "$given" != *" ENROLL_USER "* ]]; then
        v=$(cfg_json enroll_user); v=${v#\"}; v=${v%\"}
        if valid_name "$v" && [ "$v" != "${ENROLL_USER:-}" ]; then ENROLL_USER=$v; kept="$kept sign-in user $v,"; fi
    fi
    if [[ "$given" != *" APPROVAL "* ]]; then
        v=$(cfg_json require_approval)
        if [ "$v" = true ] && [ "${APPROVAL:-}" != yes ]; then APPROVAL=yes; kept="$kept approval on,"; fi
        if [ "$v" = false ] && [ "${APPROVAL:-}" = yes ]; then APPROVAL=no; kept="$kept approval off,"; fi
    fi
    if [[ "$given" != *" ENROLL_LIMIT "* ]]; then
        v=$(cfg_json enroll_per_day)
        if [[ "$v" =~ ^[0-9]{1,6}$ ]] && [ "$v" != "${ENROLL_LIMIT:-}" ]; then ENROLL_LIMIT=$v; kept="$kept $v new devices a day,"; fi
    fi
    if [ -n "$kept" ]; then ok "Changed on the Settings page since the last run, kept:${kept%,}."; fi
}

link_host() { if [ -n "$HOST" ]; then echo "$HOST"; else echo "$PUBLIC_IP"; fi; }
web_url() {
    local h; h=$(link_host)
    if [ "$BEHIND_PROXY" = yes ]; then echo "https://<your web server>${BASE_PATH%/}/"; return; fi
    if [ "$WEB_PORT" = 443 ]; then echo "https://$h/"; else echo "https://$h:$WEB_PORT/"; fi
}

review() {
    local mask_a mask_e
    mask_a="********"; mask_e="********"
    [ -z "${ADMIN_PASSWORD:-}" ] && mask_a="(unchanged)"
    [ -z "${ENROLL_PASSWORD:-}" ] && mask_e="(unchanged)"
    [ "${ADMIN_PASSWORD_GENERATED:-}" = 1 ] && mask_a="(random, shown at the end)"
    [ "${ENROLL_PASSWORD_GENERATED:-}" = 1 ] && mask_e="(random, shown at the end)"
    echo
    say "Review"
    printf '  %-28s %s\n' \
        "Domain name" "${HOST:-(none, use the IP)}" \
        "Public IP" "$PUBLIC_IP" \
        "Behind a router" "$NAT${INTERNAL_IP:+ (this machine: $INTERNAL_IP)}" \
        "Direct path for VPN devices" "$( [ "$NAT" = yes ] && [ "$PUBLIC_IP" != "$INTERNAL_IP" ] && echo "$DIRECT" || echo "not needed" )" \
        "VPN port (UDP)" "$VPN_PORT" \
        "FEC (experimental)" "$FEC" \
        "Web page" "$( [ "$BEHIND_PROXY" = yes ] && echo "behind a web server: 127.0.0.1:$WEB_PORT, path $BASE_PATH" || echo "HTTPS on port $WEB_PORT/tcp" )" \
        "VPN subnet" "$SUBNET" \
        "Admin" "$ADMIN_USER / $mask_a" \
        "Device sign-in" "$ENROLL$( [ "$ENROLL" = yes ] && echo " ($ENROLL_USER / $mask_e, approval: $APPROVAL, per day: $ENROLL_LIMIT)")" \
        "Let's Encrypt e-mail" "${ACME_EMAIL:-(none)}" \
        "mqvpn / mqvpn-admin" "$MQVPN_VERSION / $ADMIN_VERSION"
    echo
}

# ---------- steps ----------
STEPS=(step_preflight step_mqvpn step_server_conf step_admin_binary step_admin_config step_admin_service step_firewall step_check)
STEP_NAMES=("Check the system" "Install the mqvpn server" "Configure the mqvpn server" "Install mqvpn-admin"
            "Write the mqvpn-admin settings" "Start mqvpn-admin" "Open the firewall" "Check everything")

have_systemd() { [ -d /run/systemd/system ]; }

step_preflight() {
    [ "$(id -u)" -eq 0 ] || die "Run as root (sudo)."
    [ -r /etc/os-release ] || die "Unknown operating system."
    # shellcheck disable=SC1091
    . /etc/os-release
    case "${ID:-}" in ubuntu|debian) ;; *) case " ${ID_LIKE:-} " in *" debian "*|*" ubuntu "*) ;; *) die "Only Ubuntu and Debian are supported (found ${ID:-unknown})." ;; esac ;; esac
    case "$(uname -m)" in x86_64) ARCH=amd64 ;; aarch64) ARCH=arm64 ;; *) die "Unsupported CPU: $(uname -m)" ;; esac
    have_systemd || die "systemd is required."
    local need=()
    for c in curl openssl ip sha256sum; do command -v "$c" >/dev/null 2>&1 || need+=("$c"); done
    if [ ${#need[@]} -gt 0 ]; then
        say "Installing ${need[*]}..."
        apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl openssl iproute2 coreutils >/dev/null
    fi
    [ -e /dev/net/tun ] || die "/dev/net/tun is missing: this machine (container?) cannot run a VPN server."
    ok "System: ${PRETTY_NAME:-$ID}, $ARCH"
}

arch() { case "$(uname -m)" in x86_64) echo amd64 ;; aarch64) echo arm64 ;; esac; }

deb_checksum_ok() { # deb_checksum_ok SUMS NAME FILE: FILE has the SHA-256 that SUMS lists for NAME
    local want got
    want=$(awk -v f="$2" '$2==f || $2=="*"f {print $1}' "$1")
    got=$(sha256sum "$3" | cut -d' ' -f1)
    [ -n "$want" ] && [ "$want" = "$got" ]
}

step_mqvpn() {
    local have=""
    have=$(dpkg-query -W -f='${Version}' mqvpn-server 2>/dev/null || true)
    if [ -n "$have" ] && [ "${UPDATE:-0}" != 1 ]; then
        ok "mqvpn-server $have is already installed; keeping it and its settings."
        return 0
    fi
    if [ -n "$have" ] && dpkg --compare-versions "$have" ge "$MQVPN_VERSION"; then
        ok "mqvpn-server $have is up to date."
        return 0
    fi
    # A version with "+" is this branch's own build of the server (server-v... releases:
    # it accepts the app's upload FEC). The official package would take that away.
    if [[ "$have" == *+* ]] && [ "${MQVPN_REPLACE_BUILD:-0}" != 1 ]; then
        warn "mqvpn-server $have is this branch's own build (it accepts the app's error correction). The official $MQVPN_VERSION does not, so $have stays. Install a newer server-v... release by hand, or run with MQVPN_REPLACE_BUILD=1 to take the official package."
        return 0
    fi
    local a tmp f; a=$(arch); tmp=$(mktemp -d)
    local base="https://github.com/$UPSTREAM_REPO/releases/download/v$MQVPN_VERSION"
    say "Downloading mqvpn $MQVPN_VERSION ($a)..."
    curl -fsSL --retry 3 -o "$tmp/mqvpn.deb" "$base/mqvpn_${MQVPN_VERSION}_$a.deb" || die "Download failed: $base/mqvpn_${MQVPN_VERSION}_$a.deb"
    curl -fsSL --retry 3 -o "$tmp/mqvpn-server.deb" "$base/mqvpn-server_${MQVPN_VERSION}_$a.deb" || die "Download failed: mqvpn-server deb"
    if curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"; then
        for f in mqvpn mqvpn-server; do
            deb_checksum_ok "$tmp/SHA256SUMS" "${f}_${MQVPN_VERSION}_$a.deb" "$tmp/$f.deb" \
                || die "Checksum mismatch for ${f}_${MQVPN_VERSION}_$a.deb."
        done
        ok "Checksums ok."
    else
        warn "mqvpn $MQVPN_VERSION has no SHA256SUMS file to check the packages against; installing them as downloaded."
    fi
    say "Installing mqvpn $MQVPN_VERSION..."
    MQVPN_PORT=$VPN_PORT MQVPN_SUBNET=$SUBNET DEBIAN_FRONTEND=noninteractive \
        apt-get install -y -qq "$tmp/mqvpn.deb" "$tmp/mqvpn-server.deb" >/dev/null \
        || die "apt-get install of the mqvpn packages failed."
    rm -rf "$tmp"
    ok "mqvpn $(dpkg-query -W -f='${Version}' mqvpn-server) installed."
}

conf_set_listen_port() { # keep the address, change the port of [Interface] Listen
    local port=$1
    awk -v port="$port" '
        /^[[:space:]]*\[/ { sec=tolower($0); gsub(/[[:space:]\[\]]/, "", sec) }
        sec=="interface" && /^[[:space:]]*Listen[[:space:]]*=/ {
            v=$0; sub(/^[^=]*=[[:space:]]*/, "", v); sub(/:[0-9]+[[:space:]]*$/, "", v)
            print "Listen = " v ":" port; next }
        { print }' "$SERVER_CONF" > "$SERVER_CONF.tmp" && chmod 600 "$SERVER_CONF.tmp" && mv "$SERVER_CONF.tmp" "$SERVER_CONF"
}

conf_enable_control() {
    if grep -Eq '^[[:space:]]*\[Control\]' "$SERVER_CONF"; then
        if ! awk '/^[[:space:]]*\[/{s=tolower($0)} s ~ /control/ && /^[[:space:]]*Listen[[:space:]]*=/{f=1} END{exit !f}' "$SERVER_CONF"; then
            sed -i "/^[[:space:]]*\[Control\]/a Listen = $CONTROL_ADDR" "$SERVER_CONF"
        fi
    elif grep -Eq '^#[[:space:]]*\[Control\]' "$SERVER_CONF"; then
        sed -i -e 's/^#[[:space:]]*\[Control\]/[Control]/' -e "s/^#[[:space:]]*Listen[[:space:]]*=[[:space:]]*127\.0\.0\.1:9090/Listen = $CONTROL_ADDR/" "$SERVER_CONF"
        grep -Eq "^Listen = $CONTROL_ADDR" "$SERVER_CONF" || sed -i "/^\[Control\]/a Listen = $CONTROL_ADDR" "$SERVER_CONF"
    else
        printf '\n[Control]\nListen = %s\n' "$CONTROL_ADDR" >> "$SERVER_CONF"
    fi
}

conf_default_cc() { # CC = bbr under [Multipath], unless a CC line is there; returns 1 when nothing changed
    if awk '/^[[:space:]]*\[/{s=tolower($0); gsub(/[[:space:]\[\]]/, "", s)}
            s=="multipath" && tolower($0) ~ /^[[:space:]]*cc[[:space:]]*=/{f=1} END{exit !f}' "$SERVER_CONF"; then
        return 1
    fi
    awk '{ print }
        !done && /^[[:space:]]*\[/ { s=tolower($0); gsub(/[[:space:]\[\]]/, "", s)
            if (s=="multipath") { print "CC = bbr"; done=1 } }
        END { if (!done) print "\n[Multipath]\nCC = bbr" }' "$SERVER_CONF" > "$SERVER_CONF.tmp" \
        && chmod 600 "$SERVER_CONF.tmp" && mv "$SERVER_CONF.tmp" "$SERVER_CONF" \
        || die "Writing $SERVER_CONF failed."
}

conf_scheduler() { # the Scheduler of [Multipath] in server.conf; empty = no line
    [ -f "$SERVER_CONF" ] || return 0
    awk '/^[[:space:]]*\[/{s=tolower($0); gsub(/[[:space:]\[\]]/, "", s)}
        s=="multipath" && tolower($0) ~ /^[[:space:]]*scheduler[[:space:]]*=/{
            v=$0; sub(/^[^=]*=/, "", v); sub(/[#;].*/, "", v); gsub(/[[:space:]]/, "", v); r=tolower(v)}
        END{print r}' "$SERVER_CONF"
}

conf_set_scheduler() { # conf_set_scheduler NAME: one Scheduler line under [Multipath]
    awk -v name="$1" '
        /^[[:space:]]*\[/ { sec=tolower($0); gsub(/[[:space:]\[\]]/, "", sec); print
            if (sec=="multipath" && !done) { print "Scheduler = " name; done=1 }
            next }
        sec=="multipath" && tolower($0) ~ /^[[:space:]]*scheduler[[:space:]]*=/ { next }
        { print }
        END { if (!done) print "\n[Multipath]\nScheduler = " name }' "$SERVER_CONF" > "$SERVER_CONF.tmp" \
        && chmod 600 "$SERVER_CONF.tmp" && mv "$SERVER_CONF.tmp" "$SERVER_CONF"
}

step_server_conf() {
    [ -f "$SERVER_CONF" ] || die "$SERVER_CONF is missing (the mqvpn-server package did not create it)."
    local bk
    bk="$SERVER_CONF.bak-$(date +%Y%m%d-%H%M%S)"
    cp -p "$SERVER_CONF" "$bk"
    ok "Backup: $bk"
    local cur_port
    cur_port=$(awk '/^[[:space:]]*\[/{s=tolower($0)} s ~ /interface/ && /^[[:space:]]*Listen[[:space:]]*=/{sub(/.*:/,""); print; exit}' "$SERVER_CONF" | tr -d '[:space:]')
    if [ "$cur_port" != "$VPN_PORT" ]; then
        conf_set_listen_port "$VPN_PORT"
        ok "VPN port changed from ${cur_port:-?} to $VPN_PORT."
    fi
    local cur_subnet
    cur_subnet=$(awk '/^[[:space:]]*\[/{s=tolower($0)} s ~ /interface/ && /^[[:space:]]*Subnet[[:space:]]*=/{sub(/^[^=]*=[[:space:]]*/,""); print; exit}' "$SERVER_CONF" | tr -d '[:space:]')
    if [ -n "$cur_subnet" ] && [ "$cur_subnet" != "$SUBNET" ]; then
        warn "server.conf already uses the subnet $cur_subnet; keeping it (changing it would break the existing users' addresses)."
        SUBNET=$cur_subnet
        save_answers
    fi
    conf_enable_control
    if conf_default_cc; then ok "Congestion control: bbr (CC under [Multipath] in server.conf)."; fi
    chmod 600 "$SERVER_CONF"
    systemctl enable mqvpn-server >/dev/null 2>&1 || true
    say "Restarting mqvpn-server..."
    systemctl restart mqvpn-server || die "mqvpn-server did not start. See: journalctl -u mqvpn-server -n 50"
    wait_control || die "The control API at $CONTROL_ADDR does not answer. See: journalctl -u mqvpn-server -n 50"
    ok "mqvpn-server runs, control API on $CONTROL_ADDR."
}

wait_control() {
    local i
    for i in $(seq 1 20); do
        if (exec 3<>"/dev/tcp/${CONTROL_ADDR%:*}/${CONTROL_ADDR##*:}") 2>/dev/null; then return 0; fi
        sleep 0.5
    done
    return 1
}

admin_is_custom() { # installed with --admin-binary, or its version is not a plain release number
    [ -x "$ADMIN_BIN" ] || return 1
    [ "${ADMIN_CUSTOM:-}" = yes ] && return 0
    local v; v=$("$ADMIN_BIN" version 2>/dev/null) || return 1
    [[ -n "$v" && ! "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
}

step_admin_binary() {
    if [ -z "${ADMIN_BINARY:-}" ] && admin_is_custom; then
        ok "mqvpn-admin $("$ADMIN_BIN" version) is a custom binary; keeping it. (--admin-binary FILE replaces it, --admin-binary release installs the published one.)"
        return 0
    fi
    local a tmp; a=$(arch); tmp=$(mktemp -d)
    ADMIN_CUSTOM=no
    if [ -n "${ADMIN_BINARY:-}" ] && [ "$ADMIN_BINARY" != release ]; then
        ADMIN_CUSTOM=yes
        [ -f "$ADMIN_BINARY" ] || die "No such file: $ADMIN_BINARY"
        cp "$ADMIN_BINARY" "$tmp/mqvpn-admin"
    else
        local base="https://github.com/$FORK_REPO/releases/download/admin-v$ADMIN_VERSION"
        say "Downloading mqvpn-admin $ADMIN_VERSION ($a)..."
        curl -fsSL --retry 3 -o "$tmp/mqvpn-admin" "$base/mqvpn-admin-linux-$a" || die "Download failed: $base/mqvpn-admin-linux-$a"
        curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" || die "Download failed: $base/SHA256SUMS"
        local want got
        want=$(awk -v f="mqvpn-admin-linux-$a" '$2==f || $2=="*"f {print $1}' "$tmp/SHA256SUMS")
        got=$(sha256sum "$tmp/mqvpn-admin" | cut -d' ' -f1)
        [ -n "$want" ] && [ "$want" = "$got" ] || die "Checksum mismatch for mqvpn-admin-linux-$a."
        ok "Checksum ok."
    fi
    chmod 755 "$tmp/mqvpn-admin"
    "$tmp/mqvpn-admin" version >/dev/null || die "The mqvpn-admin binary does not run on this machine."
    install -m 755 "$tmp/mqvpn-admin" "$ADMIN_BIN"
    rm -rf "$tmp"
    save_answers
    ok "mqvpn-admin $("$ADMIN_BIN" version) installed in $ADMIN_BIN."
}

json_str() { # JSON string literal
    local s=$1
    s=${s//\\/\\\\}; s=${s//\"/\\\"}
    printf '"%s"' "$s"
}

conf_keep_extra() { # conf_keep_extra OLD NEW: copy the settings that only OLD has (a custom mqvpn-admin may add some)
    if ! command -v python3 >/dev/null 2>&1; then
        warn "python3 not found: settings in $ADMIN_CFG that this installer does not know are only in its backup."
        return 0
    fi
    python3 -I - "$1" "$2" <<'EOF' || warn "The earlier $ADMIN_CFG could not be read; settings this installer does not know are only in its backup."
import json, sys
old_path, new_path = sys.argv[1:]
with open(old_path, encoding="utf-8") as f:
    old = json.load(f)
with open(new_path, encoding="utf-8") as f:
    new = json.load(f)
extra = {k: v for k, v in old.items() if k not in new}
if extra:
    new.update(extra)
    text = json.dumps(new, indent=2, ensure_ascii=False) + "\n"
    with open(new_path, "w", encoding="utf-8") as f:
        f.write(text)
EOF
}

step_admin_config() {
    mkdir -p "$ADMIN_ETC" "$ADMIN_DATA"
    chmod 700 "$ADMIN_ETC" "$ADMIN_DATA"
    local listen tls trust
    if [ "$BEHIND_PROXY" = yes ]; then
        listen="127.0.0.1:$WEB_PORT"; tls=proxy; trust=true
    else
        listen=":$WEB_PORT"; tls=auto; trust=false
    fi
    local vpn_port_link=0
    # Keep the settings the admin changed on the web page (vpn_port in links, admin_vpn_only).
    local admin_vpn_only=false
    if [ -f "$ADMIN_CFG" ]; then
        grep -Eq '"admin_vpn_only":[[:space:]]*true' "$ADMIN_CFG" && admin_vpn_only=true
        vpn_port_link=$(sed -n 's/^[[:space:]]*"vpn_port":[[:space:]]*\([0-9]*\).*/\1/p' "$ADMIN_CFG" | head -1)
        vpn_port_link=${vpn_port_link:-0}
        cp -p "$ADMIN_CFG" "$ADMIN_CFG.bak-$(date +%Y%m%d-%H%M%S)"
    fi
    local old_admin_hash="" old_enroll_hash=""
    if [ -f "$ADMIN_CFG" ]; then
        old_admin_hash=$(sed -n 's/^[[:space:]]*"admin_hash":[[:space:]]*"\([^"]*\)".*/\1/p' "$ADMIN_CFG" | head -1)
        old_enroll_hash=$(sed -n 's/^[[:space:]]*"enroll_hash":[[:space:]]*"\([^"]*\)".*/\1/p' "$ADMIN_CFG" | head -1)
    fi
    if [ -z "${ADMIN_PASSWORD:-}" ] && [ -z "$old_admin_hash" ]; then die "No admin password: run again with --admin-password or --restart."; fi
    if [ "$ENROLL" = yes ] && [ -z "${ENROLL_PASSWORD:-}" ] && [ -z "$old_enroll_hash" ]; then die "No shared password: run again with --enroll-password or --restart."; fi
    local enroll_on=false approval=false
    [ "$ENROLL" = yes ] && enroll_on=true
    [ "$APPROVAL" = yes ] && approval=true
    ( umask 077
      cat > "$ADMIN_CFG.tmp" <<EOF
{
  "listen": $(json_str "$listen"),
  "host": $(json_str "$(link_host)"),
  "vpn_port": $vpn_port_link,
  "tls_mode": "$tls",
  "acme_email": $(json_str "${ACME_EMAIL:-}"),
  "base_path": $(json_str "$BASE_PATH"),
  "admin_vpn_only": $admin_vpn_only,
  "trust_proxy": $trust,
  "server_conf": "$SERVER_CONF",
  "control_addr": "$CONTROL_ADDR",
  "data_dir": "$ADMIN_DATA",
  "admin_user": $(json_str "$ADMIN_USER"),
  "admin_hash": $(json_str "$old_admin_hash"),
  "enroll_enabled": $enroll_on,
  "enroll_user": $(json_str "$ENROLL_USER"),
  "enroll_hash": $(json_str "$old_enroll_hash"),
  "enroll_per_day": $ENROLL_LIMIT,
  "require_approval": $approval
}
EOF
      if [ -f "$ADMIN_CFG" ]; then conf_keep_extra "$ADMIN_CFG" "$ADMIN_CFG.tmp"; fi
      mv "$ADMIN_CFG.tmp" "$ADMIN_CFG" )
    if [ -n "${ADMIN_PASSWORD:-}" ]; then
        printf '%s\n' "$ADMIN_PASSWORD" | "$ADMIN_BIN" passwd -config "$ADMIN_CFG" >/dev/null 2>&1 || die "Setting the admin password failed."
    fi
    if [ "$ENROLL" = yes ] && [ -n "${ENROLL_PASSWORD:-}" ]; then
        printf '%s\n' "$ENROLL_PASSWORD" | "$ADMIN_BIN" passwd -enroll -config "$ADMIN_CFG" >/dev/null 2>&1 || die "Setting the shared password failed."
    fi
    chmod 600 "$ADMIN_CFG"
    ok "Settings written to $ADMIN_CFG."
    # With the global [Auth] Key every client gets in with the same key, so a
    # disabled or removed connection could still connect. Turn it into the
    # connection "master" (clients using it keep working).
    local r
    r=$("$ADMIN_BIN" adopt-key -config "$ADMIN_CFG") || die "mqvpn-admin adopt-key failed."
    if [ "$r" = moved ]; then
        ok "The shared server key is now the connection \"master\"; each device gets its own key."
        say "Restarting mqvpn-server..."
        systemctl restart mqvpn-server || die "mqvpn-server did not start. See: journalctl -u mqvpn-server -n 50"
        wait_control || die "The control API at $CONTROL_ADDR does not answer. See: journalctl -u mqvpn-server -n 50"
    fi
    "$ADMIN_BIN" check -config "$ADMIN_CFG" >/dev/null || die "mqvpn-admin check failed: run $ADMIN_BIN check -config $ADMIN_CFG"
}

step_admin_service() {
    cat > "$ADMIN_UNIT" <<EOF
[Unit]
Description=mqvpn-admin (web admin and device sign-in for mqvpn)
After=network-online.target mqvpn-server.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=$ADMIN_BIN serve -config $ADMIN_CFG
Restart=on-failure
RestartSec=5
# Needs root to write /etc/mqvpn/server.conf and to bind ports below 1024.
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/etc/mqvpn $ADMIN_ETC $ADMIN_DATA
PrivateTmp=true
NoNewPrivileges=true
ProtectKernelModules=true
ProtectKernelTunables=true
ProtectControlGroups=true
RestrictSUIDSGID=true

[Install]
WantedBy=multi-user.target
EOF
    systemctl daemon-reload
    systemctl enable mqvpn-admin >/dev/null 2>&1
    systemctl restart mqvpn-admin
    local i
    for i in $(seq 1 30); do
        if curl -fsk --max-time 2 "$(local_url)healthz" >/dev/null 2>&1; then ok "mqvpn-admin runs."; return 0; fi
        sleep 1
    done
    die "mqvpn-admin does not answer. See: journalctl -u mqvpn-admin -n 50"
}

local_url() {
    if [ "$BEHIND_PROXY" = yes ]; then echo "http://127.0.0.1:$WEB_PORT${BASE_PATH%/}/"; else echo "https://127.0.0.1:$WEB_PORT/"; fi
}

step_firewall() {
    if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
        ufw allow "$VPN_PORT/udp" >/dev/null
        if [ "$BEHIND_PROXY" != yes ]; then
            ufw allow "$WEB_PORT/tcp" >/dev/null
            ufw allow 80/tcp >/dev/null
        fi
        ok "ufw: opened $VPN_PORT/udp$( [ "$BEHIND_PROXY" != yes ] && echo ", $WEB_PORT/tcp and 80/tcp (Let's Encrypt)")."
    else
        ok "No active ufw firewall; nothing to open here. Check your provider's firewall too."
    fi
}

server_has_fec() {
    # asks the running server: a build without FEC answers "fec not built" (and would use
    # minrtt). Not get_build_info: its fec_enabled is 0 in the 0.25.0 packages, which have FEC.
    local reply=""
    exec 3<>"/dev/tcp/${CONTROL_ADDR%:*}/${CONTROL_ADDR##*:}" || return 1
    printf '{"cmd":"get_all_fec_stats"}\n' >&3
    read -r -t 5 reply <&3 || true
    exec 3>&-
    [[ "$reply" == *'"ok":true'* ]]
}

# Like step_direct not one of the numbered steps, so that a complete install can still
# turn FEC on or off. Once done, server.conf decides: a later run without --fec or
# --no-fec leaves the Scheduler line alone.
step_fec() {
    local cur want bk
    cur=$(conf_scheduler)
    want=$cur
    if [ "$FEC" = yes ]; then want=backup_fec; elif [ "$cur" = backup_fec ]; then want=wlb; fi
    if [ "$want" != "$cur" ]; then
        bk="$SERVER_CONF.bak-$(date +%Y%m%d-%H%M%S)-before-fec"
        cp -p "$SERVER_CONF" "$bk"
        conf_set_scheduler "$want" || die "Writing $SERVER_CONF failed."
        say "FEC $FEC: scheduler ${cur:-(default)} -> $want. Restarting mqvpn-server (devices reconnect in about 10 seconds)..."
        if systemctl restart mqvpn-server && wait_control && { [ "$FEC" != yes ] || server_has_fec; }; then
            ok "Scheduler = $want in server.conf. Backup: $bk"
        else
            cp -p "$bk" "$SERVER_CONF"
            systemctl restart mqvpn-server && wait_control \
                || die "mqvpn-server does not start, also not with the earlier server.conf. See: journalctl -u mqvpn-server -n 50"
            warn "mqvpn-server did not accept Scheduler = $want (or was built without FEC). The earlier server.conf is back; FEC was not changed."
            return 0
        fi
    fi
    FEC_DONE=1
    save_answers
}

# Behind a router the public address is the router's, not this machine's. A VPN device
# that calls it (a link or an app that uses the domain name) would be sent out to the
# router and back in again through its port forwarding ("NAT loopback": slow, and many
# routers cannot do it). The rule below hands such packets straight to this machine.
# It sits in its own chain of the nat table, so neither mqvpn-server (which rebuilds its
# own rules at every start) nor ufw removes it, and a small service puts it back at boot.
# Not one of the numbered steps: it runs every time, so an install that is already
# complete can add, change or drop the rule.
step_direct() {
    if [ "$NAT" != yes ] || [ "${DIRECT:-no}" != yes ]; then
        if [ -x "$DIRECT_BIN" ]; then
            systemctl disable --now mqvpn-direct >/dev/null 2>&1 || true
            "$DIRECT_BIN" remove >/dev/null 2>&1 || true
            rm -f "$DIRECT_BIN" "$DIRECT_UNIT" "$DIRECT_CONF"
            systemctl daemon-reload 2>/dev/null || true
            ok "Direct path for VPN devices: removed."
        fi
        return 0
    fi
    if ! command -v iptables >/dev/null 2>&1; then
        warn "iptables not found: no direct path for VPN devices to $PUBLIC_IP (they go through the router)."
        return 0
    fi
    # The subnet the server really uses: step_server_conf keeps the one of an older server.conf.
    local subnet
    subnet=$(awk '/^[[:space:]]*\[/{s=tolower($0)} s ~ /interface/ && /^[[:space:]]*Subnet[[:space:]]*=/{sub(/^[^=]*=[[:space:]]*/,""); print; exit}' "$SERVER_CONF" | tr -d '[:space:]')
    subnet=${subnet:-$SUBNET}
    ( umask 077
      printf 'PUBLIC_IP=%s\nINTERNAL_IP=%s\nSUBNET=%s\n' "$PUBLIC_IP" "$INTERNAL_IP" "$subnet" > "$DIRECT_CONF" )
    cat > "$DIRECT_BIN" <<'EOF'
#!/bin/bash
# mqvpn-direct: VPN devices that call this server's public address reach this machine
# directly, not out through the router and back in (written by install-mqvpn.sh).
#   mqvpn-direct apply [NEW_PUBLIC_IP]   set the rule (and remember a new public address)
#   mqvpn-direct remove                  take the rule away
#   mqvpn-direct status                  show it
# The public address changed: run "mqvpn-direct apply NEW_ADDRESS" (e.g. from a DDNS script).
set -eu
CONF=/etc/mqvpn-admin/direct.conf
CHAIN=MQVPN-DIRECT
ipt() { iptables -w 5 -t nat "$@"; }
valid_ip() {
    local o='(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])'
    [[ "$1" =~ ^$o\.$o\.$o\.$o$ ]]
}
remove() {
    while ipt -D PREROUTING -j "$CHAIN" 2>/dev/null; do :; done
    ipt -F "$CHAIN" 2>/dev/null || true
    ipt -X "$CHAIN" 2>/dev/null || true
}
[ "$(id -u)" -eq 0 ] || { echo "Run as root (sudo)." >&2; exit 1; }
case "${1:-}" in
    apply)
        [ -f "$CONF" ] || { echo "Missing $CONF" >&2; exit 1; }
        # shellcheck disable=SC1090
        . "$CONF"
        if [ -n "${2:-}" ]; then
            valid_ip "$2" || { echo "Not an IPv4 address: $2" >&2; exit 1; }
            if [ "$2" != "$PUBLIC_IP" ]; then
                PUBLIC_IP=$2
                ( umask 077
                  printf 'PUBLIC_IP=%s\nINTERNAL_IP=%s\nSUBNET=%s\n' "$PUBLIC_IP" "$INTERNAL_IP" "$SUBNET" > "$CONF.tmp"
                  mv "$CONF.tmp" "$CONF" )
            fi
        fi
        valid_ip "$PUBLIC_IP" && valid_ip "$INTERNAL_IP" || { echo "Bad addresses in $CONF" >&2; exit 1; }
        remove
        # The public address is on this machine itself (no router in between): nothing to do.
        if [ "$PUBLIC_IP" = "$INTERNAL_IP" ] || ip -4 -o addr show 2>/dev/null | grep -qF " $PUBLIC_IP/"; then
            echo "mqvpn-direct: $PUBLIC_IP is an address of this machine; no rule needed."
            exit 0
        fi
        ipt -N "$CHAIN"
        ipt -A "$CHAIN" -s "$SUBNET" -d "$PUBLIC_IP" -j DNAT --to-destination "$INTERNAL_IP"
        ipt -I PREROUTING -j "$CHAIN"
        echo "mqvpn-direct: $SUBNET -> $PUBLIC_IP is delivered to $INTERNAL_IP"
        ;;
    remove) remove; echo "mqvpn-direct: rule removed" ;;
    status) ipt -S "$CHAIN" 2>/dev/null || echo "mqvpn-direct: no rule" ;;
    *) echo "Usage: mqvpn-direct apply [NEW_PUBLIC_IP] | remove | status" >&2; exit 1 ;;
esac
EOF
    chmod 755 "$DIRECT_BIN"
    cat > "$DIRECT_UNIT" <<EOF
[Unit]
Description=mqvpn: direct path from VPN devices to this server's public address
After=network-online.target ufw.service netfilter-persistent.service
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$DIRECT_BIN apply
ExecStop=$DIRECT_BIN remove

[Install]
WantedBy=multi-user.target
EOF
    systemctl daemon-reload
    systemctl enable mqvpn-direct >/dev/null 2>&1 || true
    if systemctl restart mqvpn-direct; then
        ok "Direct path: VPN devices ($subnet) reach $PUBLIC_IP on this machine ($INTERNAL_IP) without the router. New public address later: mqvpn-direct apply NEW_ADDRESS"
    else
        warn "The direct path rule could not be set (see: journalctl -u mqvpn-direct). VPN devices reach $PUBLIC_IP through the router."
    fi
}

step_check() {
    "$ADMIN_BIN" check -config "$ADMIN_CFG" || die "mqvpn-admin check failed."
    systemctl is-active --quiet mqvpn-server || die "mqvpn-server is not running."
    systemctl is-active --quiet mqvpn-admin || die "mqvpn-admin is not running."
    ok "Everything runs."
}

summary() {
    local url; url=$(web_url)
    # A run that did not set a password keeps the line of the earlier summary.
    local a_line="Admin               : $ADMIN_USER / ${ADMIN_PASSWORD:-(unchanged)}"
    local e_line="Shared account      : $ENROLL_USER / ${ENROLL_PASSWORD:-(unchanged)}   (in the app: Sign in)"
    if [ -f "$INFO_FILE" ]; then
        if [ -z "${ADMIN_PASSWORD:-}" ]; then a_line=$(grep -m1 '^Admin  ' "$INFO_FILE" || echo "$a_line"); fi
        if [ -z "${ENROLL_PASSWORD:-}" ]; then e_line=$(grep -m1 '^Shared account  ' "$INFO_FILE" | grep -v ': off$' || echo "$e_line"); fi
    fi
    {
        echo "mqvpn server — installed $(date -u '+%Y-%m-%d %H:%M UTC')"
        echo
        echo "Device sign-in page : $url"
        echo "Admin page          : ${url}admin"
        echo "$a_line"
        if [ "$ENROLL" = yes ]; then
            echo "$e_line"
        else
            echo "Shared account      : off"
        fi
        echo "Server address      : $(link_host), VPN port $VPN_PORT/udp"
        if [ "$NAT" = yes ]; then
            echo
            echo "Port forwarding on your router (to $INTERNAL_IP):"
            echo "  $VPN_PORT/udp -> $INTERNAL_IP:$VPN_PORT"
            if [ "$BEHIND_PROXY" != yes ]; then
                echo "  $WEB_PORT/tcp -> $INTERNAL_IP:$WEB_PORT"
                echo "  80/tcp -> $INTERNAL_IP:80   (Let's Encrypt)"
            fi
        fi
        if [ "$BEHIND_PROXY" = yes ]; then
            echo
            echo "nginx: add to the server block of your site:"
            echo "  location ${BASE_PATH%/}/ {"
            echo "      proxy_pass http://127.0.0.1:$WEB_PORT;"
            echo "      proxy_set_header Host \$host;"
            echo "      proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;"
            echo "      proxy_set_header X-Forwarded-Proto \$scheme;"
            echo "  }"
        fi
        echo
        if [ "$BEHIND_PROXY" != yes ]; then
            echo "The HTTPS certificate comes from Let's Encrypt within a few minutes; until then the browser warns."
        fi
        echo "Commands: mqvpn-admin check | mqvpn-admin passwd | journalctl -u mqvpn-admin"
    } > "$INFO_FILE.tmp"
    [ -f "$INFO_FILE" ] && cp -p "$INFO_FILE" "$INFO_FILE.prev"
    chmod 600 "$INFO_FILE.tmp"
    mv "$INFO_FILE.tmp" "$INFO_FILE"
    echo
    echo "${C_G}${C_B}Done.${C_0}"
    cat "$INFO_FILE"
    echo
    echo "(Saved in $INFO_FILE, readable by root only.)"
}

forget_passwords() {
    # The passwords are in the summary file (root only); do not keep a second copy.
    ADMIN_PASSWORD=; ENROLL_PASSWORD=; ADMIN_PASSWORD_GENERATED=; ENROLL_PASSWORD_GENERATED=
    save_answers
}

# ---------- uninstall ----------
uninstall() {
    [ "$(id -u)" -eq 0 ] || die "Run as root (sudo)."
    say "Removing mqvpn-admin..."
    systemctl disable --now mqvpn-admin >/dev/null 2>&1 || true
    rm -f "$ADMIN_UNIT" "$ADMIN_BIN"
    if [ -x "$DIRECT_BIN" ]; then
        systemctl disable --now mqvpn-direct >/dev/null 2>&1 || true
        "$DIRECT_BIN" remove >/dev/null 2>&1 || true
        rm -f "$DIRECT_BIN" "$DIRECT_UNIT" "$DIRECT_CONF"
    fi
    systemctl daemon-reload 2>/dev/null || true
    # The steps are no longer done: a later install must run them again. The
    # answers stay, so that it asks nothing twice.
    rm -f "$DONE"
    if [ "${1:-}" = purge ]; then
        rm -rf "$ADMIN_ETC" "$ADMIN_DATA" "$STATE_DIR" "$INFO_FILE"
        ok "mqvpn-admin and its settings, backups and log are removed."
    else
        ok "mqvpn-admin is removed. Kept: $ADMIN_ETC, $ADMIN_DATA (backups, log). --purge removes them."
    fi
    echo "The mqvpn server is still installed. To remove it too: apt-get remove mqvpn-server mqvpn"
}

# ---------- main ----------
# Start clean: only options (and saved answers) set the answers, not the environment.
unset "${ANSWER_VARS[@]}" CONTINUE ADMIN_BINARY
FROM=""
RESTART=0
UPDATE=0
IP_GIVEN=0
FEC_GIVEN=0
CMD=install
while [ $# -gt 0 ]; do
    case "$1" in
        update) CMD=update; UPDATE=1; shift ;;
        --uninstall) CMD=uninstall; shift ;;
        --purge) CMD=purge; shift ;;
        --host) [ $# -ge 2 ] || die "--host needs a value (\"\" = use the IP)"; HOST=$2; shift 2 ;;
        --ip) PUBLIC_IP=${2:?--ip needs a value}; IP_GIVEN=1; shift 2 ;;
        --nat) NAT=yes; shift ;;
        --no-nat) NAT=no; INTERNAL_IP=; shift ;;
        --internal-ip) INTERNAL_IP=${2:?--internal-ip needs a value}; NAT=yes; shift 2 ;;
        --direct) DIRECT=yes; shift ;;
        --no-direct) DIRECT=no; shift ;;
        --fec) FEC=yes; FEC_GIVEN=1; shift ;;
        --no-fec) FEC=no; FEC_GIVEN=1; shift ;;
        --port) VPN_PORT=${2:?--port needs a value}; shift 2 ;;
        --web-port) WEB_PORT=${2:?--web-port needs a value}; shift 2 ;;
        --behind-proxy) BEHIND_PROXY=yes; shift ;;
        --base-path) BASE_PATH=${2:?--base-path needs a value}; shift 2 ;;
        --subnet) SUBNET=${2:?--subnet needs a value}; shift 2 ;;
        --admin-user) ADMIN_USER=${2:?--admin-user needs a value}; shift 2 ;;
        --admin-password) ADMIN_PASSWORD=${2:?--admin-password needs a value}; shift 2 ;;
        --enroll) ENROLL=yes; shift ;;
        --no-enroll) ENROLL=no; shift ;;
        --enroll-user) ENROLL_USER=${2:?--enroll-user needs a value}; shift 2 ;;
        --enroll-password) ENROLL_PASSWORD=${2:?--enroll-password needs a value}; shift 2 ;;
        --approval) APPROVAL=yes; shift ;;
        --no-approval) APPROVAL=no; shift ;;
        --enroll-limit) ENROLL_LIMIT=${2:?--enroll-limit needs a value}; shift 2 ;;
        --email) [ $# -ge 2 ] || die "--email needs a value (\"\" = none)"; ACME_EMAIL=$2; shift 2 ;;
        --admin-binary) ADMIN_BINARY=${2:?--admin-binary needs a value}; shift 2 ;;
        --from) FROM=${2:?--from needs a step number}; shift 2 ;;
        --restart) RESTART=1; shift ;;
        -y|--yes) CONTINUE=yes; shift ;;
        -h|--help) usage; exit 0 ;;
        *) usage >&2; die "Unknown option: $1" ;;
    esac
done

case "$CMD" in
    uninstall) uninstall; exit 0 ;;
    purge) uninstall purge; exit 0 ;;
esac

[ "$(id -u)" -eq 0 ] || die "Run as root (sudo)."

if [ "$RESTART" = 1 ]; then
    rm -f "$ANSWERS" "$DONE"
    ok "Saved answers and progress are forgotten."
fi

if [ "$CMD" = update ]; then
    [ -f "$ANSWERS" ] || die "Nothing to update: run the installer first."
    load_answers
    if [ "$FEC_GIVEN" = 1 ]; then warn "update does not change FEC; run the installer without \"update\" for that."; fi
    say "Updating mqvpn-admin to $ADMIN_VERSION (and mqvpn to $MQVPN_VERSION if older)..."
    step_preflight
    cp -a "$ADMIN_CFG" "$ADMIN_CFG.bak-$(date +%Y%m%d-%H%M%S)" 2>/dev/null || true
    # Before step_mqvpn: a newer package normally restarts the server by itself,
    # so connected devices are interrupted only once.
    CC_CHANGED=0
    CONF_BACKUP="$SERVER_CONF.bak-$(date +%Y%m%d-%H%M%S)"
    cp -p "$SERVER_CONF" "$CONF_BACKUP"
    if conf_default_cc; then
        CC_CHANGED=1
        ok "server.conf had no CC setting: congestion control is now bbr. Backup: $CONF_BACKUP"
    else
        rm -f "$CONF_BACKUP"
        ok "server.conf has its own CC setting; keeping it."
    fi
    OLD_PID=$(systemctl show -p MainPID --value mqvpn-server)
    step_mqvpn
    if [ "$CC_CHANGED" = 1 ] && [ "$(systemctl show -p MainPID --value mqvpn-server)" = "$OLD_PID" ]; then
        say "Restarting mqvpn-server (devices reconnect in about 10 seconds)..."
        systemctl restart mqvpn-server || die "mqvpn-server did not start. See: journalctl -u mqvpn-server -n 50"
    fi
    wait_control || die "The control API at $CONTROL_ADDR does not answer. See: journalctl -u mqvpn-server -n 50"
    step_admin_binary
    systemctl restart mqvpn-admin
    step_check
    exit 0
fi

if [ -f "$ANSWERS" ]; then
    GIVEN=""
    for v in HOST ENROLL ENROLL_USER APPROVAL ENROLL_LIMIT; do
        if [ -n "${!v+x}" ]; then GIVEN="$GIVEN $v"; fi
    done
    load_answers
    say "Found the answers of an earlier run."
    adopt_web_settings "$GIVEN"
    # The public address may have been changed since with "mqvpn-direct apply".
    if [ "$IP_GIVEN" = 0 ] && [ -f "$DIRECT_CONF" ]; then
        PUBLIC_IP=$(sed -n 's/^PUBLIC_IP=//p' "$DIRECT_CONF")
    fi
    # A question that the earlier run did not have yet. Without a terminal the
    # existing install stays as it is.
    if [ "$NAT" != yes ]; then
        DIRECT=no
    else
        have_tty || DIRECT=${DIRECT:-no}
        ask_direct
    fi
    if [ "$FEC_GIVEN" = 0 ] && [ -n "${FEC_DONE:-}" ]; then
        # Set in an earlier run; server.conf may have been edited since, and it decides.
        if [ "$(conf_scheduler)" = backup_fec ]; then FEC=yes; else FEC=no; fi
    fi
    ask_fec
else
    ask_all
fi
FEC_DONE=
[[ "${ENROLL_LIMIT:-0}" =~ ^[0-9]{1,6}$ ]] || die "--enroll-limit needs a number (0 = no limit)."
review
yesno CONTINUE "Proceed with installation?" y
[ "$CONTINUE" = yes ] || die "Stopped. Nothing was changed."
save_answers

[ -f "$DONE" ] || { mkdir -p "$STATE_DIR"; : > "$DONE"; }
if [ -n "$FROM" ]; then
    [[ "$FROM" =~ ^[0-9]+$ ]] && [ "$FROM" -ge 1 ] && [ "$FROM" -le ${#STEPS[@]} ] || die "--from needs 1-${#STEPS[@]}"
    awk -v n="$FROM" '$1 < n' "$DONE" > "$DONE.tmp" && mv "$DONE.tmp" "$DONE"
fi

# A binary given now is installed (and mqvpn-admin restarted) also when those steps are done.
if [ -n "${ADMIN_BINARY:-}" ] && { [ "$ADMIN_BINARY" = release ] || ! cmp -s "$ADMIN_BINARY" "$ADMIN_BIN"; }; then
    awk '$1 != 4 && $1 != 6' "$DONE" > "$DONE.tmp" && mv "$DONE.tmp" "$DONE"
fi

for i in "${!STEPS[@]}"; do
    n=$((i + 1))
    if grep -qx "$n" "$DONE" && [ "$n" -ne 1 ]; then
        ok "Step $n/${#STEPS[@]}: ${STEP_NAMES[$i]} (done before)"
        continue
    fi
    echo
    say "${C_B}Step $n/${#STEPS[@]}: ${STEP_NAMES[$i]}${C_0}"
    # A subshell outside any || list, so that set -e works inside the step.
    set +e
    ( set -Eeuo pipefail; "${STEPS[$i]}" )
    rc=$?
    set -e
    if [ "$rc" -ne 0 ]; then
        echo
        echo "${C_R}Step $n failed.${C_0} Fix the problem above, then run the same command again." >&2
        exit 1
    fi
    # step_server_conf may adopt the existing subnet; step_admin_binary sets ADMIN_CUSTOM.
    ADMIN_CUSTOM=
    [ -f "$ANSWERS" ] && load_answers
    grep -qx "$n" "$DONE" || echo "$n" >> "$DONE"
done
step_fec
step_direct
summary
forget_passwords
