// SPDX-License-Identifier: Apache-2.0
// Sign in with a shared account at an mqvpn-admin server (local modification, not part of upstream mqvpn).

package com.mqvpn.app.enroll

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.io.IOException
import java.net.URI
import java.net.URL
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLException

/** Answer of POST /api/enroll. */
sealed interface EnrollResult {
    /** The connection is ready: [link] is an mqvpn:// link for the normal link import. */
    data class Ready(val name: String, val link: String) : EnrollResult
    /** The admin must approve this device first; ask again later. */
    data class Pending(val name: String) : EnrollResult
    /** [code] is the server's error code (bad_login, locked, ...) or "network"/"tls"/"bad_answer". */
    data class Failed(val code: String, val message: String) : EnrollResult
}

object EnrollClient {
    private const val MAX_ANSWER = 64 * 1024

    /**
     * The sign-in URL for what the user typed as server: "vpn.example.com", "1.2.3.4:8443",
     * "https://example.com/vpn" or "[2001:db8::1]:443". Only https; null when it can't be used.
     */
    fun enrollUrl(server: String): URL? {
        var s = server.trim()
        if (s.isEmpty() || s.any { it.isWhitespace() }) return null
        if (s.startsWith("http://", ignoreCase = true)) return null
        if (s.startsWith("https://", ignoreCase = true)) s = s.substring(8)
        val uri = try {
            URI("https://$s")
        } catch (_: Exception) {
            return null
        }
        val host = uri.host ?: return null
        if (host.isEmpty() || uri.rawQuery != null || uri.rawFragment != null || uri.rawUserInfo != null) return null
        if (uri.port != -1 && uri.port !in 1..65535) return null
        val base = (uri.rawPath ?: "").trimEnd('/')
        return try {
            URI("https://" + uri.rawAuthority + "$base/api/enroll").toURL()
        } catch (_: Exception) {
            null
        }
    }

    /** Blocking call on the IO dispatcher. The password is sent once and never kept. */
    suspend fun enroll(server: String, username: String, password: String, deviceName: String, deviceId: String): EnrollResult =
        withContext(Dispatchers.IO) {
            val url = enrollUrl(server) ?: return@withContext EnrollResult.Failed("bad_server", "Enter the server address, e.g. vpn.example.com")
            val body = JSONObject()
                .put("username", username)
                .put("password", password)
                .put("device_name", deviceName)
                .put("device_id", deviceId)
                .toString().toByteArray(Charsets.UTF_8)
            val conn = url.openConnection() as HttpsURLConnection
            try {
                conn.instanceFollowRedirects = false
                conn.connectTimeout = 10_000
                conn.readTimeout = 20_000
                conn.requestMethod = "POST"
                conn.doOutput = true
                conn.useCaches = false
                conn.setRequestProperty("Content-Type", "application/json")
                conn.setRequestProperty("Accept", "application/json")
                conn.setFixedLengthStreamingMode(body.size)
                conn.outputStream.use { it.write(body) }
                val code = conn.responseCode
                val stream = if (code >= 400) conn.errorStream else conn.inputStream
                // A 4xx answer without a body (or one the HTTP stack held back) still gets parsed as "no JSON".
                val text = stream?.use { s ->
                    val b = s.readNBytesCompat(MAX_ANSWER)
                    String(b, Charsets.UTF_8)
                } ?: ""
                parse(code, text)
            } catch (e: SSLException) {
                EnrollResult.Failed("tls", "The server's certificate is not trusted. Its HTTPS certificate may not be ready yet; try again in a few minutes.")
            } catch (e: IOException) {
                EnrollResult.Failed("network", "Can't reach the server. Check the address and your internet connection.")
            } finally {
                conn.disconnect()
            }
        }

    internal fun parse(httpCode: Int, text: String): EnrollResult {
        val o = try {
            JSONObject(text)
        } catch (_: Exception) {
            return EnrollResult.Failed(
                "bad_answer",
                if (httpCode == 404) "No sign-in page at this address. Check the server address." else "The server gave an unexpected answer (HTTP $httpCode).",
            )
        }
        if (o.optBoolean("ok")) {
            val name = o.optString("name")
            return when (o.optString("status")) {
                "ready" -> {
                    val link = o.optString("link")
                    if (link.startsWith("mqvpn://")) EnrollResult.Ready(name, link)
                    else EnrollResult.Failed("bad_answer", "The server sent no connection link.")
                }
                "pending" -> EnrollResult.Pending(name)
                else -> EnrollResult.Failed("bad_answer", "The server gave an unexpected answer.")
            }
        }
        val code = o.optString("error", "server_error")
        val msg = when (code) {
            "bad_login" -> "Wrong username or password."
            "locked" -> "Too many wrong tries. Wait 15 minutes, then try again."
            "enroll_disabled" -> "Sign-in is turned off on this server. Ask the admin for a connection link."
            "daily_limit" -> "Too many new devices today. Try again tomorrow, or ask the admin."
            "device_disabled" -> "The admin turned off this device's connection."
            else -> o.optString("message").take(200).ifBlank { "The server could not sign you in." }
        }
        return EnrollResult.Failed(code, msg)
    }
}

private fun java.io.InputStream.readNBytesCompat(max: Int): ByteArray {
    val out = java.io.ByteArrayOutputStream()
    val buf = ByteArray(8192)
    while (out.size() < max) {
        val n = read(buf, 0, minOf(buf.size, max - out.size()))
        if (n < 0) break
        out.write(buf, 0, n)
    }
    return out.toByteArray()
}
