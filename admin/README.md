# mqvpn-admin

A small web service next to an mqvpn server (0.24+):

- **Device sign-in** (`/`): people sign in with one shared account, type a device
  name and get their own connection (link + QR code). The Android app (mqvpn Wi-Fi,
  *Sign in*) uses the same thing through `POST /api/enroll`.
- **Admin** (`/admin`): Status (devices online, paths, traffic share and loss per
  path), Connections (add, disable, approve, new key, remove, show link/QR),
  Log, Backups (download, restore) and Settings.

One Go binary, no database. It edits the `User = NAME:KEY:IP` lines of
`/etc/mqvpn/server.conf` (so changes survive a restart) and applies them at
once through the server's control API (`[Control] Listen = 127.0.0.1:9090`).

## Install

On an Ubuntu or Debian server, as root:

```sh
curl -fsSL https://github.com/cwrd1031-blip/mqvpn/releases/download/admin-v0.1.4/install-mqvpn.sh -o install-mqvpn.sh
sudo bash install-mqvpn.sh
```

The installer asks a few questions (domain or IP, router/port forwarding, VPN
port, web port, admin and shared account), shows a review, then installs
mqvpn-server, mqvpn-admin and a systemd service. It continues at the failed
step when run again. Every question also has an option (`--help`); without a
terminal the defaults are taken.

```sh
sudo bash install-mqvpn.sh update        # newer mqvpn-admin, keeps everything
sudo bash install-mqvpn.sh --from 5      # run again from step 5
sudo bash install-mqvpn.sh --uninstall   # or --purge (also settings, backups, log)
```

Running it again keeps what was changed on the Settings page of mqvpn-admin since
(address, device sign-in, its user, approval, new devices per day), unless an
option of that run sets the same thing. After `--uninstall` the next run installs
everything again with the saved answers. The mqvpn packages are checked against
the SHA256SUMS file of their release. A server package from this branch's
`server-v...` releases (version with a `+`, it accepts the app's error
correction) is not replaced by an official one, also not by `update`;
`MQVPN_REPLACE_BUILD=1` allows it.

The installer turns a global `[Auth] Key` of server.conf into the connection
`master` (`mqvpn-admin adopt-key`): clients that use the old key keep working,
and every connection has its own key, so disabling one really locks it out.

The installer sets the server's congestion control to BBR (`CC = bbr` under
`[Multipath]` in server.conf): in our phone tests downloads were faster and
steadier than with mqvpn's own default, `bbr2`. A `CC` line that is already
there is kept, by an install and by `update`; to use `bbr2`, write `CC = bbr2`.
`update` restarts the VPN server when it adds the line or installs a newer
mqvpn; devices reconnect in about 10 seconds.

## Your own mqvpn-admin binary

`--admin-binary FILE` installs that file instead of the published one, also on an
install that is already complete. Later runs and `update` keep it (as they do any
binary whose version is not a plain number, such as `0.1.1-abc`); `update` then
updates only mqvpn. `--admin-binary release` goes back to the published one.
Settings in config.json that the installer does not know are kept (needs python3).

## FEC (experimental)

The installer asks "Use FEC on the VPN?" (default no; `--fec` / `--no-fec` answer
in advance). Yes writes `Scheduler = backup_fec` under `[Multipath]` in
server.conf: for every three download packets the server sends one repair packet,
on the second connection, so a device can rebuild a lost packet by itself.

- It covers downloads (server to device) only. Uploads follow the device's own
  setting.
- Both ends must use `backup_fec`. A Linux client can (`Scheduler = backup_fec`);
  the mqvpn Wi-Fi app cannot, so its downloads get no repair data.
- The app has its own switch, "Error correction (FEC) on uploads" (since wifi16),
  for what the phone sends. A server with this branch's packages (release
  `server-v0.25.0-fec1`) accepts that with any scheduler, so this question can
  stay at no. An official 0.25.0 server accepts it only with `backup_fec`, at the
  cost described in the next point.
