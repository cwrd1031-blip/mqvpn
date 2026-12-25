// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 mp0rta and mqvpn contributors

#include "steer_tx.h"

#include "libmqvpn.h" /* MQVPN_MAX_PATHS */

#include <stdlib.h>
#include <string.h>

#define ST_ENT   8192u /* tracked datagrams, a ring by id; power of two */
#define ST_STORE 2048u /* frames kept for a resend, a ring; power of two */
#define ST_FRAME 1600u /* largest frame kept; a larger one is never sent again */
#define ST_LOSTQ 2048u /* lost packets waiting for their resend; power of two */

/* All times in us. */
#define ST_RTT_DEFAULT 100000u   /* a path with no RTT sample at all */
#define ST_RTT_UNKNOWN 10000000u /* at or above: the transport has no sample */
#define ST_RTT_BKT     5000000u  /* the base is the lowest RTT of the last 5-10 s */
/* An ACK may wait this long at the receiver, and a lost packet is reported
 * about a quarter RTT late: not counted as queue. */
#define ST_SLACK       30000u
#define ST_STALL_SLACK 50000u   /* no report for this long, with packets overdue */
#define ST_STALL_COST  1000000u /* what a stalled path adds to its delivery time */
#define ST_RATE_BKT    150000u  /* delivery rate: the highest of the last 150-300 ms */
/* bytes/s assumed of a path that showed no more yet: lets a standby path
 * take about 25 packets per 76 ms before its own rate is known */
#define ST_RATE_FLOOR 500000u
#define ST_LOSS_BKT   500000u /* loss share of what was sent in the last 0.5-1 s */
#define ST_LOSS_MIN_N 20u     /* fewer reports judge nothing */
#define ST_LOSS_COST  500000u /* delivery time added at 100% loss (5 ms per 1%) */
/* A resend must be expected at the receiver within this long of the first
 * send: later, a live stream has moved on and the copy only adds load. */
#define ST_DEADLINE  500000u
#define ST_HELD_MIN  80000u  /* a packet is "held" after 2 x base + 50 ms, */
#define ST_HELD_MAX  300000u /* within these bounds */
#define ST_PROBE_GAP 200000u /* an idle path gets a copy this often */
/* A path that just stalled gets one this often for a while: it is used again
 * within a round trip of answering, not up to 200 ms later. */
#define ST_PROBE_GAP_STALLED 25000u
#define ST_PROBE_FAST_FOR    2000000u
/* Resends may add a quarter to what is sent, with this much saved up. */
#define ST_BUDGET_DIV   4u
#define ST_BUDGET_CAP   (512u * 1024u)
#define ST_BUDGET_START (64u * 1024u)
#define ST_SCAN_MAX     512 /* ids one held-packet scan may step over */
/* No path expected to deliver within this long: the packet waits. */
#define ST_PARK_ETA     250000u
#define ST_PARK_MAX_AGE 400000u /* a packet that waited this long is dropped */
#define ST_PARK         1024u   /* packets that may wait; a power of two */
/* One usable path. After its queue was found too long, for this long the
 * path is handed only what it was measured to deliver (a lower floor, a
 * small gain); still limited at the end, its queue is emptied again. */
#define ST_SAT_FOR        4000000u
#define ST_SAT_RATE_FLOOR 12500u /* 100 kbit/s */
#define ST_SAT_LIMITED    200000u
/* A queue not gone after this long is not coming back: reports that never
 * arrive must not keep the only path closed. */
#define ST_DRAIN_MAX 5000000u

enum { ST_FREE = 0, ST_UNRES, ST_ACKED, ST_LOST };
enum {
    ST_F_COPY = 1,      /* a resend or probe of ->orig */
    ST_F_STORED = 2,    /* its frame is in the store (unless overwritten) */
    ST_F_DEDUP = 4,     /* carries the dedup header */
    ST_F_RESENT = 8,    /* a copy was sent or is queued: never again */
    ST_F_COUNTED = 16,  /* reported to the owner as acked or lost */
    ST_F_COPY_OUT = 32, /* a copy is unresolved: it may still decide */
};

typedef struct {
    uint64_t id;
    uint64_t orig; /* ST_F_COPY: the original's id */
    uint64_t sent_us;
    uint64_t d0;    /* the path's delivered bytes when this was sent */
    uint64_t t0_us; /* and the time of its latest delivery then */
    uint32_t store;
    uint16_t len;
    uint8_t path, gen;
    uint8_t state, flags;
} st_ent_t;

