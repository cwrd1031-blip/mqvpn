// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 mp0rta and mqvpn contributors

package com.mqvpn.sdk.network

import android.net.Network
import android.os.ParcelFileDescriptor
import android.system.Os
import android.system.OsConstants
import android.util.Log
import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.NetworkInterface
import java.net.SocketAddress
import java.util.concurrent.ConcurrentHashMap

/**
 * Creates UDP sockets bound to a [Network] and hands the raw fd to the caller.
 *
 * - [Network.bindSocket] gives VPN bypass and network pinning. Never also call
 *   protect() (they conflict on some devices); protect() is the fallback when
 *   there is no network.
 * - Sockets stay unconnected: libmqvpn sends with sendto() and a peer
 *   address, which a connected socket rejects with EISCONN.
 */
object PathBinder {

    private const val TAG = "PathBinder"

    /**
     * Create a UDP socket bound to [network], returning a detached raw fd (a
     * dup; the socket and its wrapper are closed before returning).
     *
     * @param network Network to bind to, or null for default network.
     * @param protector VpnService.protect() callback, used only when network is null.
     * @param networkHasIpv4 The network has an IPv4 address of its own. With
     *   it, a server name already known to be IPv4 is not looked up again.
     * @return Raw fd (the caller owns it and must close it), or -1 on error.
     */
    fun bindAndDetachUdp(
        network: Network?,
        remoteHost: String,
        remotePort: Int,
        protector: ((Int) -> Boolean)? = null,
        networkHasIpv4: Boolean = false,
    ): Int {
        return try {
            doBindAndDetach(network, remoteHost, protector, networkHasIpv4)
        } catch (e: Exception) {
            Log.e(TAG, "bindAndDetachUdp failed: ${e.message}", e)
            -1
        }
    }

    /**
     * Create a UDP socket with a specific local address.
     * AF is determined from [localAddr].
     *
     * @return Raw fd (the caller owns it and must close it), or -1 on error.
     */
    fun bindAndDetachUdpByLocalAddr(
        localAddr: InetAddress,
        remoteHost: String,
        remotePort: Int,
        protector: ((Int) -> Boolean)? = null,
        interfaceName: String? = null,
    ): Int {
        return try {
            doBindAndDetachLocal(localAddr, interfaceName, protector)
        } catch (e: Exception) {
            Log.e(TAG, "bindAndDetachUdpByLocalAddr failed: ${e.message}", e)
            -1
        }
    }

    // The server's address as last looked up, per name. Only its family is
    // used, to choose a socket's.
    private val lastResolved = ConcurrentHashMap<String, InetAddress>()

    /**
     * Whether a lookup that answered [known] before can be skipped on a
     * network: the server is IPv4 and the network has an IPv4 address, so an
     * IPv4 socket reaches it. The lookup is worth skipping: on a network that
     * has only just come up (a phone hotspot) it can take seconds or fail,
     * and the path waits for it.
     */
    internal fun lookupNotNeeded(known: InetAddress?, networkHasIpv4: Boolean): Boolean =
        networkHasIpv4 && known is Inet4Address

    private fun doBindAndDetach(
        network: Network?,
        remoteHost: String,
        protector: ((Int) -> Boolean)?,
        networkHasIpv4: Boolean,
    ): Int {
        // Resolve on the target network: on NAT64 networks this yields the
        // DNS64 IPv6 address, which picks the socket's address family.
        val known = lastResolved[remoteHost]
        val serverAddr = if (network != null && known != null &&
            lookupNotNeeded(known, networkHasIpv4)
        ) {
            known
        } else {
            val looked = if (network != null) {
                network.getByName(remoteHost)
            } else {
                InetAddress.getByName(remoteHost)
            }
            lastResolved[remoteHost] = looked
            looked
        }
        val useIpv6 = serverAddr is Inet6Address

        val sock = DatagramSocket(null as SocketAddress?)

        if (network != null) {
            network.bindSocket(sock)
        }

        val localBind = if (useIpv6) {
            InetSocketAddress(Inet6Address.getByName("::"), 0)
        } else {
            InetSocketAddress(0)
        }
        sock.bind(localBind)

        val pfd = ParcelFileDescriptor.fromDatagramSocket(sock)

        if (network == null && protector != null) {
            protector(pfd.fd)
        }

        val dupPfd = pfd.dup()
        val rawFd = dupPfd.detachFd()

        pfd.close()
        // From API 29 the pfd holds a dup, so the socket's own fd still needs
        // closing; below 29 (minSdk 26) this close finds it already closed.
        sock.close()

        return rawFd
    }

    private fun doBindAndDetachLocal(
        localAddr: InetAddress,
        interfaceName: String?,
        protector: ((Int) -> Boolean)?,
    ): Int {
        val sock = DatagramSocket(null as SocketAddress?)
        sock.bind(InetSocketAddress(localAddr, 0))

        val pfd = ParcelFileDescriptor.fromDatagramSocket(sock)

        // Pin the egress interface: without it cellular IPv6 paths follow the
        // default route.
        if (localAddr is Inet6Address && interfaceName != null) {
            try {
                val iface = NetworkInterface.getByName(interfaceName)
                if (iface != null) {
                    Os.setsockoptInt(
                        pfd.fileDescriptor,
                        OsConstants.IPPROTO_IPV6,
                        IPV6_UNICAST_IF,
                        iface.index,
                    )
                }
            } catch (e: Exception) {
                Log.w(TAG, "IPV6_UNICAST_IF failed for $interfaceName: ${e.message}")
            }
        }

        if (protector != null) {
            protector(pfd.fd)
        }

        val dupPfd = pfd.dup()
        val rawFd = dupPfd.detachFd()

        pfd.close()
        sock.close()

        return rawFd
    }

    // IPV6_UNICAST_IF is not exposed in OsConstants; Linux value = 76
    private const val IPV6_UNICAST_IF = 76
}
