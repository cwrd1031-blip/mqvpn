// SPDX-License-Identifier: Apache-2.0
// QR scan for connection links (local modification for Strix 2, not part of upstream mqvpn).

package com.mqvpn.app.ui

import android.widget.Toast
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.sp
import com.google.android.gms.common.moduleinstall.ModuleInstall
import com.google.android.gms.common.moduleinstall.ModuleInstallRequest
import com.google.mlkit.vision.barcode.common.Barcode
import com.google.mlkit.vision.codescanner.GmsBarcodeScannerOptions
import com.google.mlkit.vision.codescanner.GmsBarcodeScanning
import com.mqvpn.app.ui.theme.LocalMqColors

/**
 * Scans an mqvpn:// QR code with Google's code scanner (Play services) and hands the text to
 * the same import flow as "Paste connection link". The scanner runs in Play services' own UI,
 * so this app needs no camera permission and never sees the camera.
 */
@Composable
fun ScanQrButton(settingsVm: SettingsViewModel, modifier: Modifier = Modifier) {
    val c = LocalMqColors.current
    val ctx = LocalContext.current
    TextButton(
        {
            val options = GmsBarcodeScannerOptions.Builder()
                .setBarcodeFormats(Barcode.FORMAT_QR_CODE)
                .build()
            val scanner = GmsBarcodeScanning.getClient(ctx, options)
            // The scanner module downloads on first use; ask for it up front so the first tap works.
            ModuleInstall.getClient(ctx).installModules(
                ModuleInstallRequest.newBuilder().addApi(scanner).build(),
            )
            scanner.startScan()
                .addOnSuccessListener { code -> settingsVm.offerLink(code.rawValue ?: "") }
                .addOnFailureListener { e ->
                    Toast.makeText(ctx, "QR scanner unavailable: ${e.message}", Toast.LENGTH_LONG).show()
                }
        },
        modifier,
    ) { Text("Scan QR code", color = c.accent, fontSize = 13.sp) }
}
