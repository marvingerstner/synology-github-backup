/* GitHub Backup - single-page interface.
   No build step and no external dependencies: the file is embedded in the Go
   binary and served straight from it. */
'use strict';

const state = {
  lang: 'de',
  strings: {},
  csrf: '',
  config: null,
  repos: [],
  selected: new Set(),
  pollTimer: null,
};

/* --- translation ---------------------------------------------------- */

function t(key, params) {
  let text = state.strings[key];
  if (text === undefined) return key;
  if (params) {
    for (const [name, value] of Object.entries(params)) {
      text = text.replaceAll('{' + name + '}', value);
    }
  }
  return text;
}

// Maps each available language to the locale used to format its dates.
const LOCALES = { de: 'de-DE', en: 'en-GB', fr: 'fr-FR' };

// The first screen has no stored choice yet, so it follows the browser.
function browserLanguage() {
  return navigator.languages
    .map((tag) => tag.split('-')[0].toLowerCase())
    .find((lang) => Object.hasOwn(LOCALES, lang)) ?? 'en';
}

async function loadLanguage(lang) {
  const res = await fetch(`i18n/${lang}.json`, { cache: 'no-cache' });
  if (!res.ok) throw new Error(`cannot load language ${lang}`);
  state.strings = await res.json();
  state.lang = lang;
  document.documentElement.lang = lang;
  applyTranslations();
}

function applyTranslations() {
  for (const el of document.querySelectorAll('[data-i18n]')) {
    el.textContent = t(el.dataset.i18n);
  }
  for (const el of document.querySelectorAll('[data-i18n-placeholder]')) {
    el.placeholder = t(el.dataset.i18nPlaceholder);
  }
  document.title = t('app.title');
}

/* --- API ------------------------------------------------------------ */

class ApiError extends Error {
  constructor(message, status, code) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

// Backend messages are English. Where the backend supplied a code, show the
// translated sentence instead; otherwise fall back to the raw detail, which is
// still more useful than nothing.
function describeError(code, fallback) {
  if (code) {
    const translated = t('error.' + code);
    if (translated !== 'error.' + code) return translated;
  }
  return fallback;
}

async function api(method, path, body) {
  const options = { method, headers: {}, credentials: 'same-origin' };
  if (body !== undefined) {
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(body);
  }
  if (method !== 'GET' && state.csrf) {
    options.headers['X-CSRF-Token'] = state.csrf;
  }

  const res = await fetch(path, options);
  const text = await res.text();
  let payload = null;
  if (text) {
    try { payload = JSON.parse(text); } catch { /* keep payload null */ }
  }

  if (!res.ok) {
    const message = (payload && payload.error) || `HTTP ${res.status}`;
    const code = payload && payload.code;
    if (res.status === 401) showLogin();
    throw new ApiError(describeError(code, message), res.status, code);
  }
  return payload;
}

/* --- small helpers -------------------------------------------------- */

const $ = (id) => document.getElementById(id);

function humanBytes(n) {
  if (!n) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return `${i === 0 ? n : n.toFixed(1)} ${units[i]}`;
}

function formatDateTime(value) {
  if (!value) return '-';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '-';
  return d.toLocaleString(LOCALES[state.lang], {
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit',
  });
}

function formatDuration(seconds) {
  seconds = Math.max(0, Math.round(seconds));
  if (seconds < 60) return `${seconds}s`;
  const m = Math.floor(seconds / 60);
  if (m < 60) return `${m}m ${seconds % 60}s`;
  return `${Math.floor(m / 60)}h ${m % 60}m`;
}

let toastTimer = null;
function toast(message, kind) {
  const box = $('toast');
  $('toast-text').textContent = message;
  box.className = 'toast' + (kind ? ' ' + kind : '');
  box.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { box.hidden = true; }, kind === 'error' ? 9000 : 4000);
}

function setNotice(el, kind, message) {
  el.className = 'notice ' + kind;
  el.textContent = message;
  el.hidden = false;
}

/* --- screens -------------------------------------------------------- */

