// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 mp0rta and mqvpn contributors

/*
 * test_steer_tx.c — unit tests for the steering module (path choice by
 * expected delivery, resend of lost and held packets, probes).
 */

/* Keep assert() live even in Release builds (CI-checked). */
#undef NDEBUG
#include <assert.h>

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "steer_tx.h"

static int g_run = 0;
#define RUN(fn)                  \
    do {                         \
        printf("  %-44s ", #fn); \
        fn();                    \
        g_run++;                 \
        printf("PASS\n");        \
    } while (0)

#define MS  1000ull
#define LEN 1400u

static const int BOTH[2] = {0, 1};
static uint8_t g_frame[LEN];

/* Two bound paths: 0 = fast (30 ms), 1 = slow (76 ms). */
static mqvpn_steer_tx_t *
mk(void)
{
    mqvpn_steer_tx_t *t = mqvpn_steer_tx_new();
    assert(t);
    mqvpn_steer_tx_bind_path(t, 0, 100);
    mqvpn_steer_tx_bind_path(t, 1, 101);
    mqvpn_steer_tx_set_path_rtt(t, 0, 30 * MS);
    mqvpn_steer_tx_set_path_rtt(t, 1, 76 * MS);
    return t;
}

static void
fill(uint64_t id)
{
    memset(g_frame, (int)(id & 0xff), sizeof(g_frame));
    g_frame[0] = (uint8_t)(id >> 8);
}

static void
send_on(mqvpn_steer_tx_t *t, uint64_t id, int path, int dedup, uint64_t now)
{
    fill(id);
    mqvpn_steer_tx_sent(t, id, path, g_frame, LEN, dedup, now);
}

/* A paced stream on whatever pick says, every packet acked rtt[path] after
 * it was sent. Returns the next free id; counts picks per path. */
static uint64_t
stream(mqvpn_steer_tx_t *t, uint64_t id, uint64_t *now, int n, uint64_t gap_us,
       int *count)
{
    static const uint64_t rtt[2] = {30 * MS, 76 * MS};
    enum { W = 4096 };
    static uint64_t due[W], ids[W];
    static int used[W];
    memset(used, 0, sizeof(used));
    for (int i = 0; i < n; i++) {
        for (int j = 0; j < W; j++)
            if (used[j] && due[j] <= *now) {
                mqvpn_steer_tx_on_acked(t, ids[j], due[j]);
                used[j] = 0;
            }
        int p = mqvpn_steer_tx_pick(t, BOTH, 2, LEN, *now);
        assert(p == 0 || p == 1);
        send_on(t, id, p, 1, *now);
        count[p]++;
        for (int j = 0; j < W; j++)
            if (!used[j]) {
                used[j] = 1;
                ids[j] = id;
                due[j] = *now + rtt[p];
                break;
            }
        id++;
        *now += gap_us;
    }
    for (int j = 0; j < W; j++)
        if (used[j]) mqvpn_steer_tx_on_acked(t, ids[j], due[j]);
    return id;
}

static void
test_one_path_has_no_choice(void)
{
    mqvpn_steer_tx_t *t = mk();
    int one[1] = {1};
    assert(mqvpn_steer_tx_pick(t, one, 1, LEN, 1 * MS) == -1);
    assert(mqvpn_steer_tx_pick(NULL, BOTH, 2, LEN, 1 * MS) == -1);
    mqvpn_steer_tx_free(t);
}

static void
test_fast_path_carries_a_stream_it_can_hold(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    int count[2] = {0, 0};
    /* 1500 packets/s, about 17 Mbps. Until the first reports come back the
     * fast path is credited with the floor rate only, so a few packets of
     * the very first round trip may take the other path. */
    uint64_t id = stream(t, 1, &now, 300, 667, count);
    assert(count[0] > 250);
    count[0] = count[1] = 0;
    stream(t, id, &now, 3000, 667, count);
    assert(count[0] == 3000 && count[1] == 0);
    assert(mqvpn_steer_tx_inflight(t, 0) == 0);
    mqvpn_steer_tx_free(t);
}

static void
test_spills_to_slow_path_when_fast_one_fills(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    int count[2] = {0, 0}, first_slow = -1;
    /* a burst nothing acks: the fast path's backlog grows past the slow
     * path's delay, and the rest goes there */
    for (int i = 0; i < 200; i++) {
        int p = mqvpn_steer_tx_pick(t, BOTH, 2, LEN, now);
        send_on(t, (uint64_t)i + 1, p, 1, now);
        if (p == 1 && first_slow < 0) first_slow = i;
        count[p]++;
    }
    assert(first_slow > 10); /* the fast path took a share first */
    assert(count[0] > 0 && count[1] > 0);
    mqvpn_steer_tx_free(t);
}

static void
test_stalled_path_is_avoided(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    for (int i = 0; i < 20; i++)
        send_on(t, (uint64_t)i + 1, 0, 1, now + (uint64_t)i * MS);
    /* nothing reported for 150 ms */
    now += 170 * MS;
    assert(mqvpn_steer_tx_eta(t, 0, LEN, now) >= 1000 * MS);
    assert(mqvpn_steer_tx_pick(t, BOTH, 2, LEN, now) == 1);
    /* one report and the path counts again */
    assert(mqvpn_steer_tx_on_acked(t, 20, now) == 1);
    for (uint64_t id = 1; id < 20; id++)
        mqvpn_steer_tx_on_lost(t, id, now);
    assert(mqvpn_steer_tx_eta(t, 0, LEN, now + 1 * MS) < 1000 * MS);
    mqvpn_steer_tx_free(t);
}

static void
test_lost_packet_goes_out_again_on_the_other_path(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    send_on(t, 7, 0, 1, now);
    uint8_t want[LEN];
    memcpy(want, g_frame, LEN);
    send_on(t, 8, 0, 1, now); /* a later frame must not overwrite the first */
    now += 40 * MS;
    assert(mqvpn_steer_tx_on_lost(t, 7, now) == 0); /* the resend decides */

    const uint8_t *frame = NULL;
    size_t len = 0;
    int path = -1;
    uint64_t orig = 0;
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 1);
    assert(path == 1 && orig == 7 && len == LEN);
    assert(memcmp(frame, want, LEN) == 0);
    mqvpn_steer_tx_sent_copy(t, 9, path, len, orig, now);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 0);

    now += 80 * MS;
    assert(mqvpn_steer_tx_on_acked(t, 9, now) == 1); /* delivered after all */
    assert(mqvpn_steer_tx_on_acked(t, 9, now) == 0);
    mqvpn_steer_tx_stats_t st;
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.resent == 1 && st.expired == 0);
    mqvpn_steer_tx_free(t);
}

