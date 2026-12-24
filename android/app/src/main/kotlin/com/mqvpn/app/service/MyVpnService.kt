// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 mp0rta and mqvpn contributors

package com.mqvpn.app.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.ParcelFileDescriptor
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.content.getSystemService
import com.mqvpn.app.R
import com.mqvpn.app.data.SettingsRepository
import com.mqvpn.app.wifi.WifiAuto
import com.mqvpn.sdk.core.MqvpnVpnService
import com.mqvpn.sdk.core.model.MqvpnConfig
import com.mqvpn.sdk.core.model.MqvpnState
import com.mqvpn.sdk.core.model.TunnelInfo
import dagger.hilt.EntryPoint
import dagger.hilt.InstallIn
import dagger.hilt.android.EntryPointAccessors
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking

class MyVpnService : MqvpnVpnService() {

    override fun onCreate() {
        super.onCreate()
        instance = this
        createNotificationChannel()
    }

    override fun onDestroy() {
        if (instance === this) instance = null
        super.onDestroy()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val config = resolveConfig(intent) ?: alwaysOnConfig() ?: run {
            stopSelf()
            return START_NOT_STICKY
        }

        // Local modification: Android's own Always-on VPN and "VPN only on Wi-Fi" contradict
        // each other (the system reconnects whatever the watcher disconnects), so the system
        // setting wins and the Wi-Fi-only switch turns itself off.
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q && isAlwaysOn && WifiAuto.isEnabled(this)) {
            Log.i(TAG, "System Always-on VPN is on: turning VPN only on Wi-Fi off")
            WifiAuto.setEnabled(this, false)
        }

        startForeground(
            NOTIFICATION_ID,
            buildNotification("Connecting..."),
            ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
        )

        startTunnel(config)
        return START_STICKY
    }

    /**
     * Local modification: Android's Always-on VPN starts this service by itself, with no
     * config in the intent. Like OpenVPN for Android (default profile) and WireGuard (restore
     * the saved tunnel), connect with the server saved in the app's settings. Null when this
     * is not an always-on start or no usable server is saved.
     */
    private fun alwaysOnConfig(): MqvpnConfig? {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q && !isAlwaysOn) return null
        return try {
            val repo = EntryPointAccessors
                .fromApplication(applicationContext, SettingsEntryPoint::class.java)
                .settingsRepository()
            // One small DataStore read, usually already in memory.
            val settings = runBlocking { repo.settings.first() }
            if (settings.serverAddress.isBlank() || !settings.isValid()) {
                Log.w(TAG, "Always-on start but no usable server is saved")
                null
            } else {
                Log.i(TAG, "Always-on start: connecting with the saved server")
                settings.toMqvpnConfig()
            }
        } catch (t: Throwable) {
            Log.e(TAG, "Always-on start failed to read settings", t)
            null
        }
    }

    @EntryPoint
    @InstallIn(SingletonComponent::class)
    interface SettingsEntryPoint {
        fun settingsRepository(): SettingsRepository
    }

    override fun onCreateTun(info: TunnelInfo, config: MqvpnConfig): ParcelFileDescriptor {
        val builder = Builder()
            .setSession("mqvpn")
            .addAddress(info.assignedIp, info.prefix)
            .setMtu(info.mtu)

        builder.addRoute("0.0.0.0", 0)

        val ip6 = info.assignedIp6
        if (info.hasV6 && ip6 != null) {
            builder.addAddress(ip6, info.prefix6)
            builder.addRoute("::", 0)
        } else if (blocksIpv6(config)) {
            builder.addRoute("::", 0)
        }

        config.dnsServers.forEach { builder.addDnsServer(it) }

        return builder.establish()
            ?: throw IllegalStateException("VPN permission denied")
    }

    override fun onVpnStateChanged(newState: MqvpnState) {
        when (newState) {
            is MqvpnState.Connected ->
                updateNotification("Connected: ${newState.tunnelInfo.assignedIp}")
            is MqvpnState.Reconnecting ->
                updateNotification("Reconnecting...")
            // Both terminal states remove the notification (the app UI shows
            // the error). cancel() too: a notification re-posted via notify()
            // can survive stopForeground (seen on Android 16).
            is MqvpnState.Disconnected,
            is MqvpnState.Error -> {
                stopForeground(STOP_FOREGROUND_REMOVE)
                getSystemService<NotificationManager>()?.cancel(NOTIFICATION_ID)
                stopSelf()
            }
            else -> {}
        }
    }

    override fun onLog(level: Int, message: String) {
        when (level) {
            0 -> Log.d(TAG, message)
            1 -> Log.i(TAG, message)
            2 -> Log.w(TAG, message)
            3 -> Log.e(TAG, message)
        }
    }

    override fun onReconnectScheduled(delaySec: Int) {
        updateNotification("Reconnecting in ${delaySec}s...")
    }

    // --- Notifications ---

    private fun createNotificationChannel() {
        val channel = NotificationChannel(
            CHANNEL_ID,
            getString(R.string.notification_channel_name),
            NotificationManager.IMPORTANCE_LOW,
        )
        getSystemService<NotificationManager>()?.createNotificationChannel(channel)
    }

    private fun buildNotification(text: String): Notification {
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle(getString(R.string.app_name))
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_vpn)
            .setOngoing(true)
            .build()
    }

    private fun updateNotification(text: String) {
        getSystemService<NotificationManager>()
            ?.notify(NOTIFICATION_ID, buildNotification(text))
    }

    companion object {
        @Volatile private var instance: MyVpnService? = null

        /**
         * Local modification: whether Android's own Always-on VPN is set to this app. Android
         * only tells the running VPN service (VpnService.isAlwaysOn, API 29+; the approach
         * WireGuard and OpenVPN for Android use). With the setting on, the system keeps the
         * service running, so "no service" reads as off. Null = cannot tell (Android 9 or older).
         */
        fun systemAlwaysOn(): Boolean? {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return null
            return instance?.isAlwaysOn ?: false
        }

        /**
         * Whether a tunnel without IPv6 still takes the IPv6 default route, so that no IPv6 goes around it.
         * Android blocks a family the VPN has nothing of, but an IPv6 DNS server alone lifts that block.
         */
        internal fun blocksIpv6(config: MqvpnConfig): Boolean =
            config.killSwitch || config.dnsServers.any { ':' in it }

        private const val TAG = "MqvpnService"
        private const val CHANNEL_ID = "mqvpn_vpn"
        private const val NOTIFICATION_ID = 1
    }
}