function showScreen(id) {
  for (const screen of ['boot', 'screen-setup', 'screen-login', 'screen-app']) {
    $(screen).hidden = screen !== id;
  }
}

function showLogin() {
  stopPolling();
  state.csrf = '';
  showScreen('screen-login');
  $('login-password').focus();
}

async function boot() {
  let session;
  try {
    session = await api('GET', 'api/session');
  } catch (err) {
    document.querySelector('#boot p').textContent = err.message;
    return;
  }

  const language = session.setup_required ? browserLanguage() : session.language;
  await loadLanguage(Object.hasOwn(LOCALES, language) ? language : 'en');
  $('setup-language').value = state.lang;
  $('language-switch').value = state.lang;

  if (session.setup_required) {
    showScreen('screen-setup');
    $('setup-password').focus();
  } else if (session.authenticated) {
    state.csrf = session.csrf;
    await enterApp();
  } else {
    showLogin();
  }
}

async function enterApp() {
  showScreen('screen-app');
  await Promise.all([loadConfig(), refreshStatus()]);
  showView(location.hash.slice(1) || 'overview');
  startPolling();
}

/* --- polling -------------------------------------------------------- */

function startPolling() {
  stopPolling();
  state.pollTimer = setInterval(() => {
    // Skip work the user cannot see; the tab may sit open for days.
    if (document.hidden) return;
    refreshStatus().catch(() => { /* transient errors are shown on the next tick */ });
  }, 3000);
}

function stopPolling() {
  if (state.pollTimer) clearInterval(state.pollTimer);
  state.pollTimer = null;
}

/* --- overview ------------------------------------------------------- */

async function refreshStatus() {
  const s = await api('GET', 'api/status');

  $('setup-hint').hidden = s.configured;

  const running = s.progress && s.progress.running;
  $('run-state').textContent = running ? t('overview.running') : t('overview.idle');
  $('btn-run').hidden = running;
  $('btn-cancel').hidden = !running;
  $('progress').hidden = !running;

  if (running) {
    const p = s.progress;
    $('run-detail').textContent = t('overview.progress', {
      done: p.done, total: p.total, current: p.current || '-',
    });
    const pct = p.total > 0 ? Math.round((p.done / p.total) * 100) : 0;
    $('progress-bar').style.width = pct + '%';
  } else {
    $('run-detail').textContent = '';
  }

  $('stat-next').textContent = nextRunLabel(s.next_run);
  $('stat-last').textContent = s.last_run ? formatDateTime(s.last_run.started_at) : t('overview.never');
  $('stat-selected').textContent = s.selected_count;
  $('stat-stored').textContent = `${s.archive_count} · ${humanBytes(s.archive_bytes)}`;
  $('stat-retention').textContent = t('overview.retentionDays', { n: s.retention_days });
  $('stat-method').textContent = s.clone_strategy;

  renderLastResult(s.last_run);
}

// A scheduled slot that has already passed means a catch-up run is pending,
// which reads better than a timestamp in the past.
function nextRunLabel(value) {
  if (!value) return t('overview.disabled');
  const when = new Date(value);
  if (when <= new Date()) return t('overview.dueNow');
  return formatDateTime(value);
}

function summarise(run) {
  if (run.error) {
    return t('overview.resultAborted') + ' - ' + describeError(run.error_code, run.error);
  }
  if (run.failed > 0) {
    return t('overview.resultFailed', { failed: run.failed, total: run.repos ? run.repos.length : 0 });
  }
  const text = t('overview.resultOk', { n: run.succeeded });
  const gone = (run.vanished || []).length;
  return gone ? `${text} · ${t('overview.resultVanished', { n: gone })}` : text;
}