static void
test_resent_once_and_lost_twice_counts_lost(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path;
    uint64_t orig;
    send_on(t, 1, 0, 1, now);
    now += 40 * MS;
    assert(mqvpn_steer_tx_on_lost(t, 1, now) == 0);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 1);
    mqvpn_steer_tx_sent_copy(t, 2, path, len, orig, now);
    now += 100 * MS;
    assert(mqvpn_steer_tx_on_lost(t, 2, now) == 1); /* lost for good */
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 0);
    mqvpn_steer_tx_free(t);
}

static void
test_stale_loss_is_not_resent(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path;
    uint64_t orig;
    send_on(t, 1, 0, 1, now);
    assert(mqvpn_steer_tx_on_lost(t, 1, now + 600 * MS) == 1);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 600 * MS, &frame, &len, &path,
                                      &orig) == 0);
    /* fresh when reported, stale by the time it could be sent */
    send_on(t, 2, 0, 1, now);
    assert(mqvpn_steer_tx_on_lost(t, 2, now + 300 * MS) == 0);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 700 * MS, &frame, &len, &path,
                                      &orig) == 0);
    mqvpn_steer_tx_stats_t st;
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.resent == 0 && st.expired == 2 && st.nr_late == 2);
    mqvpn_steer_tx_free(t);
}

static void
test_no_resend_without_a_second_path(void)
{
    mqvpn_steer_tx_t *t = mqvpn_steer_tx_new();
    mqvpn_steer_tx_bind_path(t, 0, 100);
    send_on(t, 1, 0, 1, 1000 * MS);
    assert(mqvpn_steer_tx_on_lost(t, 1, 1040 * MS) == 1);
    mqvpn_steer_tx_free(t);
}

