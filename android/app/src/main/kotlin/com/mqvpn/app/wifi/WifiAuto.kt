// SPDX-License-Identifier: Apache-2.0
// Wi-Fi-only auto-connect (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.wifi

import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.PowerManager
import android.provider.Settings
import androidx.core.content.ContextCompat
import androidx.core.content.getSystemService

/**
 * The on/off switch for "connect only while on Wi-Fi". Kept outside DemoSettings so it
 * can be flipped while a session is live (DemoSettings are locked then).
 */
object WifiAuto {
    private const val PREFS = "wifi_auto"
    private const val KEY_ENABLED = "enabled"
    private const val KEY_ALWAYS_ON = "always_on"

    /** Always-on: wait this long after a session ended before connecting again. */
    const val RECONNECT_DELAY_MS = 5_000L

    /** Wait this long on a fresh Wi-Fi before connecting (Wi-Fi often flaps while joining). */
    const val CONNECT_DELAY_MS = 3_000L

    /**
     * Wait this long after the last Wi-Fi went away before disconnecting. Short Wi-Fi drops
     * are what bonding covers over 4G; only a lasting loss (left the building) ends the VPN.
     */
    const val DISCONNECT_DELAY_MS = 30_000L

    /** While on Wi-Fi and the session ended in an error, try again this often. */
    const val RETRY_MS = 60_000L

    private fun prefs(ctx: Context) = ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    /** "VPN only on Wi-Fi". */
    fun isEnabled(ctx: Context): Boolean = prefs(ctx).getBoolean(KEY_ENABLED, false)

    /** "Always-on VPN": keep the tunnel up on any network. */
    fun isAlwaysOn(ctx: Context): Boolean = prefs(ctx).getBoolean(KEY_ALWAYS_ON, false)

    /** The two switches contradict each other, so turning one on turns the other off. */
    fun setEnabled(ctx: Context, on: Boolean) {
        val e = prefs(ctx).edit().putBoolean(KEY_ENABLED, on)
        if (on) e.putBoolean(KEY_ALWAYS_ON, false)
        e.apply()
        sync(ctx)
    }

    fun setAlwaysOn(ctx: Context, on: Boolean) {
        val e = prefs(ctx).edit().putBoolean(KEY_ALWAYS_ON, on)
        if (on) e.putBoolean(KEY_ENABLED, false)
        e.apply()
        sync(ctx)
    }

    /** Starts or stops the watcher to match the switches. Call from a foreground context or boot. */
    fun sync(ctx: Context) {
        val i = Intent(ctx, WifiAutoService::class.java)
        if (isEnabled(ctx) || isAlwaysOn(ctx)) {
            try {
                ContextCompat.startForegroundService(ctx, i)
            } catch (_: Exception) {
                // Background start refused (no exemption right now); the next app open retries.
            }
        } else {
            ctx.stopService(i)
        }
    }

    /**
     * Android only lets a background app start the VPN service if battery optimization is
     * off for it, so the watcher can connect when Wi-Fi appears with the screen off.
     */
    fun ignoresBatteryOptimizations(ctx: Context): Boolean =
        ctx.getSystemService<PowerManager>()?.isIgnoringBatteryOptimizations(ctx.packageName) == true

    @SuppressLint("BatteryLife")
    fun batteryOptimizationIntent(ctx: Context): Intent =
        Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:${ctx.packageName}"))
}
