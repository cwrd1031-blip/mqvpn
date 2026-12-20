# mqvpn Wi-Fi (VPN only on Wi-Fi)

A build of the open-source mqvpn Android app (Apache-2.0, https://github.com/mqvpn/mqvpn,
tag `v0.24.0`) with two added features: **VPN only on Wi-Fi** and **Scan QR code** (import a connection link from its QR code; portrait camera screen with the zxing-cpp decoder bundled in the app, works without Google Play services; asks for the camera permission on first use).

- Quick Settings tile "mqvpn Wi-Fi": add it from the Quick Settings edit screen; a tap turns the VPN on/off with the saved server (opens the app if the VPN permission or server is missing).
- Settings → Auto-connect → "Always-on VPN": shows whether Android's own Always-on VPN is set to this app (On/Off, Android 10+) and opens Android's VPN settings when tapped; only the user can switch it there. While it is on, the app switches "VPN only on Wi-Fi" off by itself.
- Settings → Auto-connect → "VPN only on Wi-Fi" (can be switched while connected).
- When the phone joins any Wi-Fi: waits 3 s, then connects with the saved server settings.
- With no Wi-Fi for 30 s the VPN is turned off, also a session started by hand on 4G (short Wi-Fi drops are still covered by 4G bonding).
- While on Wi-Fi, a VPN turned off by hand turns itself back on after 5 s (the Home screen says so in an orange note); to keep it off, switch "VPN only on Wi-Fi" off. After a connection error it retries every 60 s while on Wi-Fi.
- Starts again after a reboot. Shows a silent "VPN only on Wi-Fi" notification while watching.

Phone setup (once):
1. Turn **Always-on VPN off** for every VPN app (Settings → Connections → More connection settings → VPN → gear).
2. Install the APK, paste the connection link (or tap Scan QR code), tap Connect once (grants the VPN permission).
3. Turn on Settings → "VPN only on Wi-Fi" and allow "Battery: Unrestricted" when asked
   (otherwise Android blocks a background app from starting the VPN).
   On Xiaomi/HyperOS also set the app's Battery saver to "No restrictions" and turn Autostart on. The app cannot read
   those settings, so the red battery line may stay; tap "Hide" once the phone is set up.

Android's own Always-on VPN (instead of "VPN only on Wi-Fi"): since wifi11 the app connects with the saved server when
Android starts it (after a reboot, or when Always-on is switched on), and the "Always-on VPN" row then shows On.

Package id is `org.mqvpn.app.wifi`, app name "mqvpn Wi-Fi", so it installs next to the official app.
Only one VPN runs at a time: uninstall or stop using the official app on that phone.

Build: `.github/workflows/wifi-apk.yml` (branch `wifi-only`) signs the APK with the owner's key from the repo secrets MQVPN_WIFI_KEYSTORE_B64 / MQVPN_WIFI_KEYSTORE_PASSWORD and publishes a release (unsigned draft if the secrets are missing).