typedef struct {
    int bound;
    uint64_t xqc_id;
    uint8_t gen; /* bumped on detach: older entries no longer count here */
    uint64_t inflight;
    uint32_t n_unres;
    uint64_t oldest; /* no unresolved entry of this path has a lower id */
    uint64_t held;   /* ids below were examined by the held-packet scan */
    uint64_t delivered, delivered_us;
    uint64_t last_report_us; /* latest ack or loss report (or idle restart) */
    uint64_t last_send_us, last_probe_us;
    uint64_t xqc_min_rtt;
    uint64_t rtt_bkt, rtt_cur, rtt_prev;    /* lowest sample per bucket; 0 none */
    uint64_t rate_bkt, rate_cur, rate_prev; /* highest sample per bucket */
    uint64_t loss_bkt;
    uint32_t ack_cur, lost_cur, ack_prev, lost_prev;
    uint64_t loss_from_us; /* losses of packets sent before this do not count */
    /* its queue (mqvpn_steer_tx_should_wait) */
    uint8_t draining; /* nothing more until what was sent is resolved */
    uint64_t drain_from_us;
    uint64_t sat_until_us; /* found full: cautious until then; 0 not */
    uint64_t sat_rate;     /* what it delivered while it was emptied */
    uint64_t empty_us;     /* when it last had nothing unresolved */
    uint64_t limited_us;   /* the latest time a packet had to wait for it */
} st_path_t;

struct mqvpn_steer_tx_s {
    st_ent_t *ent;
    uint8_t *frames;       /* ST_STORE x ST_FRAME */
    uint64_t *store_owner; /* id + 1 of the entry whose frame the slot holds */
    uint32_t store_next;
    uint64_t head; /* highest tracked id + 1 */
    st_path_t path[MQVPN_MAX_PATHS];
    uint64_t lostq[ST_LOSTQ];
    uint32_t lostq_head, lostq_n;
    uint64_t tokens;
    int last_pick;
    /* packets waiting for a path: a ring, allocated when first needed */
    uint8_t *park_frames; /* ST_PARK x ST_FRAME */
    struct st_park_s {
        uint64_t t_us;
        uint16_t len;
        uint8_t dedup;
    } *park;
    uint32_t park_head, park_n;
    mqvpn_steer_tx_stats_t stats;
};

mqvpn_steer_tx_t *
mqvpn_steer_tx_new(void)
{
    mqvpn_steer_tx_t *t = calloc(1, sizeof(*t));
    if (!t) return NULL;
    t->ent = calloc(ST_ENT, sizeof(*t->ent));
    t->frames = malloc((size_t)ST_STORE * ST_FRAME);
    t->store_owner = calloc(ST_STORE, sizeof(*t->store_owner));
    if (!t->ent || !t->frames || !t->store_owner) {
        mqvpn_steer_tx_free(t);
        return NULL;
    }
    t->tokens = ST_BUDGET_START;
    t->last_pick = -1;
    return t;
}

void
mqvpn_steer_tx_free(mqvpn_steer_tx_t *t)
{
    if (!t) return;
    free(t->ent);
    free(t->frames);
    free(t->store_owner);
    free(t->park_frames);
    free(t->park);
    free(t);
}

static int
st_path_ok(int path)
{
    return path >= 0 && path < MQVPN_MAX_PATHS;
}

static st_ent_t *
st_find(mqvpn_steer_tx_t *t, uint64_t id)
{
    st_ent_t *e = &t->ent[id & (ST_ENT - 1)];
    return e->state != ST_FREE && e->id == id ? e : NULL;
}

/* The lowest id an entry can still have. */
static uint64_t
st_floor(const mqvpn_steer_tx_t *t)
{
    return t->head > ST_ENT ? t->head - ST_ENT : 0;
}

/* Two buckets of `size` us: *cur is the open one, *prev the one before. */
static void
st_rotate(uint64_t now, uint64_t size, uint64_t *bkt, uint64_t *cur, uint64_t *prev)
{
    uint64_t id = now / size;
    if (id == *bkt) return;
    *prev = id == *bkt + 1 ? *cur : 0;
    *cur = 0;
    *bkt = id;
}

static void
st_rotate_loss(st_path_t *p, uint64_t now)
{
    uint64_t id = now / ST_LOSS_BKT;
    if (id == p->loss_bkt) return;
    int next = id == p->loss_bkt + 1;
    p->ack_prev = next ? p->ack_cur : 0;
    p->lost_prev = next ? p->lost_cur : 0;
    p->ack_cur = p->lost_cur = 0;
    p->loss_bkt = id;
}

/* A path's delay with nothing queued. */
static uint64_t
st_base(st_path_t *p, uint64_t now)
{
    st_rotate(now, ST_RTT_BKT, &p->rtt_bkt, &p->rtt_cur, &p->rtt_prev);
    uint64_t m = p->rtt_cur;
    if (p->rtt_prev && (!m || p->rtt_prev < m)) m = p->rtt_prev;
    if (m) return m;
    return p->xqc_min_rtt ? p->xqc_min_rtt : ST_RTT_DEFAULT;
}

static uint64_t
st_rate(st_path_t *p, uint64_t now)
{
    st_rotate(now, ST_RATE_BKT, &p->rate_bkt, &p->rate_cur, &p->rate_prev);
    return p->rate_cur > p->rate_prev ? p->rate_cur : p->rate_prev;
}

