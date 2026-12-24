// SPDX-License-Identifier: Apache-2.0
// Quick Settings tile (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.service

import android.app.PendingIntent
import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.os.IBinder
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import android.util.Log
import com.mqvpn.app.R
import com.mqvpn.app.data.SettingsRepository
import com.mqvpn.app.ui.MainActivity
import com.mqvpn.sdk.core.MqvpnManager
import com.mqvpn.sdk.core.model.MqvpnState
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * Quick Settings tile that turns the VPN on and off, the way WireGuard's QuickTileService
 * does: a tap toggles the tunnel with the saved server; if that is not possible yet (no VPN
 * permission, no server set up) the tap opens the app instead.
 */
@AndroidEntryPoint
class VpnTileService : TileService() {

    @Inject lateinit var repository: SettingsRepository
    @Inject lateinit var manager: MqvpnManager

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private var listening: Job? = null

    // Same guard as WireGuard: some devices throw from TileService.onBind.
    override fun onBind(intent: Intent): IBinder? = try {
        super.onBind(intent)
    } catch (t: Throwable) {
        Log.d(TAG, "Failed to bind TileService", t)
        null
    }

    override fun onStartListening() {
        listening?.cancel()
        listening = scope.launch { manager.vpnState.collect { render(it) } }
    }

    override fun onStopListening() {
        listening?.cancel()
        listening = null
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }

    override fun onClick() {
        // On a locked phone Android asks for the unlock first (as WireGuard's tile does):
        // nobody can turn the VPN off from the lock screen.
        if (isLocked) unlockAndRun { toggle() } else toggle()
    }

    private fun toggle() {
        when (manager.vpnState.value) {
            is MqvpnState.Connected, is MqvpnState.Connecting, is MqvpnState.Reconnecting -> manager.disconnect()
            else -> scope.launch { connectOrOpenApp() }
        }
    }

    private suspend fun connectOrOpenApp() {
        val settings = repository.settings.first()
        val ready = VpnService.prepare(this) == null &&
            settings.serverAddress.isNotBlank() && settings.isValid()
        if (!ready) {
            openApp()
            return
        }
        try {
            manager.connect(settings.toMqvpnConfig(), MyVpnService::class.java)
        } catch (t: Throwable) {
            Log.w(TAG, "tile connect failed", t)
            openApp()
        }
    }

    private fun openApp() {
        val intent = Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startActivityAndCollapse(PendingIntent.getActivity(this, 0, intent, PendingIntent.FLAG_IMMUTABLE))
        } else {
            @Suppress("DEPRECATION", "StartActivityAndCollapseDeprecated")
            startActivityAndCollapse(intent)
        }
    }

    private fun render(state: MqvpnState) {
        val tile = qsTile ?: return
        val (tileState, text) = when (state) {
            is MqvpnState.Connected -> Tile.STATE_ACTIVE to "Connected"
            is MqvpnState.Connecting -> Tile.STATE_ACTIVE to "Connecting..."
            is MqvpnState.Reconnecting -> Tile.STATE_ACTIVE to "Reconnecting..."
            is MqvpnState.Error -> Tile.STATE_INACTIVE to "Error"
            is MqvpnState.Disconnected -> Tile.STATE_INACTIVE to "Off"
        }
        tile.state = tileState
        tile.label = getString(R.string.app_name)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) tile.subtitle = text
        tile.updateTile()
    }

    companion object {
        private const val TAG = "VpnTile"
    }
}