- A device without it still connects, but its downloads no longer add up two
  connections, and the scheduler it asks for (the app's split choice) is not
  applied to downloads. In our test with two 30 Mbps links, downloads went from
  54 to 30 Mbps.
- With FEC on both ends the same test gave 34 Mbps: the second connection carries
  repair data, not extra speed.
- The answer replaces the `Scheduler` line that is there; `--no-fec` turns
  `backup_fec` back into `wlb` and leaves any other scheduler alone. If the server
  does not start with the new setting, the earlier server.conf is put back.
- An existing install: run the installer again, with `--fec` or `--no-fec` if you
  answered before. Without a terminal and without these options, and with `update`,
  the `Scheduler` line stays as it is.

## Behind a router: direct path to the public address

Behind a router (`--nat`, the default) the public address belongs to the router.
A VPN device that calls it, for example through the domain name, would be sent
out to the router and back in through its port forwarding (NAT loopback), which
is slow and which many routers cannot do. The installer therefore asks whether
to add a direct path (default yes; `--direct` / `--no-direct` answer in
advance; without a terminal and without `--direct` it is not added): packets
from the VPN subnet to the public address are handed straight to this machine.

- The rule is a DNAT in its own chain `MQVPN-DIRECT` of the iptables `nat` table,
  so mqvpn-server (which rebuilds its own rules at every start) and ufw leave it
  alone; `mqvpn-direct.service` sets it at boot.
- It serves devices that send such packets into the VPN, like the Android app. The
  Linux client keeps the server's address outside the VPN, so nothing changes there.
- It covers every port. Ports that the router forwards to another machine, or to
  a different port number, stop working for VPN devices that call the public
  address; use `--no-direct` then.
- It gives VPN devices no access they did not have: they can already reach this
  machine at its VPN and LAN addresses. That includes ports the router does not
  forward, so use a firewall (ufw) for services that VPN devices must not reach.
- An existing install: run the installer again; it asks this question and leaves
  the finished steps alone. Without a terminal, add `--direct`. `update` does not
  add or change the direct path.
- The public address changed: `sudo mqvpn-direct apply NEW_ADDRESS` (for example
  from a DDNS script), or run the installer again with `--ip NEW_ADDRESS`.
  `mqvpn-direct status` shows the rule, `mqvpn-direct remove` takes it away until
  the next boot; to drop it for good, run the installer again with `--no-direct`.

## HTTPS

`tls_mode`:

- `auto` (default): Let's Encrypt through certmagic, also for a bare IP address
  (short-lived IP certificates). Needs ports 80 or 443 reachable. A self-signed
  certificate is served until the real one arrives.
- `self`: self-signed certificate only.
- `proxy`: plain HTTP on 127.0.0.1 behind a web server that does HTTPS;
  `trust_proxy` takes the client address from `X-Forwarded-For`. The web server
  in front must set that header itself, as in the nginx example below: the
  lockout after wrong passwords counts per address, and a header passed through
  from the visitor would let them pick a new address for every try.

## Behind nginx (e.g. under /vpn)

Set `base_path` to `/vpn`, `tls_mode` to `proxy`, `listen` to `127.0.0.1:8088`, then:

```nginx
location /vpn/ {
    proxy_pass http://127.0.0.1:8088;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

## Commands

```
mqvpn-admin serve     [-config FILE]           run the web service
mqvpn-admin passwd    [-config FILE] [-enroll] set the admin (or shared account) password
mqvpn-admin check     [-config FILE]           check config, server.conf and control API
mqvpn-admin link      [-config FILE] NAME      print the link of a connection
mqvpn-admin adopt-key [-config FILE]           move the global [Auth] Key to the connection "master"
```

`passwd` works at once, without a restart; a new admin password also ends the
open admin sessions.

## Config (`/etc/mqvpn-admin/config.json`)

| Field | Meaning |
|---|---|
| `listen` | address of the web page, e.g. `:443` |
| `host` | domain or IP put in links |
| `vpn_port` | port put in links; 0 = the Listen port of server.conf |
| `tls_mode` | `auto`, `self` or `proxy` |
| `acme_email` | e-mail for Let's Encrypt (optional) |
| `base_path` | URL path, `/` or e.g. `/vpn` |
| `admin_vpn_only` | admin pages only from the VPN subnet (and 127.0.0.1) |
| `trust_proxy` | trust `X-Forwarded-For` / `X-Forwarded-Proto` |
| `server_conf`, `control_addr`, `data_dir` | paths of the mqvpn server and the data folder |
| `admin_user`, `admin_hash` | admin account (bcrypt; set with `passwd`) |
| `enroll_enabled`, `enroll_user`, `enroll_hash` | shared account for device sign-in |
| `enroll_per_day` | most new devices per day, 0 = no limit |
| `require_approval` | new devices wait until the admin approves them |

Data folder: `state.json` (devices), `log-YYYY-MM-DD.jsonl` (audit log, 90
days), `backups/` (last 20 versions of server.conf, config.json, state.json),
`certmagic/` and the self-signed certificate.

## Security

- Passwords are bcrypt hashes; 5 failed logins from one address lock it for 15 minutes.
- HTTPS only (except `proxy` mode on 127.0.0.1); HSTS; cookies `Secure`, `HttpOnly`, `SameSite`.
- Every form has a CSRF token; strict Content-Security-Policy (no inline scripts).
- Admin sessions end after 12 hours idle and when the admin password changes.
- Files are written atomically with mode 0600; each change is backed up first.

## API for the app

`POST /api/enroll` with JSON `{"username", "password", "device_name", "device_id"}`
(`device_id` 16-128 characters, stable per installation). Answers:

- `{"ok":true,"status":"ready","name":"...","link":"mqvpn://..."}`
- `{"ok":true,"status":"pending","name":"..."}`: ask again later (approval is on)
- `{"ok":false,"error":"bad_login|locked|enroll_disabled|daily_limit|device_disabled|bad_request|server_error","message":"..."}`

The same `device_id` always gets the same connection back.

## Development

```sh
cd admin
go test ./...
go build ./cmd/mqvpn-admin
```

Fonts: Roboto and IBM Plex Mono (SIL OFL 1.1), Material Icons (Apache 2.0); licenses in `internal/web/static/fonts/`.
