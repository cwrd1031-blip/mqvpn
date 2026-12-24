// SPDX-License-Identifier: Apache-2.0
// Sign-in details kept between runs (local modification, not part of upstream mqvpn).

package com.mqvpn.app.enroll

import android.content.Context
import android.os.Build
import java.security.MessageDigest
import java.util.UUID

/**
 * What the Sign in screen remembers: the server, username and device name typed last, whether
 * the app is signed in, and a random device id. The device id stays across sign-out so that
 * signing in again gets the same connection back. The password is never stored.
 */
class EnrollStore(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences("enroll", Context.MODE_PRIVATE)

    val deviceId: String
        get() = prefs.getString(KEY_DEVICE_ID, null) ?: UUID.randomUUID().toString().also {
            prefs.edit().putString(KEY_DEVICE_ID, it).apply()
        }

    var server: String
        get() = prefs.getString(KEY_SERVER, "") ?: ""
        set(v) = prefs.edit().putString(KEY_SERVER, v).apply()

    var username: String
        get() = prefs.getString(KEY_USERNAME, "") ?: ""
        set(v) = prefs.edit().putString(KEY_USERNAME, v).apply()

    var deviceName: String
        get() = prefs.getString(KEY_DEVICE_NAME, null) ?: defaultDeviceName()
        set(v) = prefs.edit().putString(KEY_DEVICE_NAME, v).apply()

    /** Name of the connection the server gave this device; empty when signed out. */
    var signedInAs: String
        get() = prefs.getString(KEY_SIGNED_IN, "") ?: ""
        set(v) = prefs.edit().putString(KEY_SIGNED_IN, v).apply()

    /**
     * SHA-256 of the access key that the sign-in gave, so the app can tell that key from one
     * that came with another link. Empty: signed out, or signed in with a version that kept none.
     */
    var signedInKeyHash: String
        get() = prefs.getString(KEY_SIGNED_IN_KEY, "") ?: ""
        set(v) = prefs.edit().putString(KEY_SIGNED_IN_KEY, v).apply()

    companion object {
        private const val KEY_SIGNED_IN_KEY = "signed_in_key_sha256"

        fun keyHash(key: String): String =
            MessageDigest.getInstance("SHA-256").digest(key.toByteArray()).joinToString("") { "%02x".format(it) }

        private const val KEY_DEVICE_ID = "device_id"
        private const val KEY_SERVER = "server"
        private const val KEY_USERNAME = "username"
        private const val KEY_DEVICE_NAME = "device_name"
        private const val KEY_SIGNED_IN = "signed_in_as"

        fun defaultDeviceName(): String {
            val maker = Build.MANUFACTURER.orEmpty().replaceFirstChar { it.uppercase() }
            val model = Build.MODEL.orEmpty()
            val name = if (model.startsWith(maker, ignoreCase = true)) model else "$maker $model"
            return name.trim().take(40).ifEmpty { "Android" }
        }
    }
}
