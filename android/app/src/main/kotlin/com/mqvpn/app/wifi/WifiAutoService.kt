// SPDX-License-Identifier: Apache-2.0
// Wi-Fi-only auto-connect (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.wifi

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.VpnService
import android.os.IBinder
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import androidx.core.content.getSystemService
import com.mqvpn.app.R
import com.mqvpn.app.data.SettingsRepository
import com.mqvpn.app.service.MyVpnService
import com.mqvpn.app.ui.MainActivity
import com.mqvpn.sdk.core.MqvpnManager
import com.mqvpn.sdk.core.model.MqvpnState
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * Keeps the tunnel in the state the user's switch asks for (see [WifiAuto]):
 *
 * - "Always-on VPN": connect whenever any network is up, on boot, and again after any
 *   disconnect (also a manual one) until the switch is turned off.
 * - "VPN only on Wi-Fi": connect when a Wi-Fi network is up, disconnect when no Wi-Fi is
 *   left for [WifiAuto.DISCONNECT_DELAY_MS]. A manual Disconnect is respected until the
 *   next time Wi-Fi comes back.
 *
 * While the tunnel runs, mqvpn still bonds Wi-Fi with 4G as configured; this only decides
 * when the tunnel exists at all.
 */
@AndroidEntryPoint
class WifiAutoService : Service() {

    @Inject lateinit var repository: SettingsRepository
    @Inject lateinit var manager: MqvpnManager

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val wifi = HashSet<Network>()
    private val nets = HashSet<Network>() // every non-VPN network with internet
    private var pending: Job? = null
    private var retry: Job? = null
    private var disconnectJob: Job? = null
    private var wifiCallback: ConnectivityManager.NetworkCallback? = null
    private var anyCallback: ConnectivityManager.NetworkCallback? = null