static void
test_held_packet_is_sent_again_only_with_dedup(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path;
    uint64_t orig;
    send_on(t, 1, 0, 0, now); /* no dedup header: a second copy would show */
    send_on(t, 2, 0, 1, now);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 50 * MS, &frame, &len, &path,
                                      &orig) == 0); /* not overdue yet */
    now += 150 * MS;
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 1);
    assert(orig == 2 && path == 1);
    mqvpn_steer_tx_sent_copy(t, 3, path, len, orig, now);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 0);
    /* whichever arrives first counts, the other does not */
    assert(mqvpn_steer_tx_on_acked(t, 2, now + 10 * MS) == 1);
    assert(mqvpn_steer_tx_on_acked(t, 3, now + 80 * MS) == 0);
    /* a held packet later reported lost is not sent a second time (path 0
     * now has a 160 ms sample, so "held" starts at the 300 ms bound) */
    now += 100 * MS;
    send_on(t, 10, 0, 1, now);
    now += 310 * MS;
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig) == 1);
    assert(orig == 10);
    mqvpn_steer_tx_sent_copy(t, 11, path, len, orig, now);
    assert(mqvpn_steer_tx_on_lost(t, 10, now + 5 * MS) == 0); /* its copy decides */
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 5 * MS, &frame, &len, &path,
                                      &orig) == 0);
    assert(mqvpn_steer_tx_on_acked(t, 11, now + 80 * MS) == 1);
    mqvpn_steer_tx_free(t);
}

static void
test_resends_stay_within_budget(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path, n = 0;
    uint64_t orig;
    /* 400 packets lost at once: 560 kB, with 64 kB + a quarter of what was
     * sent (140 kB) to spend */
    for (uint64_t id = 1; id <= 400; id++)
        send_on(t, id, 0, 1, now);
    now += 40 * MS;
    uint64_t copy = 1000;
    for (uint64_t id = 1; id <= 400; id++) {
        mqvpn_steer_tx_on_lost(t, id, now);
        while (mqvpn_steer_tx_next_resend(t, BOTH, 2, now, &frame, &len, &path, &orig)) {
            mqvpn_steer_tx_sent_copy(t, copy++, path, len, orig, now);
            n++;
        }
    }
    assert(n > 100 && n <= (int)((64 * 1024 + 400 * LEN / 4) / LEN));
    mqvpn_steer_tx_free(t);
}

static void
test_idle_path_gets_a_probe(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 0, now) == 1);
    mqvpn_steer_tx_sent_copy(t, 2, 1, LEN, 1, now);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 0, now + 100 * MS) == -1);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 0, now + 201 * MS) == 1);
    /* a probe the transport refused is not tried again at once */
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 0, now + 202 * MS) == -1);
    /* a path that carries packets needs none */
    mqvpn_steer_tx_on_acked(t, 2, now + 80 * MS);
    send_on(t, 5, 1, 1, now + 400 * MS);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 0, now + 500 * MS) == -1);
    mqvpn_steer_tx_stats_t st;
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.probes == 2);
    mqvpn_steer_tx_free(t);
}

static void
test_stalled_path_is_asked_again_often(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    for (int i = 0; i < 20; i++)
        send_on(t, (uint64_t)i + 1, 0, 1, now + (uint64_t)i * MS);
    now += 170 * MS; /* path 0 stopped answering */
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 1, now) == 0);
    mqvpn_steer_tx_sent_copy(t, 50, 0, LEN, 40, now);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 1, now + 10 * MS) == -1);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 1, now + 26 * MS) == 0);
    mqvpn_steer_tx_sent_copy(t, 51, 0, LEN, 41, now + 26 * MS);
    /* not forever: after two seconds it is asked five times a second */
    now += 2100 * MS;
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 1, now) == 0);
    mqvpn_steer_tx_sent_copy(t, 52, 0, LEN, 42, now);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 1, now + 100 * MS) == -1);
    assert(mqvpn_steer_tx_probe_due(t, BOTH, 2, 1, now + 201 * MS) == 0);
    mqvpn_steer_tx_free(t);
}

static void
test_lost_packet_returns_to_its_path_when_the_other_is_full(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path;
    uint64_t orig;
    send_on(t, 1, 0, 1, now);
    /* the slow path holds far more than it delivers within the deadline */
    for (uint64_t id = 100; id < 600; id++)
        send_on(t, id, 1, 1, now + 1 * MS);
    assert(mqvpn_steer_tx_eta(t, 1, LEN, now + 40 * MS) > 500 * MS);
    assert(mqvpn_steer_tx_on_lost(t, 1, now + 40 * MS) == 0);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 40 * MS, &frame, &len, &path,
                                      &orig) == 1);
    assert(path == 0 && orig == 1 && len == LEN);
    mqvpn_steer_tx_sent_copy(t, 700, 0, LEN, 1, now + 40 * MS);
    assert(mqvpn_steer_tx_on_acked(t, 700, now + 70 * MS) == 1);
    /* a packet only held, not reported lost, does not go on its own path */
    send_on(t, 2, 0, 1, now + 100 * MS);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 400 * MS, &frame, &len, &path,
                                      &orig) == 0);
    mqvpn_steer_tx_stats_t st;
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.resent == 1 && st.expired == 0);
    mqvpn_steer_tx_free(t);
}

