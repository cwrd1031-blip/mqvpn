// SPDX-License-Identifier: Apache-2.0
// QR scan for connection links (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.ui

import android.app.Activity
import android.content.Intent
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.sp
import com.mqvpn.app.ui.theme.LocalMqColors

/**
 * Opens [QrScanActivity] (CameraX + zxing-cpp, bundled; no Google Play services) and hands the
 * scanned text to the same import flow as "Paste connection link".
 */
@Composable
fun ScanQrButton(settingsVm: SettingsViewModel, modifier: Modifier = Modifier) {
    val c = LocalMqColors.current
    val ctx = LocalContext.current
    val launcher = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) { r ->
        if (r.resultCode == Activity.RESULT_OK) {
            r.data?.getStringExtra(QrScanActivity.EXTRA_TEXT)?.let { settingsVm.offerLink(it) }
        }
    }
    TextButton({ launcher.launch(Intent(ctx, QrScanActivity::class.java)) }, modifier) {
        Text("Scan QR code", color = c.accent, fontSize = 13.sp)
    }
}