/* How long the path's oldest unresolved packet has waited; 0 with none. */
static uint64_t
st_oldest_age(mqvpn_steer_tx_t *t, int pi, uint64_t now)
{
    st_path_t *p = &t->path[pi];
    if (p->n_unres == 0) {
        p->oldest = t->head;
        return 0;
    }
    uint64_t lo = st_floor(t);
    if (p->oldest < lo) p->oldest = lo;
    for (; p->oldest < t->head; p->oldest++) {
        const st_ent_t *e = &t->ent[p->oldest & (ST_ENT - 1)];
        if (e->id == p->oldest && e->state == ST_UNRES && e->path == pi &&
            e->gen == p->gen)
            return now > e->sent_us ? now - e->sent_us : 0;
    }
    return 0;
}

static uint64_t
st_loss_cost(st_path_t *p, uint64_t now)
{
    st_rotate_loss(p, now);
    uint64_t lost = (uint64_t)p->lost_cur + p->lost_prev;
    uint64_t n = lost + p->ack_cur + p->ack_prev;
    if (n < ST_LOSS_MIN_N) return 0;
    return lost * ST_LOSS_COST / n;
}

/* Packets are overdue and the path has reported nothing for a while: an
 * outage, not a queue. */
static int
st_stalled(const st_path_t *p, uint64_t base, uint64_t oldest_age, uint64_t now)
{
    uint64_t slack = base / 2 > ST_STALL_SLACK ? base / 2 : ST_STALL_SLACK;
    return oldest_age > base + slack && now > p->last_report_us &&
           now - p->last_report_us > slack;
}

/*
 * When a len-byte packet handed to the path now is expected to be reported
 * delivered. The larger of two views:
 *  - measured: the base delay plus how long the oldest unresolved packet is
 *    overdue. Lags by one delay, but needs no capacity estimate.
 *  - predicted: what is in flight plus this packet, at the path's delivery
 *    rate. No lag for what this module sends itself. While nothing is
 *    overdue the rate measured is only what was offered, so the path is
 *    credited with twice that (and never under the floor), which lets its
 *    share double per round trip.
 * A path that reports nothing while packets are overdue is stalled (an
 * outage, not a queue): it gets a second added, so any answering path wins.
 * Loss adds a cost too, so of two paths about as fast the clean one wins.
 */
/* The delivery time without the loss cost: what a queue or an outage adds. */
static uint64_t
st_delay(mqvpn_steer_tx_t *t, int pi, size_t len, uint64_t now, int *stalled)
{
    st_path_t *p = &t->path[pi];
    uint64_t base = st_base(p, now);
    uint64_t age = st_oldest_age(t, pi, now);
    /* everything sent more than half a round trip ago is resolved: empty */
    if (p->draining && age <= base / 2) {
        p->draining = 0;
        p->sat_until_us = now + ST_SAT_FOR; /* counted from here: a drain can take long */
        p->empty_us = now;
    }
    uint64_t q = age > base + ST_SLACK ? age - base - ST_SLACK : 0;
    uint64_t rate = st_rate(p, now);
    uint64_t floor = ST_RATE_FLOOR;
    uint64_t ahead = 0;
    if (now < p->sat_until_us) {
        /* Sent into an empty path, nothing has reached the far end yet: the
         * whole round trip is still ahead of what waits behind it. */
        uint64_t since = now - p->empty_us;
        if (since < base) ahead = base - since;
        /* Found full a moment ago: what it delivered then is its capacity.
         * Remembered apart: on a slow path the window above has run out by
         * the time its queue is empty. */
        floor = ST_SAT_RATE_FLOOR;
        if (rate < p->sat_rate) rate = p->sat_rate;
        if (!q) rate += rate / 4;
    } else if (!q) {
        rate *= 2;
    }
    if (rate < floor) rate = floor;
    uint64_t pred = (p->inflight + len) * 1000000u / rate + ahead;
    /* What the oldest packet still out has waited is a floor, except on a
     * path just measured full: there it is the size of the last burst, and
     * holding back until it clears leaves the path idle in between. */
    uint64_t eta = pred;
    if (now >= p->sat_until_us && base + q > pred) eta = base + q;
    if (eta < base) eta = base;
    int st = st_stalled(p, base, age, now);
    if (st)
        eta += ST_STALL_COST;
    else if (p->draining)
        eta += ST_STALL_COST / 2; /* not now, but sooner than one that is silent */
    if (stalled) *stalled = st;
    return eta;
}

static uint64_t
st_eta(mqvpn_steer_tx_t *t, int pi, size_t len, uint64_t now, int *stalled)
{
    uint64_t d = st_delay(t, pi, len, now, stalled);
    return d + st_loss_cost(&t->path[pi], now);
}

/* Beyond this delivery time a packet waits instead of being handed to the
 * path. Never under two round trips: a path that is slow by nature (a poor
 * 3G cell) is not a queue to wait out. */
static uint64_t
st_wait_limit(uint64_t base)
{
    uint64_t two = 2 * base + ST_SLACK;
    return two > ST_PARK_ETA ? two : ST_PARK_ETA;
}