static void
test_packets_wait_while_no_path_delivers_soon(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int dedup;
    assert(!mqvpn_steer_tx_should_wait(t, 0, LEN, now));
    assert(mqvpn_steer_tx_parked(t) == 0);
    assert(mqvpn_steer_tx_park_peek(t, now, &frame, &len, &dedup) == 0);
    /* path 0 stops answering, path 1 is full */
    for (int i = 0; i < 20; i++)
        send_on(t, (uint64_t)i + 1, 0, 1, now + (uint64_t)i * MS);
    for (uint64_t id = 100; id < 400; id++)
        send_on(t, id, 1, 1, now + 100 * MS);
    now += 170 * MS;
    int p = mqvpn_steer_tx_pick(t, BOTH, 2, LEN, now);
    assert(p == 1 && mqvpn_steer_tx_should_wait(t, p, LEN, now));
    /* they wait in order */
    fill(1000);
    assert(mqvpn_steer_tx_park(t, g_frame, LEN, 1, now) == 1);
    fill(1001);
    assert(mqvpn_steer_tx_park(t, g_frame, LEN - 7, 0, now + 300 * MS) == 1);
    assert(mqvpn_steer_tx_parked(t) == 2);
    assert(mqvpn_steer_tx_park_peek(t, now + 300 * MS, &frame, &len, &dedup) == 1);
    assert(len == LEN && dedup == 1 && frame[0] == (uint8_t)(1000 >> 8) &&
           frame[1] == (uint8_t)(1000 & 0xff));
    /* the path answers a copy and reports the rest lost: nothing waits for
     * it any longer */
    mqvpn_steer_tx_sent_copy(t, 900, 0, LEN, UINT64_MAX, now + 280 * MS);
    assert(mqvpn_steer_tx_on_acked(t, 900, now + 300 * MS) == 0);
    for (uint64_t id = 1; id <= 20; id++)
        mqvpn_steer_tx_on_lost(t, id, now + 300 * MS);
    assert(!mqvpn_steer_tx_should_wait(t, 0, LEN, now + 301 * MS));
    /* one that waited 400 ms is dropped, the next is still good */
    assert(mqvpn_steer_tx_park_peek(t, now + 401 * MS, &frame, &len, &dedup) == 1);
    assert(len == LEN - 7 && dedup == 0 && frame[1] == (uint8_t)(1001 & 0xff));
    mqvpn_steer_tx_park_pop(t);
    assert(mqvpn_steer_tx_parked(t) == 0);
    mqvpn_steer_tx_stats_t st;
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.parked == 2 && st.park_dropped == 1);
    /* too large to keep; a full line drops its oldest */
    static uint8_t big[2000];
    assert(mqvpn_steer_tx_park(t, big, sizeof(big), 1, now) == 0);
    for (int i = 0; i < 1024 + 5; i++)
        assert(mqvpn_steer_tx_park(t, g_frame, LEN, 1, now + 500 * MS) == 1);
    assert(mqvpn_steer_tx_parked(t) == 1024);
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.park_dropped == 1 + 5);
    mqvpn_steer_tx_free(t);
}

static void
test_probe_copy_stands_in_for_a_lost_original(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path;
    uint64_t orig;
    send_on(t, 1, 0, 1, now);
    mqvpn_steer_tx_sent_copy(t, 2, 1, LEN, 1, now); /* the probe */
    assert(mqvpn_steer_tx_on_lost(t, 1, now + 40 * MS) == 0);
    assert(mqvpn_steer_tx_next_resend(t, BOTH, 2, now + 40 * MS, &frame, &len, &path,
                                      &orig) == 0);
    assert(mqvpn_steer_tx_on_acked(t, 2, now + 80 * MS) == 1);
    mqvpn_steer_tx_free(t);
}