function renderLastResult(run) {
  const card = $('last-result-card');
  if (!run) { card.hidden = true; return; }
  card.hidden = false;

  const seconds = (new Date(run.finished_at) - new Date(run.started_at)) / 1000;
  $('last-result-summary').textContent =
    `${formatDateTime(run.started_at)} · ${summarise(run)} · ` +
    `${t('overview.duration')} ${formatDuration(seconds)} · ` +
    `${t('overview.written')} ${humanBytes(run.total_bytes)} · ` +
    `${t('overview.removed')} ${run.removed}`;

  // A run that aborted before touching a repository has nothing to tabulate;
  // showing a bare header row just looks broken.
  const gone = run.vanished || [];
  const notice = $('last-result-vanished');
  notice.hidden = gone.length === 0;
  if (gone.length) {
    setNotice(notice, 'warn', t('overview.vanished', { names: gone.join(', ') }));
  }

  const repos = run.repos || [];
  $('last-result-table').replaceChildren(...(repos.length ? repoResultRows(repos) : []));
}

function repoResultRows(repos) {
  const head = document.createElement('tr');
  for (const [key, cls] of [['table.repository', ''], ['table.status', ''],
                            ['table.size', 'num'], ['table.refs', 'num'],
                            ['table.duration', 'num']]) {
    const th = document.createElement('th');
    th.textContent = t(key);
    if (cls) th.className = cls;
    head.append(th);
  }

  const rows = [head];
  for (const r of repos) {
    const tr = document.createElement('tr');
    const [label, cls] = r.ok
      ? (r.empty ? [t('status.empty'), 'state-empty'] : [t('status.ok'), 'state-ok'])
      : [t('status.failed'), 'state-fail'];
    tr.append(
      cell(r.full_name),
      cell(label, cls),
      cell(r.ok ? humanBytes(r.bytes) : '-', 'num'),
      cell(r.ok ? `${r.branches} / ${r.tags}` : '-', 'num'),
      cell(formatDuration(r.seconds), 'num'),
    );
    rows.push(tr);

    if (!r.ok && r.error) {
      const errRow = document.createElement('tr');
      errRow.className = 'error-row';
      const td = cell(describeError(r.error_code, r.error));
      td.colSpan = 5;
      errRow.append(td);
      rows.push(errRow);
    } else if (r.ok && r.empty) {
      const noteRow = document.createElement('tr');
      noteRow.className = 'note-row';
      const td = cell(t('status.emptyNote'));
      td.colSpan = 5;
      noteRow.append(td);
      rows.push(noteRow);
    }
  }
  return rows;
}

function cell(text, className) {
  const td = document.createElement('td');
  td.textContent = text;
  if (className) td.className = className;
  return td;
}

/* --- repositories --------------------------------------------------- */

async function loadRepositories() {
  const list = $('repos-list');
  list.textContent = t('common.loading');
  $('repos-missing').hidden = true;

  let data;
  try {
    data = await api('GET', 'api/repositories');
  } catch (err) {
    list.textContent = '';
    setNotice($('repos-missing'), 'error',
      err.code === 'no_token' ? t('repos.needToken') : err.message);
    return;
  }

  state.repos = data.repositories || [];
  state.selected = new Set(state.repos.filter((r) => r.selected).map((r) => r.full_name));
  for (const name of data.missing || []) state.selected.add(name);
  $('cfg-auto-include').checked = Boolean(data.auto_include);

  const adopted = data.auto_added || [];
  if (adopted.length > 0) {
    toast(t('repos.autoAdded', { names: adopted.join(', ') }), 'ok');
  }

  $('repos-account').textContent = t('repos.account', { login: data.account });

  if ((data.missing || []).length > 0) {
    setNotice($('repos-missing'), 'warn', t('repos.missing', { names: data.missing.join(', ') }));
  }
  renderRepositories();
}

function renderRepositories() {
  const query = $('repos-search').value.trim().toLowerCase();
  const list = $('repos-list');
  const visible = state.repos.filter((r) => !query || r.full_name.toLowerCase().includes(query));

  list.replaceChildren();
  if (visible.length === 0) {
    const empty = document.createElement('p');
    empty.className = 'muted';
    empty.style.padding = '12px';
    empty.textContent = t('repos.empty');
    list.append(empty);
  } else {
    for (const repo of visible) list.append(repoRow(repo));
  }

  $('repos-count').textContent = t('repos.count', {
    selected: state.selected.size, total: state.repos.length,
  });
}