uint64_t
mqvpn_steer_tx_eta(mqvpn_steer_tx_t *t, int path, size_t len, uint64_t now_us)
{
    if (!t || !st_path_ok(path)) return 0;
    return st_eta(t, path, len, now_us, NULL);
}

uint64_t
mqvpn_steer_tx_inflight(const mqvpn_steer_tx_t *t, int path)
{
    return t && st_path_ok(path) ? t->path[path].inflight : 0;
}

void
mqvpn_steer_tx_get_stats(const mqvpn_steer_tx_t *t, mqvpn_steer_tx_stats_t *out)
{
    if (t && out) *out = t->stats;
}

void
mqvpn_steer_tx_bind_path(mqvpn_steer_tx_t *t, int path, uint64_t xqc_path_id)
{
    if (!t || !st_path_ok(path)) return;
    st_path_t *p = &t->path[path];
    if (p->bound && p->xqc_id == xqc_path_id) return;
    uint8_t gen = p->gen;
    if (p->bound) gen++; /* slot reused without a detach in between */
    memset(p, 0, sizeof(*p));
    p->gen = gen;
    p->bound = 1;
    p->xqc_id = xqc_path_id;
    p->oldest = p->held = t->head;
}

static void
st_not_resent(mqvpn_steer_tx_t *t, int why)
{
    t->stats.expired++;
    if (why == 1)
        t->stats.nr_late++;
    else if (why == 2)
        t->stats.nr_slow++;
    else if (why == 3)
        t->stats.nr_stalled++;
    else
        t->stats.nr_other++;
}

static void
st_lostq_push(mqvpn_steer_tx_t *t, uint64_t id)
{
    if (t->lostq_n == ST_LOSTQ) { /* full: the oldest waits no longer */
        t->lostq_head = (t->lostq_head + 1) & (ST_LOSTQ - 1);
        t->lostq_n--;
        t->stats.expired++;
        t->stats.nr_other++;
    }
    t->lostq[(t->lostq_head + t->lostq_n) & (ST_LOSTQ - 1)] = id;
    t->lostq_n++;
}

static int
st_frame_kept(const mqvpn_steer_tx_t *t, const st_ent_t *e)
{
    return (e->flags & ST_F_STORED) && t->store_owner[e->store] == e->id + 1;
}

void
mqvpn_steer_tx_detach_path(mqvpn_steer_tx_t *t, int path, uint64_t now_us)
{
    if (!t || !st_path_ok(path)) return;
    st_path_t *p = &t->path[path];
    if (!p->bound) return;
    /* What the path still holds most likely never arrives. With the dedup
     * header a second copy costs nothing if it did. */
    for (uint64_t id = st_floor(t); id < t->head && p->n_unres; id++) {
        st_ent_t *e = &t->ent[id & (ST_ENT - 1)];
        if (e->id != id || e->state != ST_UNRES || e->path != path || e->gen != p->gen)
            continue;
        if (!(e->flags & (ST_F_COPY | ST_F_RESENT)) && (e->flags & ST_F_DEDUP) &&
            st_frame_kept(t, e) && now_us - e->sent_us <= ST_DEADLINE) {
            e->flags |= ST_F_RESENT;
            st_lostq_push(t, id);
        }
    }
    p->bound = 0;
    p->gen++;
    p->inflight = 0;
    p->n_unres = 0;
    if (t->last_pick == path) t->last_pick = -1;
}

void
mqvpn_steer_tx_set_path_rtt(mqvpn_steer_tx_t *t, int path, uint64_t min_rtt_us)
{
    if (!t || !st_path_ok(path) || !t->path[path].bound) return;
    t->path[path].xqc_min_rtt = min_rtt_us < ST_RTT_UNKNOWN ? min_rtt_us : 0;
}

int
mqvpn_steer_tx_pick(mqvpn_steer_tx_t *t, const int *usable, int n_usable, size_t len,
                    uint64_t now_us)
{
    if (!t || n_usable < 2) return -1;
    int best = -1;
    uint64_t best_eta = 0, last_eta = 0;
    int have_last = 0;
    for (int i = 0; i < n_usable; i++) {
        int pi = usable[i];
        if (!st_path_ok(pi) || !t->path[pi].bound) continue;
        int stalled = 0;
        uint64_t eta = st_eta(t, pi, len, now_us, &stalled);
        if (stalled) t->stats.stall_seen[pi]++;
        if (best < 0 || eta < best_eta) {
            best = pi;
            best_eta = eta;
        }
        if (pi == t->last_pick) {
            last_eta = eta;
            have_last = 1;
        }
    }
    if (best < 0) return -1;
    /* Stay on the path in use unless another is clearly earlier: two paths
     * about as fast would otherwise trade every other packet. */
    uint64_t margin = best_eta / 16 > 2000 ? best_eta / 16 : 2000;
    if (have_last && last_eta <= best_eta + margin) best = t->last_pick;
    t->last_pick = best;
    return best;
}

