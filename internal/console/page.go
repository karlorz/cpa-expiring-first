package console

// StatusHTML is the self-contained status page served at
// /v0/resource/plugins/expiring-first/status. The first payload is embedded server-side, so the
// page renders immediately and issues no request to start. It then reloads the cached snapshot
// from /v0/resource/plugins/expiring-first/data every 30 seconds while the tab is visible; that
// route only reads state. The Probe now button posts to the host's authenticated management
// route with a key the user types into the page, kept in memory only.
const StatusHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Expiring First</title>
<style>
  :root {
    --bg: #f8fafc; --surface: #ffffff; --surface-subtle: #f1f5f9; --border: #cbd5e1;
    --text: #0f172a; --text-muted: #475569; --primary: #1d4ed8;
    --success: #15803d; --success-bg: #dcfce7; --warning: #b45309; --warning-bg: #fef3c7;
    --danger: #b91c1c; --danger-bg: #fee2e2; --radius: 8px;
    --highlight: #eff6ff; --highlight-border: #bfdbfe;
    --mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --bg: #0b0f19; --surface: #111827; --surface-subtle: #1f2937; --border: #4b5563;
      --text: #f9fafb; --text-muted: #cbd5e1; --primary: #60a5fa;
      --success: #4ade80; --success-bg: #052e16; --warning: #fbbf24; --warning-bg: #451a03;
      --danger: #f87171; --danger-bg: #450a0a;
      --highlight: #1e3a5f; --highlight-border: #1d4ed8;
    }
  }
  * { box-sizing: border-box; margin: 0; padding: 0; }
  html, body { max-width: 100%; overflow-x: auto; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
    background: var(--bg); color: var(--text); line-height: 1.5; padding: 1.5rem; }
  .container { max-width: 1180px; margin: 0 auto; display: flex; flex-direction: column; gap: 1.25rem; }
  header { display: flex; flex-wrap: wrap; gap: 0.75rem; align-items: baseline; justify-content: space-between; }
  h1 { font-size: 1.4rem; }
  h2 { font-size: 1rem; margin-bottom: 0.35rem; }
  .muted { color: var(--text-muted); font-size: 0.85rem; overflow-wrap: anywhere; }
  .card { background: var(--surface); border: 1px solid var(--border); border-radius: var(--radius); padding: 1rem 1.1rem; min-width: 0; }
  .grid { display: grid; gap: 0.75rem; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); }
  .metric { background: var(--surface-subtle); border-radius: var(--radius); padding: 0.6rem 0.75rem; min-width: 0; }
  .metric .label { font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.04em; color: var(--text-muted); overflow-wrap: anywhere; }
  .metric .value { font-size: 1.05rem; font-weight: 600; font-family: var(--mono); overflow-wrap: anywhere; }
  .table-wrap { width: 100%; max-width: 100%; overflow-x: auto; -webkit-overflow-scrolling: touch; }
  table { width: 100%; border-collapse: collapse; font-size: 0.85rem; min-width: 48rem; }
  #combined-accounts .table-wrap table { min-width: 0; }
  .account-cards { display: none; }
  .account-card { border: 1px solid var(--border); border-radius: var(--radius); padding: 0.75rem; background: var(--surface-subtle); display: grid; gap: 0.5rem; min-width: 0; }
  .account-card-meta { display: flex; flex-wrap: wrap; gap: 0.35rem 0.75rem; align-items: baseline; }
  .account-card .file-cell { max-width: 100%; }
  .account-card .usage { min-width: 0; }
  details.docs { margin-top: 0.5rem; }
  details.docs > summary { cursor: pointer; color: var(--text-muted); font-size: 0.85rem; font-weight: 600; }
  th, td { text-align: left; padding: 0.45rem 0.5rem; border-bottom: 1px solid var(--border); vertical-align: top; }
  th { white-space: nowrap; }
  td.pins { min-width: 5.5rem; white-space: nowrap; }
  .file-cell, .ff-cell { display: flex; flex-direction: column; min-width: 0; max-width: 22rem; }
  .ff-cell { max-width: 7rem; }
  .file-name {
    display: -webkit-box; -webkit-box-orient: vertical; -webkit-line-clamp: 2;
    overflow: hidden; overflow-wrap: anywhere; word-break: break-word;
    font-family: var(--mono); font-size: 0.8rem; white-space: normal;
  }
  button.small { white-space: nowrap; }
  th { color: var(--text-muted); font-weight: 600; font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.04em; }
  tr:last-child td { border-bottom: none; }
  code { font-family: var(--mono); font-size: 0.8rem; overflow-wrap: anywhere; }
  .pill { display: inline-block; padding: 0.1rem 0.45rem; border-radius: 999px; font-size: 0.72rem; font-weight: 600; margin: 0 0.25rem 0.15rem 0; }
  .pill.ok { background: var(--success-bg); color: var(--success); }
  .pill.warn { background: var(--warning-bg); color: var(--warning); }
  .pill.bad { background: var(--danger-bg); color: var(--danger); }
  .pill.info { background: var(--surface-subtle); color: var(--text-muted); }
  .bar { position: relative; height: 8px; border-radius: 999px; background: var(--surface-subtle); overflow: hidden; min-width: 90px; }
  .bar span { position: absolute; inset: 0 auto 0 0; background: var(--primary); }
  .bar span.warn { background: var(--warning); }
  .bar span.bad { background: var(--danger); }
  .usage { min-width: 110px; }
  .usage .bar { margin-top: 0.25rem; }
  .empty { color: var(--text-muted); font-size: 0.85rem; font-style: italic; }
  .toolbar { display: flex; flex-wrap: wrap; gap: 0.5rem; align-items: center; }
  button, input { font: inherit; }
  button { background: var(--primary); color: #ffffff; border: 1px solid transparent; border-radius: var(--radius);
    padding: 0.4rem 0.8rem; font-weight: 600; cursor: pointer; }
  button.secondary { background: var(--surface-subtle); color: var(--text); border-color: var(--border); }
  button.small { padding: 0.2rem 0.45rem; font-size: 0.75rem; }
  button:disabled { opacity: 0.55; cursor: not-allowed; }
  input[type="password"] { border: 1px solid var(--border); border-radius: var(--radius); padding: 0.4rem 0.5rem;
    background: var(--surface); color: var(--text); min-width: 0; max-width: 100%; flex: 1 1 12rem; }
  .banner { border-radius: var(--radius); padding: 0.55rem 0.75rem; font-size: 0.85rem; border: 1px solid transparent; overflow-wrap: anywhere; }
  .banner.hidden, .hidden { display: none; }
  .banner.error { background: var(--danger-bg); color: var(--danger); border-color: var(--danger); }
  .banner.warn { background: var(--warning-bg); color: var(--warning); border-color: var(--warning); }
  .banner.ok { background: var(--success-bg); color: var(--success); border-color: var(--success); }
  details.details > summary { cursor: pointer; font-weight: 600; margin-bottom: 0.6rem; }
  .row-actions { display: flex; flex-wrap: nowrap; gap: 0.25rem; }
  body.embed .details, body.embed .mgmt { display: none !important; }
  body.embed { padding: 0.75rem; }
  @media (max-width: 720px) {
    body { padding: 0.75rem; }
    h1 { font-size: 1.2rem; }
    .grid { grid-template-columns: 1fr 1fr; }
    #combined-accounts .table-wrap { display: none; }
    #workbuddy-accounts .table-wrap { display: none; }
    .account-cards { display: grid; gap: 0.75rem; }
    .account-card .file-name { -webkit-line-clamp: unset; display: block; overflow: visible; }
    .table-wrap table { min-width: 0; width: 100%; }
    .table-wrap thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); }
    .table-wrap tbody tr { display: block; padding: 0.7rem 0; border-bottom: 1px solid var(--border); }
    .table-wrap td { display: grid; grid-template-columns: 7.5rem 1fr; gap: 0.35rem; border: 0; padding: 0.2rem 0; white-space: normal; min-width: 0; }
    .table-wrap td::before { content: attr(data-label); font-size: 0.7rem; font-weight: 700; letter-spacing: 0.04em; text-transform: uppercase; color: var(--text-muted); }
    .table-wrap td.pins { min-width: 0; }
    .row-actions { flex-wrap: wrap; }
  }
  .metric.highlight { background: var(--highlight); border: 1px solid var(--highlight-border); }
  .pill.expiry, .pill.next { background: #dbeafe; color: #1d4ed8; }
  .pill.exhausted { background: var(--surface-subtle); color: var(--text-muted); }
  .wb-head { display: flex; flex-wrap: wrap; gap: 0.75rem; align-items: flex-start; justify-content: space-between; }
  .wb-head h2 { display: flex; flex-wrap: wrap; gap: 0.4rem; align-items: center; margin-bottom: 0.35rem; }
  .wb-footer { display: flex; flex-wrap: wrap; gap: 0.5rem 1rem; justify-content: space-between; margin-top: 0.75rem; color: var(--text-muted); font-size: 0.8rem; }
  .dot { display: inline-block; width: 0.5rem; height: 0.5rem; border-radius: 999px; background: var(--success); margin-right: 0.35rem; vertical-align: middle; }
  .dot.off { background: var(--text-muted); }
  #workbuddy-global tr.wb-next, #workbuddy-global .account-card.wb-next { background: var(--highlight); }
  #workbuddy-global tr.wb-exhausted, #workbuddy-global .account-card.wb-exhausted { color: var(--text-muted); }
  #workbuddy-global tr.wb-stale, #workbuddy-global .account-card.wb-stale { background: var(--warning-bg); }
  #workbuddy-global tr.wb-error, #workbuddy-global .account-card.wb-error { background: var(--danger-bg); }
  #workbuddy-global .expires { color: var(--warning); font-weight: 600; }
  #workbuddy-global th, #workbuddy-global td { padding: 0.28rem 0.4rem; }
  #workbuddy-accounts .table-wrap table { min-width: 0; }
  #workbuddy-global .wb-remain-stack { display: flex; flex-direction: column; gap: 0.18rem; min-width: 0; }
  #workbuddy-global .wb-remain { margin-top: 0; min-width: 0; }
  #workbuddy-global .wb-remain-label { display: flex; justify-content: space-between; gap: 0.35rem; align-items: baseline; font-size: 0.7rem; color: var(--text-muted); min-width: 0; }
  #workbuddy-global .wb-remain-name { display: flex; flex-wrap: wrap; gap: 0.2rem; align-items: center; min-width: 0; }
  #workbuddy-global .wb-remain-value { overflow-wrap: anywhere; text-align: right; font-variant-numeric: tabular-nums; white-space: normal; }
  #workbuddy-global .wb-remain.missing .wb-remain-label { opacity: 0.85; }
  #workbuddy-global .wb-remain.missing .bar { background: repeating-linear-gradient(-45deg, var(--surface-subtle) 0 4px, transparent 4px 8px); border: 1px dashed var(--border); }
  #workbuddy-global .wb-remain.display-only .bar span { background: #64748b; opacity: 0.55; }
  #workbuddy-global .wb-remain .bar { min-width: 0; height: 6px; }
  .bar span.muted { background: transparent; }
  #workbuddy-accounts .account-card .wb-remain-label { flex-wrap: wrap; }
  @media (max-width: 720px) {
    #workbuddy-global .wb-remain-label { flex-direction: column; align-items: flex-start; gap: 0.1rem; }
    #workbuddy-global .wb-remain-value { text-align: left; }
  }
  @media (prefers-color-scheme: dark) {
    .pill.expiry, .pill.next { background: #1e3a5f; color: #93c5fd; }
  }
</style>
</head>
<body>
<div class="container">
  <header>
    <div>
      <h1>Expiring First</h1>
      <div class="muted">Weekly-soonest credential ranking with in-process quota probes.</div>
    </div>
    <div class="muted" id="generated"></div>
  </header>

  <div id="banner" class="banner hidden" role="status" aria-live="polite"></div>

  <section class="card">
    <h2>Accounts</h2>
    <p class="muted"><strong>Text fill-first #</strong> is Codex text routing (priority 100 is #1). <strong>Live order</strong> is the configured voice allowlist or independently saved automatic order. When enabled, fresh unused Codex weeks temporarily rank above saved pins. After usage is observed, the next unused week leads; when none remain, the pin leads again. Live order only decides voice. Rows default to text fill-first; opt in to Live order with the sort control. Empty weekly/five-hour cells mean the snapshot has no probe yet — browser refresh does not probe. Weekly and five-hour numbers are text quota; they are not Live minutes remaining. WorkBuddy Global is a separate group below; it is not mixed into this Codex table.</p>
    <p class="muted" id="probe-status"></p>
    <div class="grid" id="header-chips"></div>
    <div class="toolbar" id="sort-bar" style="margin-top:0.75rem"></div>
    <div class="toolbar mgmt" id="plan-chips" style="margin-top:0.5rem"></div>
    <div class="toolbar mgmt" id="pin-key-bar" style="margin-top:0.5rem">
      <label class="muted" for="management-key">Management key</label>
      <input id="management-key" type="password" autocomplete="off" spellcheck="false" placeholder="needed to pin or probe">
    </div>
    <p class="muted mgmt hidden" id="pin-key-note">Using the management center login for Pin and Probe.</p>
    <div id="combined-accounts" style="margin-top:0.75rem"></div>
  </section>

  <section class="card hidden" id="workbuddy-global">
    <div class="wb-head">
      <div>
        <h2>WorkBuddy Global <span class="pill expiry">expiry-first</span></h2>
        <p class="muted">Single-provider picks, ranked by applied fill-first / usage queue of remaining <strong>Free Plan Subscription</strong> or <strong>Check-in Bonus Credits</strong>. Remaining shows those two plus <strong>Bonus Pack</strong> (display only).</p>
        <p class="muted">Remaining is that account's OAuth 资源包明细: SUM of same-name display remain/total when every same-name row is complete.</p>
      </div>
      <div class="pill info">freetier / workbuddyglobal · in-memory snapshot</div>
    </div>
    <div class="grid" id="workbuddy-kpis" style="margin-top:0.75rem"></div>
    <div id="workbuddy-accounts" style="margin-top:0.75rem"></div>
    <div class="wb-footer">
      <span>write_priorities applies 100, 99, 98 to WorkBuddy Global credentials.</span>
      <span>WorkBuddy CN, Codex, and other providers are not written on this path.</span>
    </div>
  </section>

  <details class="card details">
    <summary>Details</summary>
    <section class="mgmt" id="probe-card">
      <h2>Probe controls</h2>
      <p class="muted">Reloading the page and the automatic refresh both read the cached snapshot; neither starts a probe. Probe now uses the management key from the Accounts card. The key stays in this page's memory only.</p>
      <div class="toolbar" style="margin-top:0.6rem">
        <button id="probe-now" type="button">Probe now</button>
        <button id="reload-data" class="secondary" type="button">Refresh display</button>
        <button id="forget-key" class="secondary" type="button">Forget key</button>
      </div>
    </section>
    <section>
      <h2>Plugin state</h2>
      <div class="grid" id="metrics"></div>
      <div class="muted" id="serving-note" style="margin-top:0.6rem"></div>
    </section>
    <section style="margin-top:1rem">
      <h2>Live Voice</h2>
      <details class="docs">
        <summary>How Live Voice scheduling works</summary>
        <p class="muted">Live next pick follows live_auth_ids / live_oauth_ids among host-enabled credentials when that list is set. With no list, the automatic Live order is captured before Text priority writes and saved independently. New credentials are appended; eligibility is checked on every pick. If none are available, Live stays with the host scheduler. Disabled, cooling, and Live usage_limit_reached accounts are skipped. In use is the last Live pick from the last two minutes. Last used stays until a later Live pick; both survive a plugin reload when live_state_file is set. Host listing often omits Codex Live weekly 429s; StatusMessage resets_at is kept when present, and a later POST /v1/realtime/calls 429 in live_access_log is remembered for 1h when Codex omitted resets_at. A listing that still shows the account without usage_limit_reached drops unconfirmed remembers longer than 1h. Host fill-first is CPA account priority (larger = higher); write_priorities sets exhausted weekly text accounts to 0, so those rows can still be Live-eligible while fill-first skips them.</p>
      </details>
      <div class="grid" id="live-metrics"></div>
      <h2 style="margin-top:1rem">Recent Live decisions</h2>
      <p class="muted">Last 32 Live picks, rejects, and skips. Credential labels and skip reasons only.</p>
      <div id="live-decisions" style="margin-top:0.5rem"></div>
    </section>
    <section style="margin-top:1rem">
      <h2>Pins</h2>
      <p class="muted">A pin exists only for a provider and model route this plugin actually routed traffic for.</p>
      <div id="pins"></div>
    </section>
    <section style="margin-top:1rem">
      <h2>Schedule outcome</h2>
      <p class="muted">Antigravity / WorkBuddy keep their own lists when they have quota. Codex usage is the combined list above, not a reprint under every preview model such as gpt-6-luna vs gpt-6.1-sol.</p>
      <div id="account-order"></div>
    </section>
    <section style="margin-top:1rem">
      <h2>Other quota readings</h2>
      <p class="muted">Providers without a schedule-outcome row. Antigravity Claude/GPT/OpenAI windows are omitted.</p>
      <div id="quota"></div>
    </section>
    <section style="margin-top:1rem">
      <h2>Routing previews</h2>
      <p class="muted">What the ranking would pick right now for the configured preview routes and for routes with observed traffic. Previews are cached quota estimates: the host's actual model choice and cooldown state can differ, and a preview is not a served request. These rows start no inference calls.</p>
      <div id="previews"></div>
    </section>
    <section style="margin-top:1rem">
      <h2>Picks served by this plugin</h2>
      <p class="muted">Weekly-soonest scheduler decisions handled by this plugin. Live Voice picks are counted in the Live Voice section. Successful upstream responses can be verified in the host request logs.</p>
      <div id="pick-counts"></div>
    </section>
  </details>
</div>
<script id="bootstrap" type="application/json">__EXPIRING_FIRST_BOOTSTRAP_JSON__</script>
<script>
(function () {
  'use strict';
  var DATA_URL = '/v0/resource/plugins/expiring-first/data';
  var REFRESH_URL = '/v0/management/plugins/expiring-first/refresh';
  var PINS_URL = '/v0/management/plugins/expiring-first/fill-first-pins';
  var POLL_MS = 30000;

  // Same-origin CPAMC stores the key in localStorage. This page reads it and never writes it.
  var SECURE_SALT = 'cli-proxy-api-webui::secure-storage';
  function decodeStoredValue(raw) {
    if (!raw) { return null; }
    var value = raw;
    try {
      var legacy = raw.indexOf('enc::v1::') === 0;
      var current = raw.indexOf('enc::v2::') === 0;
      if (legacy || current) {
        var encoded = atob(raw.slice(9));
        var keySrc = legacy ? (SECURE_SALT + '|' + location.host + '|' + navigator.userAgent) : (SECURE_SALT + '|' + location.host);
        var key = new TextEncoder().encode(keySrc);
        var bytes = Uint8Array.from(encoded, function (ch, i) { return ch.charCodeAt(0) ^ key[i % key.length]; });
        value = new TextDecoder().decode(bytes);
      }
      try { return JSON.parse(value); } catch (errParse) { return value; }
    } catch (errDecode) { return null; }
  }
  function storedManagementKey() {
    try {
      var auth = decodeStoredValue(localStorage.getItem('cli-proxy-auth'));
      var value = (auth && auth.state && auth.state.managementKey) || (auth && auth.managementKey) || decodeStoredValue(localStorage.getItem('managementKey'));
      return typeof value === 'string' ? value.trim() : '';
    } catch (errStored) { return ''; }
  }
  var managementKey = storedManagementKey();
  var lastData = null;
  var pollTimer = null;
  var inFlight = false;
  var lastError = '';
  var embed = document.body.classList.contains('embed') || /(?:^|[?&])embed=1(?:&|$)/.test(location.search);
  if (embed) { document.body.classList.add('embed'); }
  var sortMode = 'text';

  function readBootstrap() {
    try {
      return JSON.parse(document.getElementById('bootstrap').textContent);
    } catch (error) {
      return {};
    }
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) { node.className = className; }
    if (text !== undefined && text !== null) { node.textContent = String(text); }
    return node;
  }

  function table(headers, rows) {
    if (!rows.length) { return el('div', 'empty', 'No data yet.'); }
    var wrap = el('div', 'table-wrap');
    var node = el('table');
    var head = el('thead');
    var headRow = el('tr');
    headers.forEach(function (header) { headRow.appendChild(el('th', null, header)); });
    head.appendChild(headRow);
    node.appendChild(head);
    var body = el('tbody');
    rows.forEach(function (cells) {
      var row = el('tr');
      cells.forEach(function (cell, index) {
        var td = el('td');
        var label = headers[index] || '';
        td.setAttribute('data-label', label);
        if (/^pins$/i.test(label)) { td.className = 'pins'; }
        if (cell instanceof Node) { td.appendChild(cell); } else { td.textContent = cell === undefined || cell === null ? '—' : String(cell); }
        row.appendChild(td);
      });
      body.appendChild(row);
    });
    node.appendChild(body);
    wrap.appendChild(node);
    return wrap;
  }

  function authBaseName(id) {
    if (!id) { return ''; }
    var parts = String(id).split(/[/\\]/);
    return parts[parts.length - 1] || String(id);
  }

  function rolePills(account) {
    var role = el('div');
    if (account.in_use) { role.appendChild(el('span', 'pill ok', 'in use')); }
    else if (account.selected) { role.appendChild(el('span', 'pill info', 'selected')); }
    if (account.next_live) { role.appendChild(el('span', 'pill info', 'next Live')); }
    if (account.first_priority) { role.appendChild(el('span', 'pill ok', 'text #1')); }
    if (account.pinned) { role.appendChild(el('span', 'pill info', 'Pinned')); }
    if (account.scope === 'Text only' || !account.order) { role.appendChild(el('span', 'muted', 'Text only')); }
    if (!role.childNodes.length) { role.appendChild(el('span', 'muted', '—')); }
    return role;
  }

  function accountCard(account, data) {
    var card = el('div', 'account-card');
    card.appendChild(accountNameCell(account));
    var meta = el('div', 'account-card-meta');
    meta.appendChild(el('div', 'muted', 'Live order ' + (account.order ? '#' + account.order : '—')));
    var ff = el('div', 'muted');
    ff.textContent = textFillFirstLabel(account);
    meta.appendChild(ff);
    card.appendChild(meta);
    card.appendChild(rolePills(account));
    var state = el('div');
    var okState = account.host_state === 'eligible' || account.host_state === 'live next' || account.host_state === 'fill-first';
    state.appendChild(el('span', okState ? 'pill ok' : 'pill warn', account.host_state || '—'));
    if (account.warning) { state.appendChild(el('div', 'muted', account.warning)); }
    card.appendChild(state);
    card.appendChild(usageCell(account.weekly_window, '—', true, 'Text weekly'));
    card.appendChild(usageCell(account.five_hour_window, '—', true, 'Text 5-hour'));
    var pins = pinControls(account, data);
    if (pins instanceof Node) { card.appendChild(pins); }
    return card;
  }

  function accountNameCell(account) {
    var cell = el('div', 'file-cell');
    var file = authBaseName(account.auth_id);
    var name = el('div', 'file-name', file || account.label || 'Account');
    if (file) { name.title = file; }
    cell.appendChild(name);
    var plan = account.label || (account.plan_type ? 'Plan ' + account.plan_type : '');
    if (account.scope) { plan = plan ? plan + ' · ' + account.scope : account.scope; }
    if (plan) { cell.appendChild(el('div', 'muted', plan)); }
    return cell;
  }

  function textFillFirstLabel(account) {
    if (account.fill_first_assigned) {
      return (account.fill_first_order ? '#' + account.fill_first_order + ' · ' : '') + 'prio ' + String(account.fill_first);
    }
    return 'Waiting for probe';
  }

  function textSortKey(account) {
    if (account.fill_first_assigned && account.fill_first_order > 0) { return account.fill_first_order; }
    if (account.fill_first_assigned) { return 1000 - (account.fill_first || 0); }
    if (account.order > 0) { return 2000 + account.order; }
    return 3000;
  }

  function sortedAccounts(accounts) {
    var rows = (accounts || []).slice();
    rows.sort(function (a, b) {
      if (sortMode === 'live') {
        var ao = a.order > 0 ? a.order : 9999;
        var bo = b.order > 0 ? b.order : 9999;
        if (ao !== bo) { return ao - bo; }
      }
      var at = textSortKey(a), bt = textSortKey(b);
      if (at !== bt) { return at - bt; }
      return (a.order || 0) - (b.order || 0);
    });
    return rows;
  }

  function remainingBar(percent) {
    var wrap = el('div', 'bar');
    var fill = el('span');
    var clamped = Math.max(0, Math.min(100, percent));
    fill.style.width = clamped + '%';
    if (clamped <= 0) { fill.className = 'bad'; } else if (clamped <= 25) { fill.className = 'warn'; }
    wrap.appendChild(fill);
    return wrap;
  }

  // Never round a positive usage down to zero (or remaining up to full).
  function formatQuotaPercent(value) {
    if (value > 0 && value < 0.01) { return '<0.01'; }
    if (value > 99.99 && value < 100) { return '>99.99'; }
    return String(Number(value.toFixed(2)));
  }

  function usageCell(window, fallback, withReset) {
    if (!window || (window.remaining_percent == null && window.used_percent == null)) {
      var empty = el('div', 'muted');
      empty.textContent = fallback || 'Waiting for probe';
      return empty;
    }
    var left = window.remaining_percent;
    if (left == null) { left = 100 - window.used_percent; }
    left = Math.max(0, Math.min(100, left));
    var box = el('div', 'usage');
    if (arguments.length > 3 && arguments[3]) { box.appendChild(el('div', 'muted', arguments[3])); }
    var reset = withReset ? resetText(window) : '';
    var line = formatQuotaPercent(100 - left) + '% used / ' + formatQuotaPercent(left) + '% left';
    if (reset && reset !== '—') { line += ' · ' + reset; }
    box.appendChild(el('code', null, line));
    box.appendChild(remainingBar(left));
    return box;
  }

  function liveSkipText(skips) {
    if (!skips || !skips.length) { return 'none'; }
    return skips.map(function (skip) {
      return accountLabel(skip.auth_id) + ': ' + (skip.reason || 'skipped');
    }).join(' · ');
  }

  function accountLabel(authId) {
    var data = lastData || {};
    var rows = data.combined_accounts || [];
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].auth_id === authId) { return rows[i].label || authId; }
    }
    return authId || 'account';
  }

  function livePoolLabel(data, live) {
    data = data || {};
    live = live || data.live || {};
    var enabled = live.enabled || data.live_enabled;
    if (!enabled) { return 'not configured'; }
    var size = live.pool_size != null ? live.pool_size : data.live_pool_size;
    var strategy = live.strategy || data.live_strategy || 'fill-first';
    var source = live.source === 'available' ? (live.fallback_order_ready ? ', independent order' : ', baseline pending') : '';
    return String(size || 0) + ' (' + strategy + source + ')';
  }

  function metric(label, value, note) {
    var node = el('div', 'metric');
    node.appendChild(el('div', 'label', label));
    node.appendChild(el('div', 'value', value));
    if (note) { node.appendChild(el('div', 'muted', note)); }
    return node;
  }

  function resetText(window) {
    if (!window.resets_at) { return 'window not started'; }
    return window.reset_in ? window.reset_in : window.resets_at;
  }

  function replace(node, children) {
    node.textContent = '';
    children.forEach(function (child) { node.appendChild(child); });
  }

  function setBanner(kind, message) {
    var banner = document.getElementById('banner');
    if (!message) { banner.className = 'banner hidden'; banner.textContent = ''; return; }
    banner.className = 'banner ' + kind;
    banner.textContent = message;
  }

  function currentPins(data) {
    return (data.fill_first_pins || []).map(function (pin) {
      return { kind: pin.kind, id: pin.id };
    });
  }

  function pinButton(label, kind, onClick) {
    var button = el('button', kind === 'primary' ? 'small' : 'secondary small', label);
    button.type = 'button';
    button.addEventListener('click', onClick);
    return button;
  }

  function readManagementKey() {
    var field = document.getElementById('management-key');
    if (field && field.value) { managementKey = field.value; }
    if (!managementKey) { managementKey = storedManagementKey(); }
    return managementKey;
  }

  function applyStoredManagementKey() {
    if (!storedManagementKey()) { return; }
    managementKey = storedManagementKey();
    var bar = document.getElementById('pin-key-bar');
    var note = document.getElementById('pin-key-note');
    if (bar) { bar.classList.add('hidden'); }
    if (note) { note.classList.remove('hidden'); }
  }

  function savePins(pins, note) {
    if (inFlight) { return; }
    if (!readManagementKey()) {
      var field = document.getElementById('management-key');
      if (field) { field.focus(); }
      setBanner('error', 'Enter the host management key next to the pin buttons. The key stays in this page only.');
      return;
    }
    inFlight = true;
    fetch(PINS_URL, {
      method: 'POST',
      headers: { 'Accept': 'application/json', 'Authorization': 'Bearer ' + managementKey, 'Content-Type': 'application/json' },
      body: JSON.stringify({ fill_first_pins: pins })
    })
      .then(function (response) {
        if (response.status === 401 || response.status === 403) {
          managementKey = '';
          document.getElementById('management-key').value = '';
          throw new Error('the management key was rejected; it has been cleared');
        }
        if (!response.ok) { throw new Error('pin save failed: HTTP ' + response.status); }
        return response.json();
      })
      .then(function (data) {
        setBanner('ok', note || 'Fill-first pins saved. Integers apply on the next probe.');
        render(data);
      })
      .catch(function (error) {
        setBanner('error', error && error.message ? error.message : 'pin save failed');
      })
      .then(function () { inFlight = false; });
  }

  function pinControls(account, data) {
    if (embed) { return ''; }
    var box = el('div', 'row-actions');
    var pins = currentPins(data);
    if (account.pinned) {
      box.appendChild(pinButton('Unpin', 'secondary', function () {
        savePins(unpinAccount(pins, account, data.combined_accounts || []), 'Unpinned ' + account.label + '.');
      }));
      box.appendChild(pinButton('Up', 'secondary', function () {
        savePins(movePinned(pins, account, data.combined_accounts || [], -1), 'Reordered fill-first pins.');
      }));
      box.appendChild(pinButton('Down', 'secondary', function () {
        savePins(movePinned(pins, account, data.combined_accounts || [], 1), 'Reordered fill-first pins.');
      }));
    } else {
      box.appendChild(pinButton('Pin', 'primary', function () {
        pins.push({ kind: 'auth', id: account.auth_id });
        savePins(pins, 'Pinned ' + account.label + '.');
      }));
    }
    return box;
  }

  function unpinAccount(pins, account, rows) {
    var next = [];
    pins.forEach(function (pin) {
      if (pin.kind === 'auth' && pin.id === account.auth_id) { return; }
      if (pin.kind === 'plan') {
        var matches = (rows || []).filter(function (row) {
          return row.plan_type === pin.id || (row.auth_id || '').toLowerCase().indexOf(pin.id) >= 0;
        });
        if (matches.length === 1 && matches[0].auth_id === account.auth_id) { return; }
        if (matches.some(function (row) { return row.auth_id === account.auth_id; })) {
          matches.forEach(function (row) {
            if (row.auth_id !== account.auth_id) { next.push({ kind: 'auth', id: row.auth_id }); }
          });
          return;
        }
      }
      next.push(pin);
    });
    return next;
  }

  function movePinned(pins, account, rows, delta) {
    var ordered = (rows || []).filter(function (row) { return row.pinned; }).map(function (row) { return row.auth_id; });
    var index = ordered.indexOf(account.auth_id);
    var swap = index + delta;
    if (index < 0 || swap < 0 || swap >= ordered.length) { return pins; }
    var tmp = ordered[index];
    ordered[index] = ordered[swap];
    ordered[swap] = tmp;
    return ordered.map(function (id) { return { kind: 'auth', id: id }; });
  }

  function render(data) {
    data = data || {};
    lastData = data;

    var generated = data.generated_at ? new Date(data.generated_at).toLocaleString() : '';
    document.getElementById('generated').textContent = generated ? 'Updated ' + generated : '';
    var probeStatus = document.getElementById('probe-status');
    if (probeStatus) {
      if (data.last_probe_at) {
        probeStatus.textContent = 'Quota from last probe ' + new Date(data.last_probe_at).toLocaleString() + '. Browser refresh reloads this snapshot only. Probe now runs a cycle (' + (data.probe_interval || '5m') + ').';
      } else {
        probeStatus.textContent = 'Waiting for the first probe (' + (data.probe_interval || '5m') + '). Browser refresh does not probe.';
      }
    }
    var sortBar = document.getElementById('sort-bar');
    if (sortBar) {
      sortBar.textContent = '';
      [['text', 'Sort: text fill-first'], ['live', 'Sort: Live order']].forEach(function (item) {
        var button = el('button', item[0] === sortMode ? '' : 'secondary', item[1]);
        button.type = 'button';
        button.addEventListener('click', function () {
          sortMode = item[0];
          render(lastData);
        });
        sortBar.appendChild(button);
      });
    }

    var live = data.live || {};
    replace(document.getElementById('header-chips'), [
      metric('Last used Live', data.selected_label || 'none'),
      metric('Text fill-first #1', data.first_priority_label || 'none', !live.fallback_order_ready ? 'Priority writes held until Live order is durable; rank is a preview.' : data.first_priority_warning),
      metric('Next Live', data.next_live_label || (live.enabled ? 'none eligible' : '—')),
      metric('Idle / In use', data.idle === false ? 'In use' : 'Idle'),
      metric('Fail closed', data.fail_closed ? 'yes' : (live.source === 'allowlist' ? 'no' : '—'))
    ]);

    var planBox = document.getElementById('plan-chips');
    planBox.textContent = '';
    if (!embed) {
      var plans = { team: 'Team', plus: 'Plus', free: 'Free', pro: 'Pro' };
      (data.combined_accounts || []).forEach(function (account) {
        var plan = (account.plan_type || '').toLowerCase();
        if (plan && !plans[plan]) { plans[plan] = plan.charAt(0).toUpperCase() + plan.slice(1); }
      });
      Object.keys(plans).forEach(function (plan) {
        var button = el('button', 'secondary', 'Pin ' + plans[plan]);
        button.type = 'button';
        button.addEventListener('click', function () {
          var pins = currentPins(data);
          var has = pins.some(function (pin) { return pin.kind === 'plan' && pin.id === plan; });
          if (has) {
            pins = pins.filter(function (pin) { return !(pin.kind === 'plan' && pin.id === plan); });
          } else {
            pins.push({ kind: 'plan', id: plan });
          }
          savePins(pins, has ? 'Removed ' + plans[plan] + ' plan pin.' : 'Pinned ' + plans[plan] + ' plan.');
        });
        planBox.appendChild(button);
      });
    }

    var accounts = sortedAccounts(data.combined_accounts || []);
    var combinedRows = accounts.map(function (account) {
      var role = rolePills(account);
      var state = el('div');
      var okState = account.host_state === 'eligible' || account.host_state === 'live next' || account.host_state === 'fill-first';
      state.appendChild(el('span', okState ? 'pill ok' : 'pill warn', account.host_state || '—'));
      if (account.warning) { state.appendChild(el('div', 'muted', account.warning)); }
      var liveCell = account.order ? '#' + account.order : '—';
      var ff = el('div', 'ff-cell');
      if (account.fill_first_assigned) {
        if (account.fill_first_order) { ff.appendChild(el('div', null, '#' + account.fill_first_order)); }
        ff.appendChild(el('div', 'muted', 'prio ' + String(account.fill_first)));
      } else {
        ff.appendChild(el('span', 'muted', 'Waiting for probe'));
      }
      return [
        ff,
        liveCell,
        accountNameCell(account),
        role,
        state,
        usageCell(account.weekly_window, 'Waiting for probe', true, 'Text weekly'),
        usageCell(account.five_hour_window, 'Waiting for probe', true, 'Text 5-hour'),
        pinControls(account, data)
      ];
    });
    var cards = el('div', 'account-cards');
    accounts.forEach(function (account) {
      cards.appendChild(accountCard(account, data));
    });
    replace(document.getElementById('combined-accounts'), combinedRows.length
      ? [table(['Text fill-first #', 'Live order', 'Account', 'Role', 'Host state', 'Weekly', 'Five-hour', 'Pins'], combinedRows), cards]
      : [el('div', 'empty', 'No Codex accounts on this host. Quota from other providers stays in Details.')]);

    renderWorkBuddy(data);

    var readings = data.readings || 0;
    var outcomes = data.probe_outcomes || 0;
    replace(document.getElementById('metrics'), [
      metric('Plugin', data.registered ? 'registered' : 'not registered'),
      metric('Providers', (data.providers && data.providers.length) ? data.providers.join(', ') : 'all'),
      metric('Version', data.version || 'dev'),
      metric('Probe interval', data.probe_interval || '—'),
      metric('Last probe', data.last_probe_at ? new Date(data.last_probe_at).toLocaleString() : 'not yet'),
      metric('Live pool', livePoolLabel(data, live)),
      metric('Pins', (data.pins || []).length),
      metric('Readings / probe outcomes', readings + ' / ' + outcomes),
      metric('Accounts probed OK', (data.accounts_succeeded || 0) + ' of ' + outcomes),
      metric('Accounts failed', data.accounts_failed || 0),
      metric('Picks handled', data.picks_handled || 0)
    ]);

    replace(document.getElementById('live-metrics'), [
      metric('Pool', livePoolLabel(data, live)),
      metric('Fail closed', live.source === 'allowlist' ? (live.fail_closed ? 'yes' : 'no') : '—'),
      metric('In use', accountLabel(live.in_use_auth_id) === (live.in_use_auth_id || 'account') ? (live.in_use_auth_id || 'idle') : accountLabel(live.in_use_auth_id)),
      metric('Last used', live.last_auth_id ? accountLabel(live.last_auth_id) : 'none yet'),
      metric('Last used at', live.last_picked_at ? new Date(live.last_picked_at).toLocaleString() : '—'),
      metric('Next Live pick', live.next_auth_id ? accountLabel(live.next_auth_id) : (live.enabled ? 'none eligible' : '—')),
      metric('Host fill-first', live.fill_first_auth_id ? accountLabel(live.fill_first_auth_id) : (live.enabled ? 'none eligible' : '—')),
      metric('Picks / rejects', (live.picks || 0) + ' / ' + (live.rejects || 0)),
      metric('Last skips', liveSkipText(live.skips))
    ]);
    var decisionRows = (live.decisions || []).map(function (decision) {
      return [
        decision.id,
        decision.at ? new Date(decision.at).toLocaleString() : '—',
        decision.outcome || '—',
        decision.auth_id ? accountLabel(decision.auth_id) : '—',
        (decision.ready || 0) + ' / ' + (decision.matching || 0),
        liveSkipText(decision.skips) === 'none' ? (decision.reason || '—') : liveSkipText(decision.skips)
      ];
    });
    replace(document.getElementById('live-decisions'), [
      !live.enabled
        ? el('div', 'empty', '')
        : decisionRows.length
          ? table(['ID', 'Time', 'Outcome', 'Account', 'Ready / matching', 'Skips / reason'], decisionRows)
          : el('div', 'empty', 'No Live decisions yet. They appear after the next Live pick.')
    ]);

    document.getElementById('serving-note').textContent = (data.picks_handled || 0) > 0
      ? 'This plugin has answered ' + data.picks_handled + ' picks (decided by weekly-soonest ranking: ' + (data.picks_ranked || 0) + '). Counters only count picks this plugin handled; the host may route other traffic elsewhere.'
      : 'No picks observed yet. Registration only means the plugin loaded and registered its routes; it is not proof that the host routed traffic here.';

    var pinRows = (data.pins || []).map(function (pin) {
      return [
        pin.provider, pin.model, accountLabel(pin.auth_id),
        new Date(pin.pinned_at).toLocaleString(),
        new Date(pin.last_picked_at).toLocaleString(),
        pin.missing_since ? new Date(pin.missing_since).toLocaleString() : 'present'
      ];
    });
    replace(document.getElementById('pins'), [table(['Provider', 'Model', 'Account', 'Pinned at', 'Last picked', 'Availability'], pinRows)]);

    var orderSections = [];
    (data.previews || []).forEach(function (route) {
      if (route.provider === 'codex') { return; }
      var section = el('div');
      section.appendChild(el('h3', 'muted', route.provider + ' / ' + route.model));
      var rows = (route.accounts || []).map(function (account) {
        var result = account.order ? ('#' + account.order) : 'Excluded';
        if (account.next_pick) { result += ' · next pick'; }
        if (account.last_selected) { result += ' · last selected'; }
        return [result, credentialLabel(account.auth), account.account_priority, usageCell(account.weekly_window, account.weekly, true), usageCell(account.five_hour_window, account.five_hour, true), account.reason];
      });
      section.appendChild(table(['Order / outcome', 'Account', 'Account priority', 'Weekly', 'Five-hour', 'Reason'], rows));
      orderSections.push(section);
    });
    replace(document.getElementById('account-order'), orderSections.length ? orderSections : [el('div', 'empty', 'Configure preview_models or send a request to see the account order.')]);

    var rankedAuth = {};
    (data.combined_accounts || []).forEach(function (account) { rankedAuth[account.auth_id] = true; });
    (data.previews || []).forEach(function (route) {
      (route.accounts || []).forEach(function (account) { rankedAuth[account.auth] = true; });
    });
    var quotaRows = [];
    (data.quota || []).forEach(function (account) {
      if (rankedAuth[account.auth] || rankedAuth[account.auth_id]) { return; }
      var label = el('div');
      label.appendChild(el('code', null, credentialLabel(account.auth || account.auth_id)));
      if (account.group) { label.appendChild(el('div', 'muted', 'group ' + account.group)); }
      if (account.provider) { label.appendChild(el('div', 'muted', account.provider)); }
      if (account.error) {
        label.appendChild(el('span', 'pill bad', 'probe failed'));
        label.appendChild(el('div', 'muted', account.error));
        if (account.retained) { label.appendChild(el('div', 'muted', 'Last valid evidence retained with its original age.')); }
      }
      if (!account.windows || !account.windows.length) {
        quotaRows.push([label, '—', el('span', 'pill warn', 'no readings'), el('span', 'pill warn', 'unknown'), account.probe_age || '—']);
        return;
      }
      account.windows.forEach(function (window, index) {
        var usage = usageCell(window);
        var state = account.stale ? el('span', 'pill warn', 'stale / ignored') : el('span', window.exhausted ? 'pill bad' : 'pill ok', window.exhausted ? 'exhausted' : 'available');
        quotaRows.push([
          index === 0 ? label : '',
          window.name + ' (' + Math.round(window.window_minutes) + 'm)',
          usage,
          state,
          resetText(window) + (window.models && window.models.length ? ' · models: ' + window.models.join(', ') : '')
        ]);
      });
      quotaRows[quotaRows.length - 1][4] = quotaRows[quotaRows.length - 1][4] + ' · reading ' + (account.probe_age || '—');
    });
    replace(document.getElementById('quota'), [table(['Account', 'Window', 'Usage', 'State', 'Reset / models'], quotaRows)]);

    var previewRows = (data.previews || []).map(function (preview) {
      var source = preview.observed_traffic ? el('span', 'pill info', 'observed traffic') : el('span', 'pill info', 'configured route');
      var decided = preview.ranked
        ? el('span', 'pill ok', 'quota ranking preview')
        : el('span', 'pill warn', 'delegated / no usable quota');
      return [preview.provider, preview.model, preview.auth ? credentialLabel(preview.auth) : '—', source, decided];
    });
    replace(document.getElementById('previews'), [table(['Provider', 'Model', 'Previewed pick', 'Route source', 'Preview basis'], previewRows)]);

    var countRows = (data.pick_counts || []).map(function (count) {
      return [count.provider, count.handled, count.ranked];
    });
    replace(document.getElementById('pick-counts'), [
      countRows.length ? table(['Provider', 'Picks handled', 'Decided by weekly-soonest'], countRows) : el('div', 'empty', 'No picks observed yet.')
    ]);
  }

  function credentialLabel(authId) {
    return accountLabel(authId);
  }

  var workBuddyBarNames = ['Free Plan Subscription', 'Check-in Bonus Credits', 'Bonus Pack'];

  function workBuddyPackageShort(name) {
    switch (String(name || '').toLowerCase().replace(/^\s+|\s+$/g, '')) {
      case 'free plan subscription': return 'Free Plan';
      case 'check-in bonus credits': return 'Check-in Bonus';
      case 'bonus pack': return 'Bonus Pack';
      default: return String(name || '').replace(/^\s+|\s+$/g, '') || '—';
    }
  }

  function formatCapacityAmount(value) {
    var n = Number(value);
    if (!isFinite(n)) { return '0'; }
    if (Math.abs(n - Math.round(n)) < 1e-9) { return String(Math.round(n)); }
    return String(Number(n.toFixed(2)));
  }

  function workBuddyRemainingCell(account) {
    var box = el('div', 'usage wb-remain-stack');
    var byName = {};
    (account.packages || []).forEach(function (pkg) {
      var key = String(pkg && pkg.name ? pkg.name : '').toLowerCase().replace(/^\s+|\s+$/g, '');
      if (!key) { return; }
      var remain = Number(pkg.remain);
      var total = Number(pkg.total);
      if (!isFinite(remain)) { remain = 0; }
      if (!isFinite(total)) { total = 0; }
      var prev = byName[key];
      if (!prev) {
        byName[key] = pkg;
        return;
      }
      prev.remain = Number(prev.remain) + remain;
      prev.total = Number(prev.total) + total;
      if (pkg.present === true) { prev.present = true; }
      prev.remaining_percent = null;
    });
    workBuddyBarNames.forEach(function (name) {
      var pkg = byName[name.toLowerCase()] || {};
      var displayOnly = pkg.display_only === true || name.toLowerCase() === 'bonus pack';
      var present = pkg.present === true;
      if (pkg.present == null && Number(pkg.total) > 0) { present = true; }
      var remain = Number(pkg.remain);
      var total = Number(pkg.total);
      var left = pkg.remaining_percent;
      if (left == null && present && total > 0) { left = remain / total * 100; }
      if (left == null) { left = 0; }
      left = Math.max(0, Math.min(100, Number(left) || 0));
      var rowClass = 'wb-remain';
      if (!present) { rowClass += ' missing'; }
      else if (displayOnly) { rowClass += ' display-only'; }
      var row = el('div', rowClass);
      var label = el('div', 'wb-remain-label');
      var nameBox = el('span', 'wb-remain-name');
      nameBox.appendChild(el('span', null, workBuddyPackageShort(name)));
      if (displayOnly) { nameBox.appendChild(el('span', 'pill info', 'display only')); }
      label.appendChild(nameBox);
      var value = el('code', 'wb-remain-value');
      if (!present) {
        value.textContent = 'Not supplied';
      } else {
        value.textContent = formatCapacityAmount(remain) + ' / ' + formatCapacityAmount(total) + ' · ' + formatQuotaPercent(left) + '% left';
      }
      label.appendChild(value);
      row.appendChild(label);
      var wrap = el('div', 'bar');
      var fill = el('span');
      if (!present) {
        fill.style.width = '0%';
        fill.className = 'muted';
      } else {
        fill.style.width = left + '%';
        if (!displayOnly && left > 0 && left <= 15) { fill.className = 'warn'; }
      }
      wrap.appendChild(fill);
      row.appendChild(wrap);
      box.appendChild(row);
    });
    return box;
  }

  function workBuddyRowClass(account) {
    if (account.next_pick) { return 'wb-next'; }
    var state = workBuddyStateName(account);
    if (state === 'stale') { return 'wb-stale'; }
    if (state === 'error') { return 'wb-error'; }
    if (!account.eligible) { return 'wb-exhausted'; }
    return '';
  }

  function workBuddyStateName(account) {
    if (account.state) { return String(account.state); }
    if (account.stale) { return 'stale'; }
    if (account.fetch_error) { return 'error'; }
    return account.eligible ? 'eligible' : 'exhausted';
  }

  function workBuddyReason(account) {
    return account.stale_reason || account.fetch_error || '';
  }

  function workBuddyStatePill(account) {
    var state = workBuddyStateName(account);
    if (state === 'stale') { return el('span', 'pill warn', 'stale'); }
    if (state === 'error') { return el('span', 'pill bad', 'error'); }
    return el('span', account.eligible ? 'pill ok' : 'pill exhausted', state);
  }

  function workBuddyStateCell(account) {
    var box = el('div');
    var pill = workBuddyStatePill(account);
    var reason = workBuddyReason(account);
    if (reason) { pill.title = reason; }
    box.appendChild(pill);
    if (reason) { box.appendChild(el('div', 'muted', reason)); }
    return box;
  }

  function workBuddyAccountCard(account) {
    var card = el('div', 'account-card' + (workBuddyRowClass(account) ? ' ' + workBuddyRowClass(account) : ''));
    var meta = el('div', 'account-card-meta');
    var order = el('div', 'ff-cell');
    if (account.fill_first_assigned) {
      if (account.fill_first_order) { order.appendChild(el('div', null, '#' + account.fill_first_order)); }
      order.appendChild(el('div', 'muted', 'prio ' + String(account.fill_first)));
    }
    if (account.next_pick) { order.appendChild(el('span', 'pill next', 'next')); }
    meta.appendChild(order);
    meta.appendChild(workBuddyStateCell(account));
    card.appendChild(meta);
    card.appendChild(workBuddyAccountCell(account));
    card.appendChild(el('div', 'muted', account.package || '—'));
    card.appendChild(workBuddyRemainingCell(account));
    card.appendChild(el('div', account.eligible ? 'expires' : 'muted', account.expires_in || '—'));
    return card;
  }

  function workBuddyAccountCell(account) {
    var cell = el('div', 'file-cell');
    var name = el('div', 'file-name', account.label || redactAuthDisplay(account.auth_id) || 'Account');
    if (account.auth_id) { name.title = authBaseName(account.auth_id); }
    cell.appendChild(name);
    return cell;
  }

  function redactAuthDisplay(id) {
    var file = authBaseName(id);
    if (!file) { return ''; }
    var dot = file.lastIndexOf('.');
    var stem = dot > 0 ? file.slice(0, dot) : file;
    var ext = dot > 0 ? file.slice(dot) : '';
    if (stem.length <= 12) { return file; }
    var keep = stem.length < 20 ? Math.max(8, stem.length - 4) : 20;
    return stem.slice(0, keep) + '••••' + ext;
  }

  function renderWorkBuddy(data) {
    var card = document.getElementById('workbuddy-global');
    if (!card) { return; }
    var wb = data.workbuddy_global || {};
    if (!wb.enabled) {
      card.classList.add('hidden');
      return;
    }
    card.classList.remove('hidden');
    var next = wb.next_pick || {};
    var nextValue = 'none';
    var nextNote = 'applied fill-first / usage queue';
    if (next.short_label || next.label) {
      nextValue = (next.short_label || next.label) + (next.expires_in ? ' · ' + next.expires_in : '');
    }
    var setting = el('div', 'metric');
    setting.appendChild(el('div', 'label', 'Setting'));
    var settingValue = el('div', 'value');
    var dot = el('span', 'dot');
    settingValue.appendChild(dot);
    settingValue.appendChild(document.createTextNode('On'));
    setting.appendChild(settingValue);
    setting.appendChild(el('div', 'muted', wb.write_priorities ? 'fill-first integers' : 'display fill-first; writes off'));
    var nextMetric = metric('Next pick', nextValue, nextNote);
    nextMetric.className = 'metric highlight';
    var eligibleNoteParts = [];
    if (wb.exhausted) { eligibleNoteParts.push(wb.exhausted + ' exhausted'); }
    if (wb.stale) { eligibleNoteParts.push(wb.stale + ' stale'); }
    if (wb.errors) { eligibleNoteParts.push(wb.errors + (wb.errors === 1 ? ' error' : ' errors')); }
    var eligibleNote = eligibleNoteParts.length ? eligibleNoteParts.join(' · ') : 'listed auths';
    replace(document.getElementById('workbuddy-kpis'), [
      nextMetric,
      metric('Eligible', (wb.eligible || 0) + ' of ' + (wb.observed || 0), eligibleNote),
      metric('Package name', wb.package_name || '—', wb.package_full || ''),
      setting
    ]);
    var rows = (wb.accounts || []).map(function (account) {
      var order = el('div', 'ff-cell');
      if (account.fill_first_assigned) {
        if (account.fill_first_order) { order.appendChild(el('div', null, '#' + account.fill_first_order)); }
        order.appendChild(el('div', 'muted', 'prio ' + String(account.fill_first)));
      }
      if (account.next_pick) {
        order.appendChild(el('span', 'pill next', 'next'));
      }
      var expires = el('div', account.eligible ? 'expires' : 'muted', account.expires_in || '—');
      return [
        order,
        workBuddyAccountCell(account),
        account.package || '—',
        workBuddyRemainingCell(account),
        expires,
        workBuddyStateCell(account)
      ];
    });
    var wrap = rows.length
      ? table(['Text fill-first #', 'Account', 'Package', 'Remaining', 'Expires', 'State'], rows)
      : el('div', 'empty', 'Waiting for a WorkBuddy Global snapshot.');
    if (rows.length) {
      var tableNode = wrap.querySelector('tbody');
      if (tableNode) {
        Array.prototype.forEach.call(tableNode.rows, function (tr, index) {
          var account = (wb.accounts || [])[index];
          if (!account) { return; }
          tr.className = workBuddyRowClass(account);
        });
      }
    }
    var cards = el('div', 'account-cards');
    (wb.accounts || []).forEach(function (account) {
      cards.appendChild(workBuddyAccountCard(account));
    });
    replace(document.getElementById('workbuddy-accounts'), rows.length ? [wrap, cards] : [wrap]);
  }

  // fetchData loads the cached snapshot. It never sends the management key, so it is safe on the
  // public resource route and cannot leak the key into a request the host logs.
  function fetchData(options) {
    if (inFlight) { return; }
    inFlight = true;
    fetch(DATA_URL, { method: 'GET', headers: { 'Accept': 'application/json' }, cache: 'no-store' })
      .then(function (response) {
        if (!response.ok) { throw new Error('snapshot request failed: HTTP ' + response.status); }
        return response.json();
      })
      .then(function (data) {
        lastError = '';
        setBanner('ok', options && options.note ? options.note : '');
        render(data);
      })
      .catch(function (error) {
        lastError = error && error.message ? error.message : 'snapshot request failed';
        setBanner('error', 'Could not reload the snapshot: ' + lastError + '. Showing the last data received' +
          (lastData && lastData.generated_at ? ' at ' + new Date(lastData.generated_at).toLocaleString() : '') + '.');
      })
      .then(function () { inFlight = false; });
  }

  function probeNow() {
    if (inFlight) { return; }
    if (!readManagementKey()) {
      var field = document.getElementById('management-key');
      if (field) { field.focus(); }
      setBanner('error', 'Enter the host management key next to the pin buttons. The key stays in this page only.');
      return;
    }
    inFlight = true;
    var button = document.getElementById('probe-now');
    button.disabled = true;
    fetch(REFRESH_URL, {
      method: 'POST',
      headers: { 'Accept': 'application/json', 'Authorization': 'Bearer ' + managementKey }
    })
      .then(function (response) {
        if (response.status === 401 || response.status === 403) {
          managementKey = '';
          document.getElementById('management-key').value = '';
          throw new Error('the management key was rejected; it has been cleared');
        }
        if (!response.ok) { throw new Error('probe request failed: HTTP ' + response.status); }
        return response.json();
      })
      .then(function (data) {
        setBanner('ok', 'Probe finished.');
        render(data);
      })
      .catch(function (error) {
        setBanner('error', error && error.message ? error.message : 'probe request failed');
      })
      .then(function () {
        inFlight = false;
        button.disabled = false;
      });
  }

  document.getElementById('management-key').addEventListener('input', function (event) {
    managementKey = event.target.value;
  });
  document.getElementById('management-key').addEventListener('change', function (event) {
    managementKey = event.target.value;
  });
  document.getElementById('probe-now').addEventListener('click', probeNow);
  document.getElementById('reload-data').addEventListener('click', function () { fetchData(); });
  document.getElementById('forget-key').addEventListener('click', function () {
    managementKey = '';
    document.getElementById('management-key').value = '';
    setBanner('ok', 'Management key cleared from memory.');
  });

  applyStoredManagementKey();
  render(readBootstrap());

  function schedulePoll() {
    if (pollTimer !== null) { clearInterval(pollTimer); }
    pollTimer = setInterval(function () {
      if (document.visibilityState === 'visible') { fetchData(); }
    }, POLL_MS);
  }
  schedulePoll();
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'visible') { fetchData(); }
  });
})();
</script>
</body>
</html>
`