function repoRow(repo) {
  const row = document.createElement('label');
  row.className = 'repo';

  const box = document.createElement('input');
  box.type = 'checkbox';
  box.checked = state.selected.has(repo.full_name);
  box.addEventListener('change', () => {
    if (box.checked) state.selected.add(repo.full_name);
    else state.selected.delete(repo.full_name);
    $('repos-count').textContent = t('repos.count', {
      selected: state.selected.size, total: state.repos.length,
    });
  });

  const name = document.createElement('span');
  name.className = 'repo-name';
  name.textContent = repo.full_name;

  const meta = document.createElement('span');
  meta.className = 'repo-meta';
  meta.append(badge(repo.private ? t('repos.private') : t('repos.public'), repo.private ? 'private' : ''));
  if (repo.fork) meta.append(badge(t('repos.fork')));
  if (repo.archived) meta.append(badge(t('repos.archived')));
  meta.append(badge(humanBytes(repo.bytes)));

  row.append(box, name, meta);
  return row;
}

function badge(text, extra) {
  const span = document.createElement('span');
  span.className = 'badge' + (extra ? ' ' + extra : '');
  span.textContent = text;
  return span;
}

async function saveSelection() {
  try {
    await api('PUT', 'api/repositories/selected', { selected: [...state.selected] });
    toast(t('repos.saved'), 'ok');
    refreshStatus();
  } catch (err) {
    toast(err.message, 'error');
  }
}

/* --- settings ------------------------------------------------------- */

async function loadConfig() {
  const cfg = await api('GET', 'api/config');
  state.config = cfg;

  $('cfg-token').value = '';
  $('token-hint').textContent = cfg.token_set ? t('settings.tokenStored') : t('settings.tokenHelp');
  $('cfg-web-url').value = cfg.web_url;
  $('cfg-auto-include').checked = cfg.auto_include;
  $('cfg-directory').value = cfg.directory;
  $('cfg-retention').value = cfg.retention_days;
  $('cfg-schedule-on').checked = cfg.schedule_enabled;
  $('cfg-time').value = cfg.schedule_time;
  $('cfg-timezone').value = cfg.timezone;
  $('cfg-mail-mode').value = cfg.mail_mode;
  $('cfg-mail-language').value = cfg.mail_language || '';
  $('cfg-smtp-host').value = cfg.smtp_host;
  $('cfg-smtp-port').value = cfg.smtp_port;
  $('cfg-smtp-tls').value = cfg.smtp_tls;
  $('cfg-smtp-user').value = cfg.smtp_username;
  $('cfg-smtp-password').value = '';
  $('cfg-smtp-from').value = cfg.smtp_from;
  $('cfg-smtp-to').value = cfg.smtp_to;

  const pwHint = $('smtp-password-hint');
  pwHint.hidden = !cfg.smtp_password_set;
  pwHint.textContent = t('settings.smtpPasswordStored');

  $('language-switch').value = cfg.language;
}

async function saveSettings() {
  const payload = {
    language: $('language-switch').value,
    web_url: $('cfg-web-url').value.trim(),
    directory: $('cfg-directory').value.trim(),
    retention_days: Number($('cfg-retention').value),
    schedule_enabled: $('cfg-schedule-on').checked,
    schedule_time: $('cfg-time').value,
    timezone: $('cfg-timezone').value.trim(),
    mail_mode: $('cfg-mail-mode').value,
    mail_language: $('cfg-mail-language').value,
    smtp_host: $('cfg-smtp-host').value.trim(),
    smtp_port: Number($('cfg-smtp-port').value),
    smtp_tls: $('cfg-smtp-tls').value,
    smtp_username: $('cfg-smtp-user').value.trim(),
    smtp_from: $('cfg-smtp-from').value.trim(),
    smtp_to: $('cfg-smtp-to').value.trim(),
  };

  // Secrets are omitted unless the user typed a new value, so an empty field
  // means "keep what is stored" rather than "delete it".
  const token = $('cfg-token').value;
  if (token) payload.token = token.trim();
  const smtpPassword = $('cfg-smtp-password').value;
  if (smtpPassword) payload.smtp_password = smtpPassword;

  try {
    await api('PUT', 'api/config', payload);
    toast(t('settings.saved'), 'ok');
    await loadConfig();
    await refreshStatus();
  } catch (err) {
    toast(err.message, 'error');
  }
}