/* The entry leaves the unresolved state: the path's accounts follow, unless
 * the path it was sent on is gone. */
static void
st_resolve(mqvpn_steer_tx_t *t, st_ent_t *e, int acked, uint64_t now)
{
    st_path_t *p = &t->path[e->path];
    int counts = p->bound && p->gen == e->gen;
    /* The first report after an outage: what the outage swallowed is
     * reported lost next, all at once, and says nothing about the path as
     * it is now. Left in the loss share it would keep the path out of use
     * for another second, with everything queued on the slower one. */
    if (counts && st_stalled(p, st_base(p, now), st_oldest_age(t, e->path, now), now)) {
        p->loss_from_us = now;
        p->ack_cur = p->lost_cur = p->ack_prev = p->lost_prev = 0;
    }
    e->state = acked ? ST_ACKED : ST_LOST;
    if (!counts) return;
    p->inflight = p->inflight > e->len ? p->inflight - e->len : 0;
    if (p->n_unres) p->n_unres--;
    p->last_report_us = now;
    /* Loss is counted by when the packet was sent: what an outage swallowed
     * is reported all at once when the path answers again, and says nothing
     * about the path as it is then. */
    st_rotate_loss(p, now);
    uint64_t sb = e->sent_us / ST_LOSS_BKT;
    if (!acked && e->sent_us < p->loss_from_us) {
        /* swallowed by the outage */
    } else if (sb == p->loss_bkt) {
        if (acked)
            p->ack_cur++;
        else
            p->lost_cur++;
    } else if (sb + 1 == p->loss_bkt) {
        if (acked)
            p->ack_prev++;
        else
            p->lost_prev++;
    }
    if (!acked) return;
    p->delivered += e->len;
    p->delivered_us = now;
    if (now > e->sent_us) {
        uint64_t rtt = now - e->sent_us;
        st_rotate(now, ST_RTT_BKT, &p->rtt_bkt, &p->rtt_cur, &p->rtt_prev);
        if (!p->rtt_cur || rtt < p->rtt_cur) p->rtt_cur = rtt;
    }
    /* delivery rate over the round trip this packet closes */
    if (now > e->t0_us && now - e->t0_us >= 1000) {
        uint64_t r = (p->delivered - e->d0) * 1000000u / (now - e->t0_us);
        st_rotate(now, ST_RATE_BKT, &p->rate_bkt, &p->rate_cur, &p->rate_prev);
        if (r > p->rate_cur) p->rate_cur = r;
        if (p->draining && r > p->sat_rate) p->sat_rate = r;
    }
}

static st_ent_t *
st_track(mqvpn_steer_tx_t *t, uint64_t id, int path, size_t len, uint64_t now)
{
    if (!st_path_ok(path) || !t->path[path].bound) return NULL;
    st_ent_t *e = &t->ent[id & (ST_ENT - 1)];
    /* the ring came round to a packet never reported: it counts no longer */
    if (e->state == ST_UNRES) {
        st_path_t *op = &t->path[e->path];
        if (op->bound && op->gen == e->gen) {
            op->inflight = op->inflight > e->len ? op->inflight - e->len : 0;
            if (op->n_unres) op->n_unres--;
        }
    }
    st_path_t *p = &t->path[path];
    if (p->n_unres == 0) {
        /* a new busy period: the rate is measured from here, and the path
         * owes no report yet */
        p->delivered_us = now;
        p->last_report_us = now;
    }
    memset(e, 0, sizeof(*e));
    e->id = id;
    e->sent_us = now;
    e->d0 = p->delivered;
    e->t0_us = p->delivered_us;
    e->len = (uint16_t)(len > UINT16_MAX ? UINT16_MAX : len);
    e->path = (uint8_t)path;
    e->gen = p->gen;
    e->state = ST_UNRES;
    if (id >= t->head) t->head = id + 1;
    if (!p->inflight) p->empty_us = now;
    p->inflight += e->len;
    p->n_unres++;
    p->last_send_us = now;
    return e;
}

void
mqvpn_steer_tx_sent(mqvpn_steer_tx_t *t, uint64_t dgram_id, int path,
                    const uint8_t *frame, size_t len, int dedup, uint64_t now_us)
{
    if (!t) return;
    st_ent_t *e = st_track(t, dgram_id, path, len, now_us);
    if (!e) return;
    if (dedup) e->flags |= ST_F_DEDUP;
    if (frame && len <= ST_FRAME) {
        uint32_t s = t->store_next++ & (ST_STORE - 1);
        memcpy(t->frames + (size_t)s * ST_FRAME, frame, len);
        t->store_owner[s] = dgram_id + 1;
        e->store = s;
        e->flags |= ST_F_STORED;
    }
    t->tokens += len / ST_BUDGET_DIV;
    if (t->tokens > ST_BUDGET_CAP) t->tokens = ST_BUDGET_CAP;
    t->stats.picked[path]++;
}