static void
test_detached_path_hands_its_packets_over(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    const uint8_t *frame;
    size_t len;
    int path, n = 0;
    uint64_t orig;
    for (uint64_t id = 1; id <= 5; id++)
        send_on(t, id, 0, 1, now);
    assert(mqvpn_steer_tx_inflight(t, 0) == 5 * LEN);
    now += 20 * MS;
    mqvpn_steer_tx_detach_path(t, 0, now);
    assert(mqvpn_steer_tx_inflight(t, 0) == 0);
    int only[1] = {1};
    while (mqvpn_steer_tx_next_resend(t, only, 1, now, &frame, &len, &path, &orig)) {
        assert(path == 1);
        mqvpn_steer_tx_sent_copy(t, 100 + orig, path, len, orig, now);
        n++;
    }
    assert(n == 5);
    /* a late report for the old path changes no account of the new one */
    mqvpn_steer_tx_bind_path(t, 0, 200);
    assert(mqvpn_steer_tx_on_lost(t, 1, now + 10 * MS) == 0);
    assert(mqvpn_steer_tx_inflight(t, 0) == 0);
    assert(mqvpn_steer_tx_on_acked(t, 101, now + 80 * MS) == 1);
    mqvpn_steer_tx_free(t);
}

static void
test_lossy_path_loses_to_a_clean_one_about_as_fast(void)
{
    mqvpn_steer_tx_t *t = mqvpn_steer_tx_new();
    mqvpn_steer_tx_bind_path(t, 0, 100);
    mqvpn_steer_tx_bind_path(t, 1, 101);
    mqvpn_steer_tx_set_path_rtt(t, 0, 30 * MS);
    mqvpn_steer_tx_set_path_rtt(t, 1, 40 * MS);
    uint64_t now = 1000 * MS;
    assert(mqvpn_steer_tx_pick(t, BOTH, 2, LEN, now) == 0);
    /* one in ten lost on path 0 */
    for (uint64_t id = 1; id <= 100; id++) {
        mqvpn_steer_tx_sent(t, id, 0, NULL, LEN, 1, now);
        now += 1 * MS;
        if (id % 10 == 0)
            mqvpn_steer_tx_on_lost(t, id, now + 29 * MS);
        else
            mqvpn_steer_tx_on_acked(t, id, now + 29 * MS);
    }
    now += 30 * MS;
    assert(mqvpn_steer_tx_pick(t, BOTH, 2, LEN, now) == 1);
    mqvpn_steer_tx_free(t);
}

static void
test_outage_losses_do_not_count_against_the_path_later(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    for (uint64_t id = 1; id <= 100; id++)
        send_on(t, id, 0, 1, now + id * 100);
    /* the path comes back 2 s later and reports them all lost */
    now += 2000 * MS;
    for (uint64_t id = 1; id <= 100; id++)
        mqvpn_steer_tx_on_lost(t, id, now);
    assert(mqvpn_steer_tx_eta(t, 0, LEN, now + 1 * MS) < 40 * MS);
    assert(mqvpn_steer_tx_pick(t, BOTH, 2, LEN, now + 1 * MS) == 0);
    mqvpn_steer_tx_free(t);
}

static void
test_untracked_and_recycled_ids(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    assert(mqvpn_steer_tx_on_acked(t, 5, now) == -1);
    assert(mqvpn_steer_tx_on_lost(t, 5, now) == -1);
    send_on(t, 5, 0, 1, now);
    /* the ring comes round: id 5 + 8192 takes the slot, the old packet
     * stops counting */
    send_on(t, 5 + 8192, 1, 1, now + 1 * MS);
    assert(mqvpn_steer_tx_inflight(t, 0) == 0);
    assert(mqvpn_steer_tx_on_acked(t, 5, now + 30 * MS) == -1);
    assert(mqvpn_steer_tx_on_acked(t, 5 + 8192, now + 80 * MS) == 1);
    /* an oversize frame is tracked but cannot be sent again */
    static uint8_t big[4000];
    mqvpn_steer_tx_sent(t, 9000, 0, big, sizeof(big), 1, now + 100 * MS);
    assert(mqvpn_steer_tx_on_lost(t, 9000, now + 140 * MS) == 1);
    mqvpn_steer_tx_free(t);
}

