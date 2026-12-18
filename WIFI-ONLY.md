# mqvpn Wi-Fi (VPN only on Wi-Fi)

A build of the open-source mqvpn Android app (Apache-2.0, https://github.com/mqvpn/mqvpn,
tag `v0.24.0`) with two added features: **VPN only on Wi-Fi** and **Scan QR code** (import a connection link from its QR code; portrait camera screen with the zxing-cpp decoder bundled in the app, works without Google Play services; asks for the camera permission on first use).

- Settings → Auto-connect → "Always-on VPN": keeps the VPN connected on any network (after a restart, and again 5 s after any disconnect, also a manual one; turn the switch off to disconnect). Turning it on turns "VPN only on Wi-Fi" off and the other way round. Below it, "Open Android VPN settings" leads to Android's own Always-on VPN (most reliable; when it is on, the app switches VPN only on Wi-Fi off by itself).
- Settings → Auto-connect → "VPN only on Wi-Fi" (can be switched while connected).
- When the phone joins any Wi-Fi: waits 3 s, then connects with the saved server settings.
- With no Wi-Fi for 30 s the VPN is turned off, also a session started by hand on 4G (short Wi-Fi drops are still covered by 4G bonding).
- A manual Disconnect is respected until Wi-Fi comes back. After a connection error it retries every 60 s while on Wi-Fi.
- Starts again after a reboot. Shows a silent "VPN only on Wi-Fi" notification while watching.

Phone setup (once):
1. Turn **Always-on VPN off** for every VPN app (Settings → Connections → More connection settings → VPN → gear).
2. Install the APK, paste the connection link (or tap Scan QR code), tap Connect once (grants the VPN permission).
3. Turn on Settings → "VPN only on Wi-Fi" and allow "Battery: Unrestricted" when asked
   (otherwise Android blocks a background app from starting the VPN).

Package id is `org.mqvpn.app.wifi`, app name "mqvpn Wi-Fi", so it installs next to the official app.
Only one VPN runs at a time: uninstall or stop using the official app on that phone.

Build: `.github/workflows/wifi-apk.yml` (branch `wifi-only`) signs the APK with the owner's key from the repo secrets MQVPN_WIFI_KEYSTORE_B64 / MQVPN_WIFI_KEYSTORE_PASSWORD and publishes a release (unsigned draft if the secrets are missing).
