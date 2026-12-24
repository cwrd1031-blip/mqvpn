// SPDX-License-Identifier: Apache-2.0
// Wi-Fi-only auto-connect (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.wifi

import android.content.Intent
import android.provider.Settings
import android.widget.Toast
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.text.font.FontWeight
import com.mqvpn.app.service.MyVpnService
import kotlinx.coroutines.delay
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
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.mqvpn.app.ui.components.Hairline
import com.mqvpn.app.ui.components.SectionLabel
import com.mqvpn.app.ui.components.ToggleRow
import com.mqvpn.app.ui.theme.LocalMqColors

/**
 * Settings card: Android's Always-on VPN (status + shortcut; only the user can switch it, in
 * Android's settings) and the "VPN only on Wi-Fi" switch. Always usable, also while connected.
 */
@Composable
fun WifiAutoSection(card: @Composable (@Composable () -> Unit) -> Unit) {
    val ctx = LocalContext.current
    val c = LocalMqColors.current
    var on by remember { mutableStateOf(WifiAuto.isEnabled(ctx)) }
    var systemAlwaysOn by remember { mutableStateOf(MyVpnService.systemAlwaysOn()) }
    var batteryOk by remember { mutableStateOf(WifiAuto.ignoresBatteryOptimizations(ctx)) }
    var warningHidden by remember { mutableStateOf(WifiAuto.isBatteryWarningHidden(ctx)) }
    val watcher by WifiAutoService.statusText.collectAsStateWithLifecycle()
    fun refresh() {
        batteryOk = WifiAuto.ignoresBatteryOptimizations(ctx)
        systemAlwaysOn = MyVpnService.systemAlwaysOn()
        // The two contradict each other (Android reconnects whatever Wi-Fi only disconnects).
        if (systemAlwaysOn == true && WifiAuto.isEnabled(ctx)) WifiAuto.setEnabled(ctx, false)
        on = WifiAuto.isEnabled(ctx)
    }
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) { refresh() }
    // Coming back from Android's settings, the system needs a moment to (re)start the service.
    LaunchedEffect(Unit) {
        while (true) {
            delay(2_000)
            refresh()
        }
    }

    Column(verticalArrangement = Arrangement.spacedBy(7.dp)) {
        SectionLabel("Auto-connect")
        card {
            Column {
                Row(
                    Modifier.fillMaxWidth().clickable {
                        runCatching {
                            ctx.startActivity(
                                Intent(Settings.ACTION_VPN_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                            )
                        }.onFailure {
                            Toast.makeText(ctx, "This device has no VPN settings screen", Toast.LENGTH_LONG).show()
                        }
                    }.padding(vertical = 11.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Column(Modifier.weight(1f)) {
                        Text("Always-on VPN", color = c.text, fontSize = 13.sp)
                        Text(
                            "Set in Android's VPN settings: tap here, then tap mqvpn Wi-Fi (or the gear next to it). " +
                                "Android then keeps the VPN connected by itself. " +
                                "While it is on, VPN only on Wi-Fi is switched off.",
                            color = c.t2, fontSize = 11.sp, lineHeight = 15.sp,
                            modifier = Modifier.padding(top = 2.dp),
                        )
                    }
                    when (systemAlwaysOn) {
                        true -> Text("On", color = c.green, fontSize = 13.sp, fontWeight = FontWeight.SemiBold)
                        false -> Text("Off", color = c.t2, fontSize = 13.sp)
                        null -> Text("Check", color = c.t2, fontSize = 13.sp)
                    }
                    Text("›", color = c.t2, fontSize = 18.sp)
                }
                Hairline()
                val warn = on && !batteryOk && !warningHidden
                ToggleRow(
                    "VPN only on Wi-Fi",
                    "Connect by itself when the phone joins Wi-Fi. With no Wi-Fi the VPN is turned off after 30 s, also if started by hand.",
                    on, enabled = systemAlwaysOn != true, last = !warn,
                ) { v ->
                    WifiAuto.setEnabled(ctx, v)
                    on = v
                    if (v && !WifiAuto.ignoresBatteryOptimizations(ctx)) {
                        runCatching { ctx.startActivity(WifiAuto.batteryOptimizationIntent(ctx)) }
                    }
                }
                // The same line as the watcher's notification, for when that one is hidden or not allowed.
                val now = watcher
                if (on && now != null) {
                    Text(
                        "Now: $now", color = c.t2, fontSize = 11.sp, lineHeight = 15.sp,
                        modifier = Modifier.padding(top = if (warn) 8.dp else 0.dp, bottom = 8.dp),
                    )
                    if (warn) Hairline()
                }
                if (warn) {
                    Column(Modifier.padding(vertical = 8.dp)) {
                        Text(
                            "Battery optimization looks on, so Android may block connecting while the screen is off. " +
                                "Some phones (Xiaomi and others) use their own battery setting: if you already set " +
                                "this app to no restrictions there, hide this warning.",
                            color = c.red, fontSize = 12.sp, lineHeight = 16.sp,
                        )
                        Row {
                            TextButton({ runCatching { ctx.startActivity(WifiAuto.batteryOptimizationIntent(ctx)) } }) {
                                Text("Allow (Battery: Unrestricted)", color = c.accent, fontSize = 12.sp)
                            }
                            TextButton({
                                WifiAuto.hideBatteryWarning(ctx)
                                warningHidden = true
                            }) { Text("Hide", color = c.accent, fontSize = 12.sp) }
                        }
                    }
                }
            }
        }
    }
}