static void
test_slow_path_share_follows_the_overflow(void)
{
    mqvpn_steer_tx_t *t = mk();
    uint64_t now = 1000 * MS;
    int count[2] = {0, 0};
    /* both paths answer at their RTT whatever the load, so the fast one
     * keeps everything even at four times the rate */
    uint64_t id = stream(t, 1, &now, 300, 667, count);
    count[0] = count[1] = 0;
    stream(t, id, &now, 3000, 167, count);
    assert(count[0] == 3000);
    mqvpn_steer_tx_free(t);
}

/* One path alone behind a link of `cap` bytes/s (changed to `cap2` between
 * t1 and t2) with a round trip of `rtt`: packets arrive every `gap`, wait in
 * a line while should_wait says so and are dropped after 400 ms there, like
 * the sender does it. Reports what went out and the longest time from send
 * to report among packets sent after `from`. */
typedef struct {
    int offered, sent, dropped, waited;
    uint64_t worst_us;
} link_res_t;

static void
link_run(mqvpn_steer_tx_t *t, uint64_t rtt, uint64_t cap, uint64_t cap2, uint64_t t1,
         uint64_t t2, uint64_t gap, uint64_t dur, uint64_t from, link_res_t *r)
{
    enum { W = 8192 };
    static uint64_t due[W], sent_at[W], line[W];
    uint64_t now = 1000 * MS, start = now, link_free = now;
    uint64_t head = 1, tail = 1; /* ids sent: [head, tail) not yet reported */
    int ln = 0, lh = 0;          /* the waiting line: arrival times, a ring */
    memset(r, 0, sizeof(*r));
    for (; now - start < dur; now += gap) {
        while (head < tail && due[head % W] <= now) {
            mqvpn_steer_tx_on_acked(t, head, due[head % W]);
            if (sent_at[head % W] - start >= from &&
                due[head % W] - sent_at[head % W] > r->worst_us)
                r->worst_us = due[head % W] - sent_at[head % W];
            head++;
        }
        line[(lh + ln++) % W] = now;
        r->offered++;
        while (ln) {
            if (now - line[lh % W] > 400 * MS) {
                lh++, ln--;
                r->dropped++;
                continue;
            }
            if (mqvpn_steer_tx_should_wait(t, 0, LEN, now)) {
                r->waited++;
                break;
            }
            uint64_t c = now - start >= t1 && now - start < t2 ? cap2 : cap;
            if (link_free < now) link_free = now;
            link_free += LEN * 1000000ull / c;
            assert(tail - head < W);
            due[tail % W] = link_free + rtt;
            sent_at[tail % W] = now;
            send_on(t, tail++, 0, 1, now);
            lh++, ln--;
            r->sent++;
        }
    }
}

static mqvpn_steer_tx_t *
mk_one(uint64_t rtt)
{
    mqvpn_steer_tx_t *t = mqvpn_steer_tx_new();
    assert(t);
    mqvpn_steer_tx_bind_path(t, 0, 100);
    mqvpn_steer_tx_set_path_rtt(t, 0, rtt);
    return t;
}

static void
test_one_slow_path_keeps_its_delay_bounded(void)
{
    /* 2.5 Mbps of video into 1 Mbps with a 300 ms round trip (3G). */
    mqvpn_steer_tx_t *t = mk_one(300 * MS);
    link_res_t r;
    mqvpn_steer_tx_stats_t st;
    link_run(t, 300 * MS, 125000, 125000, 0, 0, 4480, 30000 * MS, 3000 * MS, &r);
    mqvpn_steer_tx_get_stats(t, &st);
    /* unguarded, the last packet would be 18 s behind */
    assert(r.worst_us < 1200 * MS);
    /* and the link is used: it can take 2678 packets in 30 s */
    assert(r.sent > 2678 * 85 / 100 && r.sent <= 2700);
    assert(r.dropped > 0 && st.drains > 0);
    mqvpn_steer_tx_free(t);
}

static void
test_one_path_with_room_never_waits(void)
{
    /* the same stream into 6 Mbps, 60 ms */
    mqvpn_steer_tx_t *t = mk_one(60 * MS);
    link_res_t r;
    mqvpn_steer_tx_stats_t st;
    link_run(t, 60 * MS, 750000, 750000, 0, 0, 4480, 20000 * MS, 0, &r);
    mqvpn_steer_tx_get_stats(t, &st);
    assert(r.waited == 0 && r.dropped == 0 && r.sent == r.offered);
    assert(st.drains == 0);
    assert(r.worst_us < 80 * MS);
    mqvpn_steer_tx_free(t);
}

