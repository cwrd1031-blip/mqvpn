// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 mp0rta and mqvpn contributors

/*
 * steer_tx.h — per-packet path choice for the packets WLB does not pin to a
 * flow (UDP, ICMP), and the resend of the ones a path lost. Pure logic (no
 * xquic, no sockets): the owner sends, this only decides and keeps count.
 *
 * WLB spreads such packets by weight and keeps a minimum share on every
 * path, so a live stream always has some packets on the slow path. Here each
 * packet goes to the path expected to deliver it first: the fast path takes
 * everything it can carry, a slower one only what the fast one cannot, and
 * a path that stops answering takes nothing. A packet a path lost, or held
 * too long, is sent again on another path while it is still fresh.
 */
#ifndef MQVPN_STEER_TX_H
#define MQVPN_STEER_TX_H

#include <stddef.h>
#include <stdint.h>

typedef struct mqvpn_steer_tx_s mqvpn_steer_tx_t;

mqvpn_steer_tx_t *mqvpn_steer_tx_new(void);
void mqvpn_steer_tx_free(mqvpn_steer_tx_t *t);

/* Record which xquic path a slot carries. A different id than the recorded
 * one (slot reused) detaches the slot first. */
void mqvpn_steer_tx_bind_path(mqvpn_steer_tx_t *t, int path, uint64_t xqc_path_id);
/* The slot is no longer usable: its unresolved packets stop counting and the
 * fresh ones are queued for a resend on another path. */
void mqvpn_steer_tx_detach_path(mqvpn_steer_tx_t *t, int path, uint64_t now_us);

/* The transport's minimum RTT of a path (0 or >= 10 s: unknown): the base of
 * its delivery time until this module has samples of its own. */
void mqvpn_steer_tx_set_path_rtt(mqvpn_steer_tx_t *t, int path, uint64_t min_rtt_us);

/* The path (an index from usable[]) expected to deliver a len-byte packet
 * first; -1 with fewer than two usable paths (nothing to choose). */
int mqvpn_steer_tx_pick(mqvpn_steer_tx_t *t, const int *usable, int n_usable, size_t len,
                        uint64_t now_us);

/* A packet was accepted on path as datagram dgram_id. frame (the whole
 * datagram payload, len bytes) is kept for a resend when it fits; dedup: it
 * carries the dedup header, so a second copy is dropped by the receiver. */
void mqvpn_steer_tx_sent(mqvpn_steer_tx_t *t, uint64_t dgram_id, int path,
                         const uint8_t *frame, size_t len, int dedup, uint64_t now_us);
/* A copy (resend or probe) of orig_id was accepted on path as dgram_id. */
void mqvpn_steer_tx_sent_copy(mqvpn_steer_tx_t *t, uint64_t dgram_id, int path,
                              size_t len, uint64_t orig_id, uint64_t now_us);

/* -1 not tracked; 1 the packet counts as acked / lost now; 0 it does not
 * (its other copy decides, or already did). A loss may queue a resend. */
int mqvpn_steer_tx_on_acked(mqvpn_steer_tx_t *t, uint64_t dgram_id, uint64_t now_us);
int mqvpn_steer_tx_on_lost(mqvpn_steer_tx_t *t, uint64_t dgram_id, uint64_t now_us);

/* The next packet to send again: one a path lost, or (dedup only) one a path
 * has held well beyond its usual delay. Returns 1 and its frame, the path to
 * use and its id (for mqvpn_steer_tx_sent_copy once the send is accepted); 0
 * when there is none. The packet is taken off the list either way: a refused
 * send is not tried again. */
int mqvpn_steer_tx_next_resend(mqvpn_steer_tx_t *t, const int *usable, int n_usable,
                               uint64_t now_us, const uint8_t **frame, size_t *len,
                               int *path, uint64_t *orig_id);

/* A usable path other than picked that carried nothing for 200 ms and is due
 * a copy of the current packet, so its delay and liveness stay known; -1
 * when none. The caller sends only packets that carry the dedup header. */
int mqvpn_steer_tx_probe_due(mqvpn_steer_tx_t *t, const int *usable, int n_usable,
                             int picked, uint64_t now_us);

/* Introspection (tests, logs). */
typedef struct {
    uint64_t picked[8]; /* originals per path slot */
    uint64_t resent;    /* copies sent for a lost or held packet */
    uint64_t probes;    /* copies sent as probes */
    uint64_t expired;   /* lost packets not sent again (too old, no path, budget) */
} mqvpn_steer_tx_stats_t;
void mqvpn_steer_tx_get_stats(const mqvpn_steer_tx_t *t, mqvpn_steer_tx_stats_t *out);
/* The delivery time pick compares, in us (tests). */
uint64_t mqvpn_steer_tx_eta(mqvpn_steer_tx_t *t, int path, size_t len, uint64_t now_us);
uint64_t mqvpn_steer_tx_inflight(const mqvpn_steer_tx_t *t, int path);

#endif /* MQVPN_STEER_TX_H */
