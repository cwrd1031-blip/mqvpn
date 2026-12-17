// SPDX-License-Identifier: Apache-2.0
// Wi-Fi-only auto-connect (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.wifi

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/** Restarts the Wi-Fi watcher after a reboot or an app update, if the switch is on. */
class WifiAutoBootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_BOOT_COMPLETED,
            Intent.ACTION_LOCKED_BOOT_COMPLETED,
            Intent.ACTION_MY_PACKAGE_REPLACED -> WifiAuto.sync(context)
        }
    }
}