void
mqvpn_steer_tx_sent_copy(mqvpn_steer_tx_t *t, uint64_t dgram_id, int path, size_t len,
                         uint64_t orig_id, uint64_t now_us)
{
    if (!t) return;
    st_ent_t *e = st_track(t, dgram_id, path, len, now_us);
    if (!e) return;
    e->flags |= ST_F_COPY;
    e->orig = orig_id;
    st_ent_t *o = st_find(t, orig_id);
    if (o && !(o->flags & ST_F_COPY)) o->flags |= ST_F_RESENT | ST_F_COPY_OUT;
}

int
mqvpn_steer_tx_on_acked(mqvpn_steer_tx_t *t, uint64_t dgram_id, uint64_t now_us)
{
    st_ent_t *e = t ? st_find(t, dgram_id) : NULL;
    if (!e) return -1;
    if (e->state != ST_UNRES) return 0;
    st_resolve(t, e, 1, now_us);
    if (e->flags & ST_F_COPY) {
        e = st_find(t, e->orig);
        if (!e || (e->flags & ST_F_COPY)) return 0;
        e->flags &= (uint8_t)~ST_F_COPY_OUT;
    }
    if (e->flags & ST_F_COUNTED) return 0;
    e->flags |= ST_F_COUNTED;
    return 1;
}

/* Another bound path that answers: where a resend could go. */
static int
st_has_other_path(mqvpn_steer_tx_t *t, int path)
{
    for (int i = 0; i < MQVPN_MAX_PATHS; i++)
        if (i != path && t->path[i].bound) return 1;
    return 0;
}

int
mqvpn_steer_tx_on_lost(mqvpn_steer_tx_t *t, uint64_t dgram_id, uint64_t now_us)
{
    st_ent_t *e = t ? st_find(t, dgram_id) : NULL;
    if (!e) return -1;
    if (e->state != ST_UNRES) return 0;
    st_resolve(t, e, 0, now_us);
    if (e->flags & ST_F_COPY) {
        st_ent_t *o = st_find(t, e->orig);
        if (!o || (o->flags & ST_F_COPY)) return 0;
        o->flags &= (uint8_t)~ST_F_COPY_OUT;
        /* the original is lost too, and waited for this copy */
        if (o->state != ST_LOST || (o->flags & ST_F_COUNTED)) return 0;
        o->flags |= ST_F_COUNTED;
        return 1;
    }
    if (e->flags & ST_F_COUNTED) return 0;
    if (e->flags & ST_F_COPY_OUT) return 0; /* its copy decides */
    if (!(e->flags & ST_F_RESENT) && st_frame_kept(t, e) &&
        now_us - e->sent_us <= ST_DEADLINE && t->tokens >= e->len &&
        st_has_other_path(t, e->path)) {
        e->flags |= ST_F_RESENT;
        st_lostq_push(t, dgram_id);
        return 0; /* the resend decides */
    }
    if (!(e->flags & ST_F_RESENT)) {
        t->stats.expired++;
        if (now_us - e->sent_us > ST_DEADLINE)
            t->stats.nr_late++;
        else
            t->stats.nr_other++;
    }
    e->flags |= ST_F_COUNTED;
    return 1;
}

/* The path to send e again on: the earliest other usable path, if the copy
 * is still expected within the deadline; -1 otherwise. */
enum { ST_NO_LATE = 1, ST_NO_SLOW, ST_NO_STALLED, ST_NO_OTHER };

static int
st_resend_target(mqvpn_steer_tx_t *t, const st_ent_t *e, const int *usable, int n_usable,
                 uint64_t now, int same_ok, int *why)
{
    uint64_t age = now > e->sent_us ? now - e->sent_us : 0;
    *why = ST_NO_OTHER;
    if (age > ST_DEADLINE) {
        *why = ST_NO_LATE;
        return -1;
    }
    if (t->tokens < e->len) return -1;
    int best = -1, best_stalled = 0;
    uint64_t best_eta = 0;
    for (int i = 0; i < n_usable; i++) {
        int pi = usable[i];
        if (!st_path_ok(pi) || !t->path[pi].bound) continue;
        if (pi == e->path && t->path[pi].gen == e->gen) continue;
        int stalled = 0;
        uint64_t eta = st_eta(t, pi, e->len, now, &stalled);
        if (best < 0 || eta < best_eta) {
            best = pi;
            best_eta = eta;
            best_stalled = stalled;
        }
    }
    if (best >= 0 && age + best_eta <= ST_DEADLINE) return best;
    if (best >= 0) *why = best_stalled ? ST_NO_STALLED : ST_NO_SLOW;
    /* Its own path, once that reported it lost: after an outage the path
     * answers again and is the only one that can still be in time. */
    if (same_ok && t->path[e->path].bound && t->path[e->path].gen == e->gen) {
        int ok = 0;
        for (int i = 0; i < n_usable; i++)
            if (usable[i] == e->path) ok = 1;
        if (ok && age + st_eta(t, e->path, e->len, now, NULL) <= ST_DEADLINE)
            return e->path;
    }
    return -1;
}

