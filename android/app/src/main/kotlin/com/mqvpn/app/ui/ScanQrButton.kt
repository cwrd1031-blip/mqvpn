// SPDX-License-Identifier: Apache-2.0
// QR scan for connection links (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.ui

import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.sp
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import androidx.activity.compose.rememberLauncherForActivityResult
import com.mqvpn.app.ui.theme.LocalMqColors

/**
 * Scans an mqvpn:// QR code with the ZXing scanner bundled in the app (works without Google
 * Play services) and hands the text to the same import flow as "Paste connection link".
 * The scanner asks for the camera permission the first time it opens.
 */
@Composable
fun ScanQrButton(settingsVm: SettingsViewModel, modifier: Modifier = Modifier) {
    val c = LocalMqColors.current
    val launcher = rememberLauncherForActivityResult(ScanContract()) { result ->
        // contents is null when the user backed out: nothing to offer then.
        result.contents?.let { settingsVm.offerLink(it) }
    }
    TextButton(
        {
            launcher.launch(
                ScanOptions()
                    .setDesiredBarcodeFormats(ScanOptions.QR_CODE)
                    .setPrompt("Scan the mqvpn connection QR code")
                    .setBeepEnabled(false)
                    .setOrientationLocked(false),
            )
        },
        modifier,
    ) { Text("Scan QR code", color = c.accent, fontSize = 13.sp) }
}