static void
test_one_path_follows_a_dip_and_comes_back(void)
{
    /* 6 Mbps falling to 1.6 Mbps from second 5 to second 15 */
    mqvpn_steer_tx_t *t = mk_one(60 * MS);
    link_res_t r;
    link_run(t, 60 * MS, 750000, 200000, 5000 * MS, 15000 * MS, 4480, 15000 * MS,
             7000 * MS, &r);
    assert(r.worst_us < 700 * MS);
    int sent_in_dip = r.sent - (int)(5000 * MS / 4480);
    assert(sent_in_dip > 1428 * 85 / 100); /* 1428 fit in the 10 s */
    mqvpn_steer_tx_free(t);

    /* after the dip nothing waits any more */
    t = mk_one(60 * MS);
    link_run(t, 60 * MS, 750000, 200000, 5000 * MS, 15000 * MS, 4480, 30000 * MS,
             18000 * MS, &r);
    assert(r.worst_us < 100 * MS);
    link_res_t r2;
    mqvpn_steer_tx_free(t);
    t = mk_one(60 * MS);
    link_run(t, 60 * MS, 750000, 200000, 5000 * MS, 15000 * MS, 4480, 18000 * MS, 0, &r2);
    assert(r.dropped == r2.dropped); /* no drop after second 18 */
    mqvpn_steer_tx_free(t);
}

static void
test_a_path_that_never_reports_is_not_closed_for_good(void)
{
    mqvpn_steer_tx_t *t = mk_one(60 * MS);
    uint64_t now = 1000 * MS;
    mqvpn_steer_tx_stats_t st;
    for (uint64_t id = 1; id <= 5; id++)
        send_on(t, id, 0, 1, now);
    /* nothing comes back: the path is left alone ... */
    now += 300 * MS;
    assert(mqvpn_steer_tx_should_wait(t, 0, LEN, now) == 1);
    mqvpn_steer_tx_get_stats(t, &st);
    assert(st.drains == 1);
    now += 4000 * MS;
    assert(mqvpn_steer_tx_should_wait(t, 0, LEN, now) == 1);
    /* ... but not for ever: after 5 s the five are written off */
    now += 1100 * MS;
    assert(mqvpn_steer_tx_should_wait(t, 0, LEN, now) == 0);
    assert(mqvpn_steer_tx_inflight(t, 0) == 0);
    /* and a report that still comes changes nothing */
    assert(mqvpn_steer_tx_on_acked(t, 1, now + 1 * MS) == 0);
    assert(mqvpn_steer_tx_inflight(t, 0) == 0);
    mqvpn_steer_tx_free(t);
}

int
main(void)
{
    printf("=== test_steer_tx ===\n");
    RUN(test_one_path_has_no_choice);
    RUN(test_fast_path_carries_a_stream_it_can_hold);
    RUN(test_spills_to_slow_path_when_fast_one_fills);
    RUN(test_stalled_path_is_avoided);
    RUN(test_lost_packet_goes_out_again_on_the_other_path);
    RUN(test_resent_once_and_lost_twice_counts_lost);
    RUN(test_stale_loss_is_not_resent);
    RUN(test_no_resend_without_a_second_path);
    RUN(test_held_packet_is_sent_again_only_with_dedup);
    RUN(test_resends_stay_within_budget);
    RUN(test_idle_path_gets_a_probe);
    RUN(test_stalled_path_is_asked_again_often);
    RUN(test_lost_packet_returns_to_its_path_when_the_other_is_full);
    RUN(test_packets_wait_while_no_path_delivers_soon);
    RUN(test_probe_copy_stands_in_for_a_lost_original);
    RUN(test_detached_path_hands_its_packets_over);
    RUN(test_lossy_path_loses_to_a_clean_one_about_as_fast);
    RUN(test_outage_losses_do_not_count_against_the_path_later);
    RUN(test_untracked_and_recycled_ids);
    RUN(test_slow_path_share_follows_the_overflow);
    RUN(test_one_slow_path_keeps_its_delay_bounded);
    RUN(test_one_path_with_room_never_waits);
    RUN(test_one_path_follows_a_dip_and_comes_back);
    RUN(test_a_path_that_never_reports_is_not_closed_for_good);
    printf("\n=== test_steer_tx: %d passed ===\n", g_run);
    return 0;
}