static int
st_resend_out(mqvpn_steer_tx_t *t, st_ent_t *e, int target, const uint8_t **frame,
              size_t *len, int *path, uint64_t *orig_id)
{
    e->flags |= ST_F_RESENT;
    t->tokens -= e->len;
    t->stats.resent++;
    *frame = t->frames + (size_t)e->store * ST_FRAME;
    *len = e->len;
    *path = target;
    *orig_id = e->id;
    return 1;
}

int
mqvpn_steer_tx_next_resend(mqvpn_steer_tx_t *t, const int *usable, int n_usable,
                           uint64_t now_us, const uint8_t **frame, size_t *len, int *path,
                           uint64_t *orig_id)
{
    if (!t) return 0;
    /* packets a path reported lost, or held when it went away */
    while (t->lostq_n) {
        uint64_t id = t->lostq[t->lostq_head];
        t->lostq_head = (t->lostq_head + 1) & (ST_LOSTQ - 1);
        t->lostq_n--;
        st_ent_t *e = st_find(t, id);
        if (!e || (e->flags & (ST_F_COPY | ST_F_COUNTED)) || e->state == ST_ACKED ||
            !st_frame_kept(t, e)) {
            if (e && e->state == ST_LOST) st_not_resent(t, 4);
            continue;
        }
        int why = 0;
        int target =
            st_resend_target(t, e, usable, n_usable, now_us, e->state == ST_LOST, &why);
        if (target < 0) {
            st_not_resent(t, why);
            continue;
        }
        return st_resend_out(t, e, target, frame, len, path, orig_id);
    }
    if (n_usable < 2) return 0;

    /* packets a path has held well beyond its usual delay: an outage shows
     * here long before the transport reports a loss */
    int steps = 0;
    for (int pi = 0; pi < MQVPN_MAX_PATHS; pi++) {
        st_path_t *p = &t->path[pi];
        if (!p->bound || p->n_unres == 0) {
            p->held = t->head;
            continue;
        }
        uint64_t thr = 2 * st_base(p, now_us) + 50000;
        if (thr < ST_HELD_MIN) thr = ST_HELD_MIN;
        if (thr > ST_HELD_MAX) thr = ST_HELD_MAX;
        uint64_t lo = st_floor(t);
        if (p->held < lo) p->held = lo;
        while (p->held < t->head && steps++ < ST_SCAN_MAX) {
            st_ent_t *e = &t->ent[p->held & (ST_ENT - 1)];
            if (e->id != p->held || e->state != ST_UNRES || e->path != pi ||
                e->gen != p->gen) {
                p->held++;
                continue;
            }
            if (now_us - e->sent_us < thr) break; /* the later ones are younger */
            p->held++;
            if ((e->flags & (ST_F_COPY | ST_F_RESENT)) || !(e->flags & ST_F_DEDUP) ||
                !st_frame_kept(t, e))
                continue;
            int why = 0;
            int target = st_resend_target(t, e, usable, n_usable, now_us, 0, &why);
            if (target < 0) continue; /* counted if the path reports it lost */
            t->stats.resent_held++;
            return st_resend_out(t, e, target, frame, len, path, orig_id);
        }
    }
    return 0;
}

static void
st_drain_start(mqvpn_steer_tx_t *t, st_path_t *p, uint64_t now)
{
    p->draining = 1;
    p->drain_from_us = now;
    p->sat_until_us = now + ST_SAT_FOR; /* moved on when the drain ends */
    p->sat_rate = st_rate(p, now);
    t->stats.drains++;
}

/* Stop counting what the path has not reported: a report that still comes
 * changes nothing any more. */
static void
st_write_off(mqvpn_steer_tx_t *t, int pi)
{
    st_path_t *p = &t->path[pi];
    for (uint64_t id = st_floor(t); id < t->head && p->n_unres; id++) {
        st_ent_t *e = &t->ent[id & (ST_ENT - 1)];
        if (e->id != id || e->state != ST_UNRES || e->path != pi || e->gen != p->gen)
            continue;
        e->state = ST_LOST;
        p->n_unres--;
    }
    p->inflight = 0;
    p->n_unres = 0;
}

/*
 * Whether a packet should wait instead of going to the path picked for it
 * (the earliest, or the only one). A path handed more than it delivers
 * queues the excess: a phone's modem holds seconds of it, and the
 * transport's own congestion control does not keep that short, so a live
 * stream then arrives seconds late for as long as the overload lasts. So:
 *  - a packet waits while the path's delivery time is over the limit. By
 *    delay alone: loss ranks paths, it is no reason to hold a packet;
 *  - once the queue was measured that long (or the path stalled), the path
 *    gets nothing more until everything sent on it is resolved. The queue is
 *    then empty and the next round trip measured is the path's base again:
 *    without this the base would creep up with a standing queue, and the
 *    limit with it;
 *  - for ST_SAT_FOR after that the path gets only what it was measured to
 *    deliver; still limited at the end, it is emptied again.
 */
