// SPDX-License-Identifier: Apache-2.0
// Sign in with a shared account at an mqvpn-admin server (local modification, not part of upstream mqvpn).

package com.mqvpn.app.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.mqvpn.app.enroll.EnrollClient
import com.mqvpn.app.enroll.EnrollResult
import com.mqvpn.app.enroll.EnrollStore
import com.mqvpn.app.ui.theme.LocalMqColors
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

private const val PENDING_POLL_MS = 10_000L

/** "Sign in with account" button; opens [SignInDialog]. */
@Composable
fun SignInButton(settingsVm: SettingsViewModel, modifier: Modifier = Modifier) {
    val c = LocalMqColors.current
    var open by remember { mutableStateOf(false) }
    TextButton({ open = true }, modifier) { Text("Sign in with account", color = c.accent, fontSize = 13.sp) }
    if (open) SignInDialog(settingsVm) { open = false }
}

/**
 * Username, password and device name -> POST https://SERVER/api/enroll -> mqvpn:// link, which
 * goes through the same "Add this server?" prompt as a pasted link. While the admin has not
 * approved the device yet, it asks again every 10 seconds as long as the dialog is open.
 */
@Composable
fun SignInDialog(settingsVm: SettingsViewModel, onClose: () -> Unit) {
    val c = LocalMqColors.current
    val ctx = LocalContext.current
    val store = remember(ctx) { EnrollStore(ctx) }
    val scope = rememberCoroutineScope()

    var server by remember { mutableStateOf(store.server) }
    var username by remember { mutableStateOf(store.username) }
    // Kept in memory only while the dialog is open (needed to ask again while pending).
    var password by remember { mutableStateOf("") }
    var deviceName by remember { mutableStateOf(store.deviceName) }
    var shown by remember { mutableStateOf(false) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    var pendingName by remember { mutableStateOf<String?>(null) }

    val serverOk = EnrollClient.enrollUrl(server) != null
    val canSend = serverOk && username.isNotBlank() && password.isNotEmpty() && deviceName.isNotBlank() && !busy

    suspend fun send() {
        busy = true
        error = null
        val r = EnrollClient.enroll(server.trim(), username.trim(), password, deviceName.trim(), store.deviceId)
        busy = false
        when (r) {
            is EnrollResult.Ready -> {
                store.server = server.trim()
                store.username = username.trim()
                store.deviceName = deviceName.trim()
                // "Signed in as" shows once this link is accepted: SignedInRow compares the key in use.
                settingsVm.linkKey(r.link)?.let { key ->
                    store.signedInAs = r.name
                    store.signedInKeyHash = EnrollStore.keyHash(key)
                }
                password = ""
                onClose()
                settingsVm.offerLink(r.link)
            }
            is EnrollResult.Pending -> {
                store.server = server.trim()
                store.username = username.trim()
                store.deviceName = deviceName.trim()
                pendingName = r.name
            }
            is EnrollResult.Failed -> {
                pendingName = null
                error = r.message
            }
        }
    }

    // Waiting for approval: ask again every 10 s while the dialog is open.
    val waiting = pendingName
    if (waiting != null) {
        LaunchedEffect(waiting) {
            while (true) {
                delay(PENDING_POLL_MS)
                if (!busy) send()
                if (pendingName == null) break
            }
        }
    }

    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        containerColor = c.card,
        title = { Text(if (waiting != null) "Waiting for approval" else "Sign in", color = c.text, fontSize = 17.sp, fontWeight = FontWeight.SemiBold) },
        text = {
            Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                if (waiting != null) {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                        CircularProgressIndicator(Modifier.size(20.dp), color = c.accent, strokeWidth = 2.dp)
                        Text(
                            "The admin must approve this device ($waiting). Keep this open; it checks again every 10 seconds.",
                            color = c.text, fontSize = 13.sp, lineHeight = 18.sp,
                        )
                    }
                } else {
                    Text(
                        "Use the account your server admin gave you. The server gives this device its own connection.",
                        color = c.t2, fontSize = 12.sp, lineHeight = 17.sp,
                    )
                    OutlinedTextField(
                        value = server,
                        onValueChange = { server = it },
                        label = { Text("Server") },
                        placeholder = { Text("vpn.example.com") },
                        isError = server.isNotBlank() && !serverOk,
                        singleLine = true,
                        enabled = !busy,
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = username,
                        onValueChange = { username = it },
                        label = { Text("Username") },
                        singleLine = true,
                        enabled = !busy,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = password,
                        onValueChange = { password = it },
                        label = { Text("Password") },
                        singleLine = true,
                        enabled = !busy,
                        visualTransformation = if (shown) VisualTransformation.None else PasswordVisualTransformation(),
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
                        trailingIcon = { TextButton({ shown = !shown }) { Text(if (shown) "Hide" else "Show", color = c.accent, fontSize = 12.sp) } },
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = deviceName,
                        onValueChange = { if (it.length <= 40) deviceName = it },
                        label = { Text("Device name") },
                        supportingText = { Text("Shown to the admin, e.g. Lan's phone") },
                        singleLine = true,
                        enabled = !busy,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                if (busy && waiting == null) {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        CircularProgressIndicator(Modifier.size(18.dp), color = c.accent, strokeWidth = 2.dp)
                        Text("Signing in…", color = c.t2, fontSize = 12.sp)
                    }
                }
                error?.let { Text(it, color = c.red, fontSize = 12.sp, lineHeight = 17.sp) }
            }
        },
        confirmButton = {
            if (waiting == null) {
                TextButton({ scope.launch { send() } }, enabled = canSend) { Text("Sign in", color = if (canSend) c.accent else c.t2) }
            }
        },
        dismissButton = {
            TextButton({ password = ""; onClose() }, enabled = !busy || waiting != null) { Text("Cancel", color = c.accent) }
        },
    )
}

/**
 * Settings row shown after a sign-in: "Signed in as NAME" and Sign out, which forgets the
 * access key on this phone (the server keeps the connection; signing in again gets it back).
 * Shown only while the key in use is the one the sign-in gave: not before its link is
 * accepted, and not after another link replaced the key (Sign out must not erase that one).
 */
@Composable
fun SignedInRow(settingsVm: SettingsViewModel, modifier: Modifier = Modifier) {
    val c = LocalMqColors.current
    val ctx = LocalContext.current
    val store = remember(ctx) { EnrollStore(ctx) }
    val draft by settingsVm.draft.collectAsStateWithLifecycle()
    val key = draft?.authKey.orEmpty()
    // Read again whenever the key changes: accepting a link and signing out both change it.
    val name = remember(key) {
        val hash = store.signedInKeyHash
        // No hash: signed in with a version that kept none.
        if (key.isNotEmpty() && (hash.isEmpty() || hash == EnrollStore.keyHash(key))) store.signedInAs else ""
    }
    var note by remember { mutableStateOf<String?>(null) }
    if (name.isEmpty()) return
    Column(modifier.fillMaxWidth()) {
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f)) {
                Text("Signed in as $name", color = c.text, fontSize = 13.sp)
                Text(store.server, color = c.t2, fontSize = 11.sp)
            }
            TextButton({
                if (settingsVm.update { it.copy(authKey = "") }) {
                    store.signedInAs = ""
                    store.signedInKeyHash = ""
                    note = null
                } else {
                    note = "Disconnect first"
                }
            }) { Text("Sign out", color = c.accent, fontSize = 13.sp) }
        }
        note?.let { Text(it, color = c.orange, fontSize = 12.sp) }
    }
}
