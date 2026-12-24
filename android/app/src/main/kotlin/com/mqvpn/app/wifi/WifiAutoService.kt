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
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * Watches Wi-Fi and drives the tunnel: connect when a Wi-Fi network is up, disconnect when
 * no Wi-Fi is left for [WifiAuto.DISCONNECT_DELAY_MS]. While the tunnel runs, mqvpn still
 * bonds Wi-Fi with 4G as configured; this only decides when the tunnel exists at all.
 *
 * While on Wi-Fi a tunnel turned off by hand is turned back on after
 * [WifiAuto.RECONNECT_DELAY_MS]; switching "VPN only on Wi-Fi" off is how the user keeps it off.
 */
@AndroidEntryPoint
class WifiAutoService : Service() {

    @Inject lateinit var repository: SettingsRepository
    @Inject lateinit var manager: MqvpnManager

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val wifi = HashSet<Network>()
    private var pending: Job? = null
    private var retry: Job? = null
    private var disconnectJob: Job? = null
    private var callback: ConnectivityManager.NetworkCallback? = null
    private var started = false

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        val nm = getSystemService<NotificationManager>()!!
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL_ID, "Wi-Fi auto-connect", NotificationManager.IMPORTANCE_MIN),
        )
        try {
            ServiceCompat.startForeground(
                this, NOTIFICATION_ID, status("Watching Wi-Fi"),
                ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
            )
        } catch (e: Exception) {
            // Android 12+ refuses a foreground start from the background (for example when it
            // brings this service back after clearing memory) unless battery optimization is
            // off for the app. Stop instead of crashing; opening the app starts it again.
            Log.w(TAG, "foreground start refused; stopping", e)
            _statusText.value = "Stopped by Android in the background. Set Battery to Unrestricted for this app."
            stopSelf()
            return
        }
        started = true
        _statusText.value = "Watching Wi-Fi"
        register()
        // Also catches a tunnel started by hand (or by the system) while there is no Wi-Fi.
        scope.launch {
            manager.vpnState.collect { state ->
                scheduleDisconnectIfNeeded()
                if (state is MqvpnState.Disconnected) scheduleReconnectIfNeeded()
            }
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (!started || !WifiAuto.isEnabled(this)) {
            stopSelf()
            return START_NOT_STICKY
        }
        return START_STICKY
    }

    override fun onDestroy() {
        callback?.let { getSystemService<ConnectivityManager>()?.unregisterNetworkCallback(it) }
        callback = null
        scope.cancel()
        if (started) _statusText.value = null
        super.onDestroy()
    }

    private fun register() {
        val cm = getSystemService<ConnectivityManager>()!!
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                scope.launch { if (wifi.add(network) && wifi.size == 1) onWifiUp() }
            }

            override fun onLost(network: Network) {
                scope.launch { if (wifi.remove(network) && wifi.isEmpty()) onWifiGone() }
            }
        }
        // Wi-Fi networks only: the tunnel's own VPN network and mobile data never match.
        val req = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .build()
        cm.registerNetworkCallback(req, cb)
        callback = cb
        // Started with no Wi-Fi at all (onAvailable never fires): end a tunnel running on 4G.
        scope.launch {
            delay(2_000)
            if (wifi.isEmpty()) onWifiGone()
        }
    }

    private fun onWifiUp() {
        pending?.cancel()
        disconnectJob?.cancel()
        updateStatus("On Wi-Fi")
        pending = scope.launch {
            delay(WifiAuto.CONNECT_DELAY_MS)
            connectIfIdle(fromWifiChange = true)
        }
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
        if (wifi.isNotEmpty() || !isSessionUp()) return
        if (disconnectJob?.isActive == true) return
        updateStatus("No Wi-Fi: VPN turns off in ${WifiAuto.DISCONNECT_DELAY_MS / 1000} s")
        disconnectJob = scope.launch {
            delay(WifiAuto.DISCONNECT_DELAY_MS)
            if (wifi.isEmpty() && isSessionUp()) {
                Log.i(TAG, "No Wi-Fi for ${WifiAuto.DISCONNECT_DELAY_MS / 1000}s: disconnecting")
                manager.disconnect()
                updateStatus("No Wi-Fi: VPN off")
            }
        }
    }

    /** On Wi-Fi and the tunnel went off (turned off by hand): turn it back on shortly. */
    private fun scheduleReconnectIfNeeded() {
        if (wifi.isEmpty() || pending?.isActive == true) return
        updateStatus("On Wi-Fi: VPN turns back on in ${WifiAuto.RECONNECT_DELAY_MS / 1000} s")
        pending = scope.launch {
            delay(WifiAuto.RECONNECT_DELAY_MS)
            connectIfIdle(fromWifiChange = false)
        }
    }

    private fun startRetryLoop() {
        if (retry?.isActive == true) return
        retry = scope.launch {
            while (true) {
                delay(WifiAuto.RETRY_MS)
                if (wifi.isEmpty()) break
                // After a failure; a manual Disconnect is handled by scheduleReconnectIfNeeded.
                if (manager.vpnState.value is MqvpnState.Error) connectIfIdle(fromWifiChange = false)
            }
        }
    }

    private fun isSessionUp(): Boolean = when (manager.vpnState.value) {
        is MqvpnState.Connected, is MqvpnState.Connecting, is MqvpnState.Reconnecting -> true
        else -> false
    }

    private suspend fun connectIfIdle(fromWifiChange: Boolean) {
        if (wifi.isEmpty() || isSessionUp()) return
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
            Log.i(TAG, "Wi-Fi up: connecting (wifiChange=$fromWifiChange)")
            manager.connect(settings.toMqvpnConfig(), MyVpnService::class.java)
            updateStatus("On Wi-Fi: VPN on")
        } catch (t: Throwable) {
            // Usually ForegroundServiceStartNotAllowedException: battery optimization is on.
            Log.w(TAG, "auto-connect failed", t)
            updateStatus("Could not connect: set Battery to Unrestricted for this app")
        }
    }

    private fun updateStatus(text: String) {
        _statusText.value = text
        getSystemService<NotificationManager>()?.notify(NOTIFICATION_ID, status(text))
    }

    private fun status(text: String): Notification {
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle("VPN only on Wi-Fi")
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

        private val _statusText = MutableStateFlow<String?>(null)

        /**
         * What the watcher is doing right now, for the app's own screen: its notification can
         * be hidden or not allowed. Null while the watcher is not running.
         */
        val statusText: StateFlow<String?> = _statusText.asStateFlow()
    }
}
