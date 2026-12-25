# mqvpn Wi-Fi (VPN only on Wi-Fi)

A build of the open-source mqvpn Android app (Apache-2.0, https://github.com/mqvpn/mqvpn,
tag `v0.25.0`) with these additions: **VPN only on Wi-Fi**, **Sign in with account** (for servers with mqvpn-admin, see below) and **Scan QR code** (import a connection link from its QR code; portrait camera screen with the zxing-cpp decoder bundled in the app, works without Google Play services; asks for the camera permission on first use).

- Quick Settings tile "mqvpn Wi-Fi": add it from the Quick Settings edit screen; a tap turns the VPN on/off with the saved server (opens the app if the VPN permission or server is missing).
- Settings → Auto-connect → "Always-on VPN": shows whether Android's own Always-on VPN is set to this app (On/Off, Android 10+) and opens Android's VPN settings when tapped; only the user can switch it there. While it is on, the app switches "VPN only on Wi-Fi" off by itself.
- Settings → Auto-connect → "VPN only on Wi-Fi" (can be switched while connected).
- When the phone joins any Wi-Fi: waits 3 s, then connects with the saved server settings.
- With no Wi-Fi for 30 s the VPN is turned off, also a session started by hand on 4G (short Wi-Fi drops are still covered by 4G bonding).
- While on Wi-Fi, a VPN turned off by hand turns itself back on after 5 s (the Home screen says so in an orange note); to keep it off, switch "VPN only on Wi-Fi" off. After a connection error it retries every 60 s while on Wi-Fi.
- Settings → Advanced → "Congestion control" (wifi15): BBR (default), BBR2 or CUBIC. It decides how fast the phone sends,
  so it affects uploads only; downloads follow the server's setting. Redundant always uses BBR.
- Settings → Advanced → "Error correction (FEC) on uploads" (wifi16, off by default): the phone sends one repair packet
  for every three, so the server can rebuild a single lost one. Works with Throughput, Low latency and Backup; Redundant
  does not use it. Uses about a third more upload data, also for traffic that goes through "TCP boost". Needs a
  server that accepts it: one with this branch's mqvpn debs (release `server-v0.25.0-fec1`, built by
  `server-release.yml`; `AcceptFec` is on by default, and downloads are not affected), or an official mqvpn 0.25.0
  server with `Scheduler = backup_fec` (there downloads no longer add up Wi-Fi and 4G, see `admin/README.md`). With any
  other server the app sends without it and says so under the switch.
  Measured with a 17 Mbps upload: 18.2 Mbps on the network without it, 24.5 Mbps with it (a third more packets, each
  14 bytes larger). To check it on the server, ask the control API for `get_all_fec_stats`: `fec_recover_cnt` goes
  above 0 once a repair packet has rebuilt a lost or late packet (it can stay 0 on a single connection without loss).
  `enable_fec` there only says whether the server itself sends FEC, so it stays 0 with `AcceptFec`.
  Since wifi17 it can be combined with "Smooth out packet order" and "Adjust packet size automatically": in wifi16 the
  first pair delivered about a quarter of the upload packets twice when the server had no `[Reorder]`, and the second
  could not connect to a server that hands out IPv6 addresses.
