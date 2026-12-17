// SPDX-License-Identifier: Apache-2.0
// Wi-Fi-only auto-connect (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.wifi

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

/** Settings card for "VPN only on Wi-Fi". Always editable, also while connected. */
@Composable
fun WifiAutoSection(card: @Composable (@Composable () -> Unit) -> Unit) {
    val ctx = LocalContext.current
    val c = LocalMqColors.current
    var on by remember { mutableStateOf(WifiAuto.isEnabled(ctx)) }
    var batteryOk by remember { mutableStateOf(WifiAuto.ignoresBatteryOptimizations(ctx)) }
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) {
        batteryOk = WifiAuto.ignoresBatteryOptimizations(ctx)
    }

    Column(verticalArrangement = Arrangement.spacedBy(7.dp)) {
        SectionLabel("Wi-Fi")
        card {
            Column {
                ToggleRow(
                    "VPN only on Wi-Fi",
                    "Connect by itself when the phone joins Wi-Fi. With no Wi-Fi the VPN is turned off after 30 s, also if started by hand. " +
                        "Turn Always-on VPN off in Android settings.",
                    on, enabled = true, last = on && batteryOk,
                ) { v ->
                    WifiAuto.setEnabled(ctx, v)
                    on = v
                    if (v && !WifiAuto.ignoresBatteryOptimizations(ctx)) {
                        runCatching { ctx.startActivity(WifiAuto.batteryOptimizationIntent(ctx)) }
                    }
                }
                if (on && !batteryOk) {
                    Hairline()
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