int
mqvpn_steer_tx_should_wait(mqvpn_steer_tx_t *t, int path, size_t len, uint64_t now_us)
{
    if (!t || !st_path_ok(path) || !t->path[path].bound) return 0;
    st_path_t *p = &t->path[path];
    int stalled = 0;
    uint64_t d = st_delay(t, path, len, now_us, &stalled);
    if (p->draining) {
        if (now_us - p->drain_from_us <= ST_DRAIN_MAX) return 1;
        st_write_off(t, path);
        d = st_delay(t, path, len, now_us, &stalled); /* ends the drain */
    }
    uint64_t base = st_base(p, now_us);
    uint64_t age = st_oldest_age(t, path, now_us);
    if (p->sat_until_us && now_us >= p->sat_until_us) {
        int limited = p->limited_us && now_us - p->limited_us < ST_SAT_LIMITED;
        p->sat_until_us = 0;
        if (limited && age > base / 2) {
            st_drain_start(t, p, now_us);
            return 1;
        }
        d = st_delay(t, path, len, now_us, &stalled); /* no longer cautious */
    }
    uint64_t limit = st_wait_limit(base);
    if (d <= limit) return 0;
    p->limited_us = now_us ? now_us : 1;
    /* Measured, not only predicted from what is in flight, and well over
     * the limit: a path kept at the limit by the check above is not emptied
     * for that. */
    if (stalled || age > limit + limit / 2 + ST_SLACK) {
        st_drain_start(t, p, now_us);
    }
    return 1;
}

int
mqvpn_steer_tx_parked(const mqvpn_steer_tx_t *t)
{
    return t ? (int)t->park_n : 0;
}

void
mqvpn_steer_tx_park_pop(mqvpn_steer_tx_t *t)
{
    if (!t || !t->park_n) return;
    t->park_head = (t->park_head + 1) & (ST_PARK - 1);
    t->park_n--;
}

int
mqvpn_steer_tx_park(mqvpn_steer_tx_t *t, const uint8_t *frame, size_t len, int dedup,
                    uint64_t now_us)
{
    if (!t || !frame || len == 0 || len > ST_FRAME) return 0;
    if (!t->park) {
        t->park = calloc(ST_PARK, sizeof(*t->park));
        t->park_frames = malloc((size_t)ST_PARK * ST_FRAME);
        if (!t->park || !t->park_frames) {
            free(t->park);
            free(t->park_frames);
            t->park = NULL;
            t->park_frames = NULL;
            return 0;
        }
    }
    if (t->park_n == ST_PARK) { /* full: the oldest waits no longer */
        mqvpn_steer_tx_park_pop(t);
        t->stats.park_dropped++;
    }
    uint32_t s = (t->park_head + t->park_n) & (ST_PARK - 1);
    memcpy(t->park_frames + (size_t)s * ST_FRAME, frame, len);
    t->park[s].t_us = now_us;
    t->park[s].len = (uint16_t)len;
    t->park[s].dedup = dedup ? 1 : 0;
    t->park_n++;
    t->stats.parked++;
    return 1;
}

int
mqvpn_steer_tx_park_peek(mqvpn_steer_tx_t *t, uint64_t now_us, const uint8_t **frame,
                         size_t *len, int *dedup)
{
    if (!t) return 0;
    while (t->park_n) {
        const struct st_park_s *k = &t->park[t->park_head];
        if (now_us > k->t_us && now_us - k->t_us > ST_PARK_MAX_AGE) {
            mqvpn_steer_tx_park_pop(t);
            t->stats.park_dropped++;
            continue;
        }
        *frame = t->park_frames + (size_t)t->park_head * ST_FRAME;
        *len = k->len;
        *dedup = k->dedup;
        return 1;
    }
    return 0;
}

int
mqvpn_steer_tx_probe_due(mqvpn_steer_tx_t *t, const int *usable, int n_usable, int picked,
                         uint64_t now_us)
{
    if (!t) return -1;
    for (int i = 0; i < n_usable; i++) {
        int pi = usable[i];
        if (pi == picked || !st_path_ok(pi) || !t->path[pi].bound) continue;
        st_path_t *p = &t->path[pi];
        uint64_t last =
            p->last_send_us > p->last_probe_us ? p->last_send_us : p->last_probe_us;
        uint64_t gap = ST_PROBE_GAP;
        uint64_t age = st_oldest_age(t, pi, now_us);
        int stalled = st_stalled(p, st_base(p, now_us), age, now_us);
        if (age < ST_PROBE_FAST_FOR && stalled) gap = ST_PROBE_GAP_STALLED;
        /* being emptied and answering: a copy would only overtake the
         * packets that wait for it */
        if (p->draining && !stalled) continue;
        if (last && now_us - last < gap) continue;
        p->last_probe_us = now_us ? now_us : 1;
        t->stats.probes++;
        return pi;
    }
    return -1;
}
