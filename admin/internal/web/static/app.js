"use strict";
// mqvpn-admin page scripts. All text from the server is set with textContent.
(function () {
  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined && text !== null) e.textContent = String(text);
    return e;
  }
  function icon(name) { return el("span", "icon", name); }

  function bytes(n) {
    var u = ["B", "KB", "MB", "GB", "TB"], i = 0;
    n = Number(n) || 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (i ? n.toFixed(1) : n) + " " + u[i];
  }
  function rate(bps) {
    var b = (Number(bps) || 0) * 8, u = ["bit/s", "kbit/s", "Mbit/s", "Gbit/s"], i = 0;
    while (b >= 1000 && i < u.length - 1) { b /= 1000; i++; }
    return (i ? b.toFixed(1) : Math.round(b)) + " " + u[i];
  }
  function dur(s) {
    s = Number(s) || 0;
    var d = Math.floor(s / 86400), h = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
    if (d) return d + "d " + h + "h";
    if (h) return h + "h " + m + "m";
    if (m) return m + "m";
    return s + "s";
  }
  function pct(v) {
    if (v === undefined || v === null || v < 0) return "–";
    return (v < 10 ? v.toFixed(2) : v.toFixed(1)) + " %";
  }
  function lossClass(v) { return v < 0 ? "" : v >= 5 ? "t-bad" : v >= 1 ? "t-warn" : "t-ok"; }

  // ----- menu toggle (small screens)
  var mt = document.querySelector(".menu-toggle");
  if (mt) mt.addEventListener("click", function () { document.body.classList.toggle("menu-open"); });

  // ----- copy buttons
  document.querySelectorAll("[data-copy]").forEach(function (b) {
    b.addEventListener("click", function () {
      var t = document.getElementById(b.getAttribute("data-copy"));
      if (!t) return;
      t.select();
      var done = function () { var o = b.textContent; b.textContent = "Copied"; setTimeout(function () { b.textContent = o; }, 1500); };
      if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(t.value).then(done, function () { document.execCommand("copy"); done(); });
      else { document.execCommand("copy"); done(); }
    });
  });

  // ----- confirmation for dangerous forms
  document.querySelectorAll("form[data-confirm]").forEach(function (f) {
    f.addEventListener("submit", function (e) {
      if (!window.confirm(f.getAttribute("data-confirm"))) e.preventDefault();
    });
  });

  // ----- auto refresh (pending enrollment)
  var ar = document.querySelector("[data-autorefresh]");
  if (ar) setTimeout(function () { window.location.reload(); }, Number(ar.getAttribute("data-autorefresh")) * 1000);

  // ----- Status page
  var root = document.getElementById("status-root");
  if (!root) return;
  var api = root.getAttribute("data-api");
  var open = {};

  function tile(label, value) {
    var t = el("div", "tile");
    t.appendChild(el("div", "label", label));
    t.appendChild(el("div", "value", value));
    return t;
  }

  function pathTable(c) {
    var wrap = el("div");
    var tbl = el("table");
    var head = el("tr");
    ["Path", "State", "Traffic share", "Rate (1 min)", "Loss (all / 1 min)", "RTT (min)"].forEach(function (h) { head.appendChild(el("th", null, h)); });
    var thead = el("thead"); thead.appendChild(head); tbl.appendChild(thead);
    var tb = el("tbody");
    (c.paths || []).forEach(function (p, i) {
      var tr = el("tr");
      tr.appendChild(el("td", null, "Path " + (i + 1)));
      var st = el("td"); var ch = el("span", "chip");
      ch.appendChild(el("span", "dot " + (p.state === "active" ? "ok" : p.state === "validating" || p.state === "init" ? "warn" : "")));
      ch.appendChild(el("span", null, p.state)); st.appendChild(ch); tr.appendChild(st);
      var bt = el("td", "num share"); bt.appendChild(el("span", null, pct(p.share)));
      var bar = el("div", "bar"); var fill = el("span"); fill.style.width = Math.min(100, p.share || 0) + "%"; bar.appendChild(fill); bt.appendChild(bar); tr.appendChild(bt);
      tr.appendChild(el("td", "num", rate(p.rate_bps)));
      var lt = el("td", "num");
      lt.appendChild(el("span", lossClass(p.loss), pct(p.loss))); lt.appendChild(document.createTextNode(" / "));
      lt.appendChild(el("span", lossClass(p.loss_recent), pct(p.loss_recent))); tr.appendChild(lt);
      tr.appendChild(el("td", "num", p.srtt_ms + " ms (" + p.min_rtt_ms + ")"));
      tb.appendChild(tr);
    });
    tbl.appendChild(tb);
    wrap.appendChild(tbl);
    wrap.appendChild(el("div", "muted", "The server does not know which path is Wi-Fi and which is mobile data. Loss counts QUIC packets the server declared lost on that path; shares count bytes since the device connected."));
    return wrap;
  }

  function render(v) {
    root.textContent = "";
    if (!v.ok) {
      var f = el("div", "flash error");
      f.appendChild(el("strong", null, "The mqvpn server does not answer. "));
      f.appendChild(el("span", null, v.error || ""));
      root.appendChild(f);
      return;
    }
    var tiles = el("div", "tiles");
    tiles.appendChild(tile("Online devices", v.n_clients));
    tiles.appendChild(tile("Sent", bytes(v.bytes_tx)));
    tiles.appendChild(tile("Received", bytes(v.bytes_rx)));
    tiles.appendChild(tile("Packet loss (server)", pct(v.server_loss)));
    tiles.appendChild(tile("Uptime", dur(v.uptime_sec)));
    tiles.appendChild(tile("mqvpn version", v.version || "–"));
    root.appendChild(tiles);

    var wrap = el("div", "table-wrap");
    var tbl = el("table");
    var head = el("tr");
    ["", "Device", "Connected from", "Connected for", "Paths", "Down / Up (1 min)", "Sent / Received", "Loss (all / 1 min)"].forEach(function (h) { head.appendChild(el("th", null, h)); });
    var thead = el("thead"); thead.appendChild(head); tbl.appendChild(thead);
    var tb = el("tbody");
    var clients = v.clients || [];
    if (!clients.length) {
      var tr0 = el("tr"); var td0 = el("td", "muted", "No device is connected."); td0.colSpan = 8; tr0.appendChild(td0); tb.appendChild(tr0);
    }
    clients.forEach(function (c) {
      var key = c.user + "|" + c.endpoint;
      var tr = el("tr");
      var tdb = el("td"); var b = el("button", "btn icon-only"); b.type = "button"; b.title = "Show paths";
      b.appendChild(icon(open[key] ? "expand_less" : "expand_more")); tdb.appendChild(b); tr.appendChild(tdb);
      var name = el("td"); var ch = el("span", "chip"); ch.appendChild(el("span", "dot ok")); ch.appendChild(el("span", null, c.user)); name.appendChild(ch);
      name.appendChild(el("div", "mono muted small", c.vpn_ip)); tr.appendChild(name);
      tr.appendChild(el("td", "mono", c.endpoint));
      tr.appendChild(el("td", null, dur(c.connected_sec)));
      tr.appendChild(el("td", "num", c.active_paths + " / " + (c.paths || []).length));
      tr.appendChild(el("td", "num", rate(c.rate_tx_bps) + " / " + rate(c.rate_rx_bps)));
      tr.appendChild(el("td", "num", bytes(c.bytes_tx) + " / " + bytes(c.bytes_rx)));
      var lt = el("td", "num");
      lt.appendChild(el("span", lossClass(c.loss), pct(c.loss))); lt.appendChild(document.createTextNode(" / "));
      lt.appendChild(el("span", lossClass(c.loss_recent), pct(c.loss_recent))); tr.appendChild(lt);
      tb.appendChild(tr);
      var dr = el("tr", "detail"); var dtd = el("td"); dtd.colSpan = 8; dtd.appendChild(pathTable(c)); dr.appendChild(dtd);
      dr.hidden = !open[key];
      tb.appendChild(dr);
      b.addEventListener("click", function () { open[key] = !open[key]; dr.hidden = !open[key]; b.firstChild.textContent = open[key] ? "expand_less" : "expand_more"; });
    });
    tbl.appendChild(tb);
    wrap.appendChild(tbl);
    root.appendChild(wrap);
    root.appendChild(el("div", "muted", "Updated " + new Date(v.updated).toLocaleTimeString() + " · refreshes every 5 seconds"));
  }

  function load() {
    fetch(api, { credentials: "same-origin", cache: "no-store" })
      .then(function (r) { if (r.status === 401) { window.location.reload(); throw new Error("login"); } return r.json(); })
      .then(render)
      .catch(function () {})
      .finally(function () { setTimeout(load, 5000); });
  }
  load();
})();