async function checkDirectory() {
  const box = $('dir-result');
  box.hidden = true;
  try {
    const res = await api('POST', 'api/config/check-directory',
      { directory: $('cfg-directory').value.trim() });
    if (res.ok) {
      setNotice(box, 'ok', t('settings.dirOk', {
        n: res.archives, size: humanBytes(res.bytes),
      }));
    } else if (res.permission_issue) {
      setNotice(box, 'error', t('settings.dirPermission', { account: res.service_account }));
    } else {
      setNotice(box, 'error', describeError(res.code, res.error));
    }
  } catch (err) {
    setNotice(box, 'error', err.message);
  }
}

async function sendTestMail() {
  const box = $('mail-result');
  box.hidden = true;
  const button = $('btn-test-mail');
  button.disabled = true;
  try {
    const res = await api('POST', 'api/config/test-mail', {});
    if (res.ok) setNotice(box, 'ok', t('settings.testMailOk'));
    else setNotice(box, 'error', res.error);
  } catch (err) {
    setNotice(box, 'error', err.message);
  } finally {
    button.disabled = false;
  }
}

/* --- log and history ------------------------------------------------ */

async function loadLog() {
  try {
    const res = await api('GET', 'api/log');
    const lines = res.lines || [];
    const out = $('log-output');
    out.textContent = lines.length ? lines.join('\n') : t('log.empty');
    out.scrollTop = out.scrollHeight;
  } catch (err) {
    $('log-output').textContent = err.message;
  }
  loadHistory();
}

async function loadHistory() {
  const container = $('history-list');
  try {
    const res = await api('GET', 'api/history');
    const history = res.history || [];
    if (history.length === 0) {
      container.replaceChildren(Object.assign(document.createElement('p'), {
        className: 'muted', textContent: t('log.noHistory'),
      }));
      return;
    }
    container.replaceChildren(...history.map(historyEntry));
  } catch (err) {
    container.textContent = err.message;
  }
}

function historyEntry(run) {
  const ok = !run.error && run.failed === 0 && (run.vanished || []).length === 0;
  const details = document.createElement('details');
  details.className = 'history-entry';
  details.dataset.ok = String(ok);

  const summary = document.createElement('summary');
  summary.textContent = `${formatDateTime(run.started_at)} · ${summarise(run)}`;
  details.append(summary);

  const wrapper = document.createElement('div');
  wrapper.className = 'table-scroll';
  wrapper.style.marginTop = '10px';
  const repos = run.repos || [];
  if (repos.length) {
    const table = document.createElement('table');
    table.replaceChildren(...repoResultRows(repos));
    wrapper.append(table);
    details.append(wrapper);
  }
  return details;
}

/* --- navigation ----------------------------------------------------- */

const views = ['overview', 'repos', 'settings', 'log'];

function showView(name) {
  if (!views.includes(name)) name = 'overview';
  if (location.hash.slice(1) !== name) location.hash = name;

  for (const tab of document.querySelectorAll('.tab')) {
    tab.classList.toggle('active', tab.dataset.view === name);
  }
  for (const view of document.querySelectorAll('.view')) {
    view.hidden = view.id !== 'view-' + name;
  }
  if (name === 'repos' && state.repos.length === 0) loadRepositories();
  if (name === 'log') loadLog();
}

/* --- wiring --------------------------------------------------------- */

