// SPDX-License-Identifier: Apache-2.0
// Wi-Fi-only auto-connect (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.wifi

import android.content.Intent
import android.provider.Settings
import android.widget.Toast
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import com.mqvpn.app.ui.components.Hairline
import com.mqvpn.app.ui.components.SectionLabel
import com.mqvpn.app.ui.components.ToggleRow
import com.mqvpn.app.ui.theme.LocalMqColors

/** Settings card for "Always-on VPN" and "VPN only on Wi-Fi". Always editable, also while connected. */
@Composable
fun WifiAutoSection(card: @Composable (@Composable () -> Unit) -> Unit) {
    val ctx = LocalContext.current
    val c = LocalMqColors.current
    var always by remember { mutableStateOf(WifiAuto.isAlwaysOn(ctx)) }
    var on by remember { mutableStateOf(WifiAuto.isEnabled(ctx)) }
    var batteryOk by remember { mutableStateOf(WifiAuto.ignoresBatteryOptimizations(ctx)) }
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) {
        batteryOk = WifiAuto.ignoresBatteryOptimizations(ctx)
        // The VPN service may have switched Wi-Fi only off (system Always-on VPN detected).
        always = WifiAuto.isAlwaysOn(ctx)
        on = WifiAuto.isEnabled(ctx)
    }
    fun askBattery() {
        if (!WifiAuto.ignoresBatteryOptimizations(ctx)) {
            runCatching { ctx.startActivity(WifiAuto.batteryOptimizationIntent(ctx)) }
        }
    }
    val warn = (always || on) && !batteryOk

    Column(verticalArrangement = Arrangement.spacedBy(7.dp)) {
        SectionLabel("Auto-connect")
        card {
            Column {
                ToggleRow(
                    "Always-on VPN",
                    "Keep the VPN connected on any network: connects after a restart and again after " +
                        "any disconnect. Turn this off to disconnect.",
                    always, enabled = true, last = true,
                ) { v ->
                    WifiAuto.setAlwaysOn(ctx, v)
                    always = v
                    if (v) { on = false; askBattery() }
                }
                // Same approach as WireGuard / Mullvad / OpenVPN for Android: the system setting
                // is the most robust always-on, but only the user can switch it.
                Column(Modifier.padding(bottom = 8.dp)) {
                    Text(
                        "Most reliable: Android's own Always-on VPN (tap the gear next to mqvpn Wi-Fi). " +
                            "Android then keeps the VPN up itself and can block traffic without it. " +
                            "Turning it on switches VPN only on Wi-Fi off.",
                        color = c.t2, fontSize = 11.sp, lineHeight = 15.sp,
                    )
                    TextButton({
                        runCatching {
                            ctx.startActivity(
                                Intent(Settings.ACTION_VPN_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                            )
                        }.onFailure {
                            Toast.makeText(ctx, "This device has no VPN settings screen", Toast.LENGTH_LONG).show()
                        }
                    }) { Text("Open Android VPN settings", color = c.accent, fontSize = 12.sp) }
                }
                Hairline()
                ToggleRow(
                    "VPN only on Wi-Fi",
                    "Connect by itself when the phone joins Wi-Fi. With no Wi-Fi the VPN is turned off after 30 s, also if started by hand. " +
                        "Keep Android's own Always-on VPN setting off.",
                    on, enabled = true, last = !warn,
                ) { v ->
                    WifiAuto.setEnabled(ctx, v)
                    on = v
                    if (v) { always = false; askBattery() }
                }
                if (warn) {
                    Column(Modifier.padding(vertical = 8.dp)) {
                        Text(
                            "Battery optimization is on, so Android may block connecting while the screen is off.",
                            color = c.red, fontSize = 12.sp, lineHeight = 16.sp,
                        )
                        TextButton({ runCatching { ctx.startActivity(WifiAuto.batteryOptimizationIntent(ctx)) } }) {
                            Text("Allow (Battery: Unrestricted)", color = c.accent, fontSize = 12.sp)
                        }
                    }
                }
            }
        }
    }
}
