# mqvpn Wi-Fi + mqvpn-admin

Branch `wifi-only` of the fork [cwrd1031-blip/mqvpn](https://github.com/cwrd1031-blip/mqvpn), built on the open-source
[mqvpn](https://github.com/mqvpn/mqvpn) 0.25.0 (a multipath VPN that bonds Wi-Fi, mobile data and other links into one
connection). This is not the official mqvpn: for the VPN itself (server packages, configuration, control API, other
platforms) see the [official README](https://github.com/mqvpn/mqvpn#readme) and [docs.mqvpn.org](https://docs.mqvpn.org/).

## What this branch adds

| Part | What it is | Download / docs |
|---|---|---|
| **mqvpn Wi-Fi** (Android) | The mqvpn app with **VPN only on Wi-Fi**, **Scan QR code**, a Quick Settings tile, Always-on support and **Sign in with account** (get this phone's connection from your server with a username and password). Package `org.mqvpn.app.wifi`, installs next to the official app. | [Releases](https://github.com/cwrd1031-blip/mqvpn/releases) (`v0.25.0-wifi…`), [WIFI-ONLY.md](WIFI-ONLY.md) |
| **mqvpn-admin** (server) | A web page next to an mqvpn server: devices sign in with one shared account and get their own connection (link + QR code); the admin pages show who is online, each device's paths, traffic share and loss, and let you add, disable, approve, re-key and remove connections, read the log, and restore backups. One Go binary, HTTPS with Let's Encrypt (also for a bare IP), can run behind nginx under a path such as `/vpn`. | [Releases](https://github.com/cwrd1031-blip/mqvpn/releases) (`admin-v…`), [admin/README.md](admin/README.md) |
| **install-mqvpn.sh** | One script that installs the mqvpn server and mqvpn-admin on Ubuntu or Debian. It asks a few questions (domain or IP, router/port forwarding, VPN port, web port, admin and shared account), shows a review, and can be run again after a failure. Also `update` and `--uninstall`. | [admin/install-mqvpn.sh](admin/install-mqvpn.sh) |

### Set up a server

On an Ubuntu or Debian server, as root:

```sh
curl -fsSL https://github.com/cwrd1031-blip/mqvpn/releases/download/admin-v0.1.4/install-mqvpn.sh -o install-mqvpn.sh
sudo bash install-mqvpn.sh
```

At the end it prints the sign-in page (`https://SERVER/`), the admin page (`https://SERVER/admin`), the passwords and,
behind a router, the ports to forward. The summary is also saved in `/root/mqvpn-install-info.txt`.

### Connect a phone

1. Install the latest `mqvpn-wifi-….apk` from [Releases](https://github.com/cwrd1031-blip/mqvpn/releases).
2. Tap **Sign in with account**, type the server address, the shared username and password, and a device name;
   or open the sign-in page in the phone's browser, or scan a QR code from the admin page.
3. Tap Connect once to allow the VPN. For **VPN only on Wi-Fi** see [WIFI-ONLY.md](WIFI-ONLY.md).

## Build

- Android app: `.github/workflows/wifi-apk.yml` runs the tests of the C core, the SDK and the app, then builds and signs
  the APK and publishes it as a release `v<version>-b<run>`. It runs on a push to `wifi-only` that changes the app or the
  core; a push that only changes `admin/`, `.md` files or the workflows of this branch builds no APK (start it by hand
  under Actions then).
- mqvpn-admin: `.github/workflows/admin-release.yml` builds `admin/` for Linux amd64 and arm64 and publishes the
  release `admin-v<admin/VERSION>` with the installer. Development: `cd admin && go test ./... && go build ./cmd/mqvpn-admin`.

## License

Apache-2.0, like mqvpn (Copyright (c) 2026 mp0rta and mqvpn contributors). The "mqvpn" name and logo are not covered
by the license; see [TRADEMARK.md](TRADEMARK.md). Fonts in mqvpn-admin: Roboto and IBM Plex Mono (SIL OFL 1.1),
Material Icons (Apache-2.0).