- **Fast connection first (test)** (wifi18, Settings → Advanced, on by default, used with the Throughput split only):
  live traffic (UDP, for example a camera's WebRTC upload) goes to the connection expected to deliver each packet
  first, instead of being split by capacity with a minimum share on every connection. A strong Wi-Fi carries the whole
  stream and 4G only gets a probe packet every 0.2 s; when Wi-Fi slows down or stops, 4G takes what Wi-Fi cannot carry
  within about 0.1 s. A packet a connection lost is sent again on the other one while it is still fresh (0.5 s).
  Since wifi19: when Wi-Fi stops answering and 4G is too slow for the whole stream, packets wait (up to 0.4 s)
  instead of piling up on 4G, and leave as soon as a connection can take them; a connection that stopped answering
  is asked again every 25 ms, and a lost packet may go out again on the connection that lost it. The log line
  `steer: packets …` (every 10 s) also says why lost packets were not sent again and how many packets waited.
  Since wifi20 the same limit holds when only one connection is left (Wi-Fi gone, 4G fallen to 3G): the connection
  is never handed more than it delivers. Before, the excess queued in the phone's modem and the picture arrived
  seconds late for as long as the camera sent more than the link carried (up to 27 s in a walk test, and the viewer
  gave up); now what the link cannot carry is dropped after 0.4 s and the rest arrives within about a second
  (limit: 0.25 s or two round trips of the link). Simulated, a 2.5 Mbps stream on one link, delay of what arrives
  (median / 95th percentile) without → with the limit: 1.6 Mbps link 2.2 / 2.4 s → 0.6 / 0.6 s; 1 Mbps link with
  a 0.3 s round trip 4.9 / 5.8 s → 1.0 / 1.1 s; 6 Mbps link dipping to 1.6 Mbps 3.3 / 7.3 s → 0.04 / 0.6 s; link
  dead for 1.5 s of every 10 s 0.04 / 1.4 s → 0.04 / 0.3 s; a link with room: unchanged. It cannot make a slow
  link carry more: a camera that keeps sending 2.5 Mbps into 1 Mbps still loses 60% of its packets.
  Upload only: what the server sends is split as before, so a ping through the tunnel still shows the old jitter on
  its way back. TCP is not affected. Not used together with "Error correction (FEC) on uploads", and flows that
  "Smooth out packet order" handles are split the old way. No server change (`Steer` in `[Multipath]`, see
  `website/guide/configuration.md`). Switch it off to get the previous Throughput.
  Simulated (17 Mbps upload, Wi-Fi 80 Mbps/30 ms, 4G 15 Mbps/76 ms), lost packets old Throughput → new: both good
  0.07% → 0% (packets out of order 17% → 0.1%), Wi-Fi with 2.7% loss 2.4% → 0%, Wi-Fi down to 8 Mbps for 3 s of
  every 10 s 0.4% → 0%, Wi-Fi dead for 1.5 s of every 10 s 2.9% → 1.2% (wifi19: 0.3%). With a weak 4G (8 Mbps,
  irregular delay) and Wi-Fi dead for 0.3 s of every 5 s: Wi-Fi alone 5.9%, wifi18 2.4-2.9%, wifi19 0.3-1.9%; the
  packets that waited arrive 0.25-0.55 s late for about a second after each outage.
  On a phone (S21 Ultra, strong Wi-Fi, 16 Mbps camera upload, wifi18): 4G carried 1-8% of the upload instead of 21%,
  and a ping through the tunnel averaged 34-37 ms (mdev 10-13) instead of 48 ms (mdev 53); one 2-minute run each.
- **On the move** (wifi20, found in a walk test with a phone hotspot and 4G falling to 3G): a network that has just
  come up is used at once. Before, the app looked the server's name up on every new network first; on a hotspot
  that took 5 s or failed, and after a failure the network stayed unused until its next change (77 s in the test).
  Now a server already known to be IPv4 is not looked up again on a network with an IPv4 address, and a bind that
  fails is tried again (after 0.5, 1, 2, 4, 8 s, then every 15 s, for about 75 s) while the network stays up.
  And a client waiting to reconnect (5 s, doubling up to 60 s) tries 0.3 s after a network appears.
- Home's "Using N of M connections" (wifi18) counts the connections that are Active, as the Paths tab shows them.
  Before, it counted only connections downloading more than 1 Mbps, so it said 0 during an upload or while idle.
- Starts again after a reboot. Shows a silent "VPN only on Wi-Fi" notification while watching.
- **Sign in with account** (wifi13, Setup and Settings → Server): for a server with mqvpn-admin (`admin/`). Type the
  server (domain or IP, e.g. `vpn.example.com` or `https://example.com/vpn`), the shared username and password, and a
  device name (prefilled with the phone model). The app sends them once to `https://SERVER/api/enroll` and gets this
  phone's own connection link, which goes through the usual "Add this server?" prompt. When the admin must approve new
  devices it shows "Waiting for approval" and asks again every 10 s while open. The password is never stored; the same
  phone signing in again gets the same connection. Settings → "Sign out" forgets the access key on the phone. The
  server address is never prefilled. The sign-in page needs a trusted HTTPS certificate (Let's Encrypt, done by mqvpn-admin).

Phone setup (once):
1. Turn **Always-on VPN off** for every VPN app (Settings → Connections → More connection settings → VPN → gear).
2. Install the APK, tap Sign in with account (or paste the connection link, or tap Scan QR code), tap Connect once (grants the VPN permission).
3. Turn on Settings → "VPN only on Wi-Fi" and allow "Battery: Unrestricted" when asked
   (otherwise Android blocks a background app from starting the VPN).
   On Xiaomi/HyperOS also set the app's Battery saver to "No restrictions" and turn Autostart on. The app cannot read
   those settings, so the red battery line may stay; tap "Hide" once the phone is set up.

Android's own Always-on VPN (instead of "VPN only on Wi-Fi"): since wifi11 the app connects with the saved server when
Android starts it (after a reboot, or when Always-on is switched on), and the "Always-on VPN" row then shows On.

Package id is `org.mqvpn.app.wifi`, app name "mqvpn Wi-Fi", so it installs next to the official app.
Only one VPN runs at a time: uninstall or stop using the official app on that phone.

Build: `.github/workflows/wifi-apk.yml` (branch `wifi-only`) signs the APK with the owner's key from the repo secrets MQVPN_WIFI_KEYSTORE_B64 / MQVPN_WIFI_KEYSTORE_PASSWORD and publishes a release (unsigned draft if the secrets are missing).