    private val alwaysOn get() = WifiAuto.isAlwaysOn(this)
    private val title get() = if (alwaysOn) "Always-on VPN" else "VPN only on Wi-Fi"

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        val nm = getSystemService<NotificationManager>()!!
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL_ID, "Auto-connect", NotificationManager.IMPORTANCE_MIN),
        )
        ServiceCompat.startForeground(
            this, NOTIFICATION_ID, status("Watching the network"),
            ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
        )
        register()
        scope.launch {
            manager.vpnState.collect {
                if (alwaysOn) {
                    // Any end of the session (drop, error, manual Disconnect): bring it back.
                    if (!isSessionUp()) scheduleConnect(WifiAuto.RECONNECT_DELAY_MS)
                } else {
                    // Also catches a tunnel started by hand (or by the system) with no Wi-Fi.
                    scheduleDisconnectIfNeeded()
                }
            }
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (!WifiAuto.isAlwaysOn(this) && !WifiAuto.isEnabled(this)) {
            stopSelf()
            return START_NOT_STICKY
        }
        // Also runs when a switch was flipped while the service is up: apply the new mode now.
        scope.launch { applyMode() }
        return START_STICKY
    }

    override fun onDestroy() {
        val cm = getSystemService<ConnectivityManager>()
        wifiCallback?.let { cm?.unregisterNetworkCallback(it) }
        anyCallback?.let { cm?.unregisterNetworkCallback(it) }
        wifiCallback = null
        anyCallback = null
        scope.cancel()
        super.onDestroy()
    }

    private fun register() {
        val cm = getSystemService<ConnectivityManager>()!!
        val wifiCb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                scope.launch { if (wifi.add(network) && wifi.size == 1 && !alwaysOn) onWifiUp() }
            }

            override fun onLost(network: Network) {
                scope.launch { if (wifi.remove(network) && wifi.isEmpty() && !alwaysOn) onWifiGone() }
            }
        }
        // Wi-Fi networks only: the tunnel's own VPN network and mobile data never match.
        cm.registerNetworkCallback(
            NetworkRequest.Builder()
                .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .build(),
            wifiCb,
        )
        wifiCallback = wifiCb

        val anyCb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                scope.launch { if (nets.add(network) && nets.size == 1 && alwaysOn) onNetworkUp() }
            }

            override fun onLost(network: Network) {
                scope.launch {
                    if (nets.remove(network) && nets.isEmpty() && alwaysOn) updateStatus("No network")
                }
            }
        }
        // Any network with internet; a default request excludes VPN networks (NOT_VPN).
        cm.registerNetworkCallback(
            NetworkRequest.Builder().addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET).build(),
            anyCb,
        )
        anyCallback = anyCb
    }

    /** Service start, or a switch was flipped: act on the networks known right now. */
    private suspend fun applyMode() {
        delay(2_000) // let the callbacks report the networks that are already up
        pending?.cancel()
        retry?.cancel()
        disconnectJob?.cancel()
        if (alwaysOn) {
            if (nets.isNotEmpty()) onNetworkUp() else updateStatus("No network")
        } else {
            // No Wi-Fi at all (onAvailable never fires): end a tunnel running on 4G.
            if (wifi.isNotEmpty()) onWifiUp() else onWifiGone()
        }
    }

    // --- Always-on ---

    private fun onNetworkUp() {
        disconnectJob?.cancel()
        if (isSessionUp()) updateStatus("VPN on") else scheduleConnect(WifiAuto.CONNECT_DELAY_MS)
        startRetryLoop()
    }

    private fun scheduleConnect(delayMs: Long) {
        pending?.cancel()
        pending = scope.launch {
            delay(delayMs)
            connectIfIdle()
        }
    }

    // --- Wi-Fi only ---

    private fun onWifiUp() {
        disconnectJob?.cancel()
        updateStatus("On Wi-Fi")
        scheduleConnect(WifiAuto.CONNECT_DELAY_MS)
        startRetryLoop()
    }

    private fun onWifiGone() {
        pending?.cancel()
        retry?.cancel()
        updateStatus("No Wi-Fi")
        scheduleDisconnectIfNeeded()
    }

    /** No Wi-Fi and a tunnel is up (however it was started): end it after the grace period. */
    private fun scheduleDisconnectIfNeeded() {
        if (alwaysOn || wifi.isNotEmpty() || !isSessionUp()) return
        if (disconnectJob?.isActive == true) return
        updateStatus("No Wi-Fi: VPN turns off in ${WifiAuto.DISCONNECT_DELAY_MS / 1000} s")
        disconnectJob = scope.launch {
            delay(WifiAuto.DISCONNECT_DELAY_MS)
            if (!alwaysOn && wifi.isEmpty() && isSessionUp()) {
                Log.i(TAG, "No Wi-Fi for ${WifiAuto.DISCONNECT_DELAY_MS / 1000}s: disconnecting")
                manager.disconnect()
                updateStatus("No Wi-Fi: VPN off")
            }
        }
    }

    // --- Shared ---

    private fun startRetryLoop() {
        if (retry?.isActive == true) return
        retry = scope.launch {
            while (true) {
                delay(WifiAuto.RETRY_MS)
                if (alwaysOn) {
                    if (nets.isEmpty()) break
                    connectIfIdle()
                } else {
                    if (wifi.isEmpty()) break
                    // Only after a failure; a manual Disconnect (state Disconnected) is left alone.
                    if (manager.vpnState.value is MqvpnState.Error) connectIfIdle()
                }
            }
        }
    }

    private fun isSessionUp(): Boolean = when (manager.vpnState.value) {
        is MqvpnState.Connected, is MqvpnState.Connecting, is MqvpnState.Reconnecting -> true
        else -> false
    }

    private suspend fun connectIfIdle() {
        val always = alwaysOn
        if (isSessionUp()) return
        if (if (always) nets.isEmpty() else wifi.isEmpty()) return
        if (VpnService.prepare(this) != null) {
            updateStatus("Open mqvpn and tap Connect once to allow the VPN")
            return
        }
        val settings = repository.settings.first()
        if (settings.serverAddress.isBlank() || !settings.isValid()) {
            updateStatus("Set up the server in mqvpn first")
            return
        }
        try {
            Log.i(TAG, "auto-connect (alwaysOn=$always)")
            manager.connect(settings.toMqvpnConfig(), MyVpnService::class.java)
            updateStatus(if (always) "VPN on" else "On Wi-Fi: VPN on")
        } catch (t: Throwable) {
            // Usually ForegroundServiceStartNotAllowedException: battery optimization is on.
            Log.w(TAG, "auto-connect failed", t)
            updateStatus("Could not connect: set Battery to Unrestricted for this app")
        }
    }

    private fun updateStatus(text: String) {
        getSystemService<NotificationManager>()?.notify(NOTIFICATION_ID, status(text))
    }

    private fun status(text: String): Notification {
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle(title)
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_vpn)
            .setOngoing(true)
            .setContentIntent(open)
            .setPriority(NotificationCompat.PRIORITY_MIN)
            .build()
    }

    companion object {
        private const val TAG = "WifiAuto"
        private const val CHANNEL_ID = "mqvpn_wifi_auto"
        private const val NOTIFICATION_ID = 2
    }
}