function wire() {
  $('setup-language').addEventListener('change', async (e) => {
    const error = $('setup-error');
    error.hidden = true;
    try {
      await loadLanguage(e.target.value);
    } catch (err) {
      e.target.value = state.lang;
      error.textContent = err.message;
      error.hidden = false;
    }
  });

  $('form-setup').addEventListener('submit', async (e) => {
    e.preventDefault();
    const error = $('setup-error');
    error.hidden = true;

    const password = $('setup-password').value;
    if (password.length < 8) {
      error.textContent = t('setup.tooShort');
      error.hidden = false;
      return;
    }
    if (password !== $('setup-repeat').value) {
      error.textContent = t('setup.mismatch');
      error.hidden = false;
      return;
    }

    const language = $('setup-language').value;
    try {
      const res = await api('POST', 'api/session/setup', { password, language });
      state.csrf = res.csrf;
      await loadLanguage(language);
      $('language-switch').value = language;
      await enterApp();
    } catch (err) {
      error.textContent = err.message;
      error.hidden = false;
    }
  });

  $('form-login').addEventListener('submit', async (e) => {
    e.preventDefault();
    const error = $('login-error');
    error.hidden = true;
    try {
      const res = await api('POST', 'api/session/login', { password: $('login-password').value });
      state.csrf = res.csrf;
      $('login-password').value = '';
      await enterApp();
    } catch (err) {
      error.textContent = err.message;
      error.hidden = false;
    }
  });

  $('btn-logout').addEventListener('click', async () => {
    try { await api('POST', 'api/session/logout', {}); } catch { /* signing out anyway */ }
    showLogin();
  });

  $('language-switch').addEventListener('change', async (e) => {
    const lang = e.target.value;
    await loadLanguage(lang);
    try {
      await api('PUT', 'api/config', { language: lang });
    } catch (err) {
      toast(err.message, 'error');
    }
    await refreshStatus();
    if (state.repos.length > 0) renderRepositories();
    if (state.config) await loadConfig();
  });

  for (const tab of document.querySelectorAll('.tab')) {
    tab.addEventListener('click', () => showView(tab.dataset.view));
  }

  window.addEventListener('hashchange', () => {
    if (!$('screen-app').hidden) showView(location.hash.slice(1));
  });

  $('btn-run').addEventListener('click', async () => {
    $('btn-run').disabled = true;
    try {
      await api('POST', 'api/run', {});
      await refreshStatus();
    } catch (err) {
      toast(err.message, 'error');
    } finally {
      $('btn-run').disabled = false;
    }
  });

  $('btn-cancel').addEventListener('click', async () => {
    try { await api('POST', 'api/run/cancel', {}); } catch (err) { toast(err.message, 'error'); }
  });

  $('cfg-auto-include').addEventListener('change', async (e) => {
    const on = e.target.checked;
    try {
      await api('PUT', 'api/config', { auto_include: on });
      toast(t(on ? 'repos.autoIncludeOn' : 'repos.autoIncludeOff'), 'ok');
    } catch (err) {
      e.target.checked = !on;
      toast(err.message, 'error');
    }
  });

  $('btn-web-url-current').addEventListener('click', () => {
    $('cfg-web-url').value = location.origin;
  });

  $('btn-repos-reload').addEventListener('click', loadRepositories);
  $('repos-search').addEventListener('input', renderRepositories);
  $('btn-repos-save').addEventListener('click', saveSelection);

  $('btn-select-all').addEventListener('click', () => {
    const query = $('repos-search').value.trim().toLowerCase();
    for (const repo of state.repos) {
      if (!query || repo.full_name.toLowerCase().includes(query)) state.selected.add(repo.full_name);
    }
    renderRepositories();
  });

  $('btn-select-none').addEventListener('click', () => {
    state.selected.clear();
    renderRepositories();
  });

  $('form-settings').addEventListener('submit', (e) => {
    e.preventDefault();
    saveSettings();
  });
  $('btn-check-dir').addEventListener('click', checkDirectory);
  $('btn-test-mail').addEventListener('click', sendTestMail);

  $('form-password').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      await api('POST', 'api/config/password', {
        current: $('pw-current').value,
        new: $('pw-new').value,
      });
      $('pw-current').value = '';
      $('pw-new').value = '';
      toast(t('settings.passwordChanged'), 'ok');
      showLogin();
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  $('btn-log-refresh').addEventListener('click', loadLog);

  // Catch up immediately when the tab becomes visible again.
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && !$('screen-app').hidden) refreshStatus().catch(() => {});
  });
}

wire();
boot();
