const $ = (id) => document.getElementById(id);
let currentConfig = null;
let toastTimer = null;

function esc(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function fmtTime(v) {
  if (!v) return '—';
  const d = new Date(v);
  if (isNaN(d.getTime())) return '—';
  return d.toLocaleString('zh-CN', { hour12: false });
}

const levelLabels = { info: '信息', ok: '恢复', warn: '警告', error: '异常' };

async function api(url, options) {
  const res = await fetch(url, options);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
  return data;
}

function toast(msg, isError) {
  const el = $('toast');
  el.textContent = msg;
  el.className = 'toast' + (isError ? ' error' : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.className = 'toast hidden'; }, 3600);
}

async function refreshStatus() {
  try {
    renderStatus(await api('/api/status'));
  } catch (e) {
    $('last-round').textContent = '状态获取失败: ' + e.message;
  }
}

function badge(cls, label, n) {
  return '<span class="badge ' + cls + '"><span class="dot ' + cls + '"></span>' + label + ' ' + n + '</span>';
}

function renderStatus(s) {
  $('overview').innerHTML =
    badge('ok', '正常', s.healthy) +
    badge('bad', '异常', s.unhealthy) +
    badge('warn', '降级', s.degraded) +
    badge('idle', '待探测', s.pending);

  const banner = $('banner');
  if (s.unhealthy > 0) {
    banner.className = 'banner error';
    banner.textContent = '检测到 ' + s.unhealthy + ' 项网络探测异常，请查看下方明细与最近事件。已按告警策略触发通知。';
  } else if (s.degraded > 0) {
    banner.className = 'banner warn';
    banner.textContent = '有 ' + s.degraded + ' 项探测已降级为 TCP 方式（ICMP 权限不足），连通性结论仍有效，但不包含 ICMP 时延。';
  } else {
    banner.className = 'banner hidden';
  }

  $('last-round').textContent = s.last_round && s.last_round.indexOf('0001-') !== 0
    ? '最近一轮 ' + fmtTime(s.last_round) + ' · 周期 ' + s.interval_sec + ' 秒'
    : '等待首次探测';

  $('targets').innerHTML = s.results.map((r) => {
    let cls = 'idle';
    let label = '待探测';
    if (r.checked) {
      if (!r.ok) { cls = 'bad'; label = '异常'; }
      else if (r.degraded) { cls = 'warn'; label = '降级'; }
      else { cls = 'ok'; label = '正常'; }
    }
    return '<article class="card ' + cls + '">' +
      '<div class="card-top"><span class="card-name">' + esc(r.name) + '</span>' +
      '<span class="pill ' + cls + '"><span class="dot ' + cls + '"></span>' + label + '</span></div>' +
      '<div class="card-meta"><span class="kind">' + esc((r.kind || '').toUpperCase()) + '</span>' +
      (r.checked ? '<span>RTT ' + Number(r.rtt_ms).toFixed(1) + ' ms</span>' : '<span>—</span>') + '</div>' +
      '<div class="card-detail">' + esc(r.detail) + '</div>' +
      '<div class="card-time">' + (r.checked ? fmtTime(r.checked_at) : '—') + '</div>' +
      '</article>';
  }).join('') || '<p class="empty">尚未配置启用的探测目标。</p>';

  $('events').innerHTML = s.events.map((ev) =>
    '<div class="event ' + esc(ev.level) + '">' +
    '<span class="event-time">' + fmtTime(ev.at) + '</span>' +
    '<span class="event-level">' + esc(levelLabels[ev.level] || ev.level) + '</span>' +
    '<span class="event-msg">' + esc(ev.message) + '</span></div>'
  ).join('') || '<p class="empty">暂无事件。</p>';
}

async function loadConfig() {
  try {
    const data = await api('/api/config');
    currentConfig = data.config;
    renderConfig(data);
  } catch (e) {
    toast('配置加载失败: ' + e.message, true);
  }
}

function renderConfig(data) {
  const c = data.config;
  const tbody = $('target-rows');
  tbody.innerHTML = '';
  (c.targets || []).forEach((t) => tbody.appendChild(makeRow(t)));

  $('interval').value = c.alert.interval_sec;
  $('threshold').value = c.alert.failure_threshold;
  $('cooldown').value = c.alert.cooldown_min;
  $('notify-recovery').checked = !!c.alert.notify_recovery;

  const s = c.smtp;
  $('smtp-enabled').checked = !!s.enabled;
  $('smtp-host').value = s.host || '';
  $('smtp-port').value = s.port || 25;
  $('smtp-security').value = s.security || 'none';
  $('smtp-username').value = s.username || '';
  $('smtp-from').value = s.from || '';
  $('smtp-to').value = (s.to || []).join(', ');
  $('smtp-prefix').value = s.subject_prefix || '';
  $('smtp-skip-verify').checked = !!s.skip_verify;

  const state = $('smtp-pass-state');
  state.textContent = data.smtp_password_set ? '已设置' : '未设置';
  state.className = data.smtp_password_set ? 'state-ok' : 'state-missing';
}

function makeRow(t) {
  const tr = document.createElement('tr');
  tr.dataset.id = t.id || '';
  const opts = ['icmp', 'tcp', 'dns'].map((k) =>
    '<option value="' + k + '"' + (t.kind === k ? ' selected' : '') + '>' + k.toUpperCase() + '</option>'
  ).join('');
  tr.innerHTML =
    '<td><input class="f-name" value="' + esc(t.name) + '"></td>' +
    '<td><select class="f-kind">' + opts + '</select></td>' +
    '<td><input class="f-host" value="' + esc(t.host) + '"></td>' +
    '<td><input class="f-port" type="number" value="' + (t.port || '') + '"></td>' +
    '<td><input class="f-domain" value="' + esc(t.domain) + '"></td>' +
    '<td><input class="f-fallback" type="number" value="' + (t.fallback_port || '') + '"></td>' +
    '<td><input class="f-timeout" type="number" value="' + (t.timeout_ms || 2000) + '"></td>' +
    '<td class="center"><input class="f-enabled" type="checkbox"' + (t.enabled ? ' checked' : '') + '></td>' +
    '<td><button type="button" class="btn tiny danger" data-act="del">删除</button></td>';
  tr.querySelector('[data-act="del"]').addEventListener('click', () => tr.remove());
  return tr;
}

function collectConfig() {
  const cfg = JSON.parse(JSON.stringify(currentConfig));
  cfg.targets = Array.from(document.querySelectorAll('#target-rows tr')).map((tr) => {
    const q = (sel) => tr.querySelector(sel);
    const num = (sel) => Number(q(sel).value) || 0;
    return {
      id: tr.dataset.id || ('t-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6)),
      name: q('.f-name').value.trim(),
      kind: q('.f-kind').value,
      host: q('.f-host').value.trim(),
      port: num('.f-port'),
      domain: q('.f-domain').value.trim(),
      fallback_port: num('.f-fallback'),
      timeout_ms: num('.f-timeout') || 2000,
      enabled: q('.f-enabled').checked,
    };
  });
  cfg.alert = {
    interval_sec: Number($('interval').value) || 30,
    failure_threshold: Number($('threshold').value) || 3,
    cooldown_min: Number($('cooldown').value) || 0,
    notify_recovery: $('notify-recovery').checked,
  };
  cfg.smtp = {
    enabled: $('smtp-enabled').checked,
    host: $('smtp-host').value.trim(),
    port: Number($('smtp-port').value) || 25,
    security: $('smtp-security').value,
    skip_verify: $('smtp-skip-verify').checked,
    username: $('smtp-username').value.trim(),
    from: $('smtp-from').value.trim(),
    to: $('smtp-to').value.split(',').map((x) => x.trim()).filter(Boolean),
    subject_prefix: $('smtp-prefix').value.trim(),
  };
  return cfg;
}

async function saveConfig() {
  if (!currentConfig) return;
  try {
    await api('/api/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(collectConfig()),
    });
    toast('配置已保存，调度器已重载');
    await loadConfig();
    await refreshStatus();
  } catch (e) {
    toast('保存失败: ' + e.message, true);
  }
}

$('save-config').addEventListener('click', saveConfig);
$('add-row').addEventListener('click', () => {
  $('target-rows').appendChild(makeRow({
    name: '新探测项', kind: 'tcp', host: '', port: 443,
    timeout_ms: 2000, enabled: true,
  }));
});
$('mail-test').addEventListener('click', async () => {
  try {
    await api('/api/mail/test', { method: 'POST' });
    toast('测试邮件已发送，请查收');
  } catch (e) {
    toast('测试邮件发送失败: ' + e.message, true);
  }
});

document.querySelectorAll('.tab').forEach((btn) => {
  btn.addEventListener('click', () => {
    document.querySelectorAll('.tab').forEach((b) => b.classList.remove('active'));
    btn.classList.add('active');
    ['targets', 'alert', 'mail'].forEach((name) => {
      $('tab-' + name).classList.toggle('hidden', name !== btn.dataset.tab);
    });
  });
});

// ===== 本机信息模块（网卡 + DNS 可用性）=====
let localTimer = null;
let localInFlight = false; // 防重入：上一次 /api/localinfo 未返回时跳过本次定时器触发

async function refreshLocalInfo() {
  if (localInFlight) return;          // 已有在途请求，本次直接跳过，避免堆积
  localInFlight = true;               // 置标志，后续触发在此处被挡回
  try {
    renderLocalInfo(await api('/api/localinfo'));
  } catch (e) {
    $('local-time').textContent = '本机信息获取失败: ' + e.message;
  } finally {
    localInFlight = false;            // 无论成功或失败都释放，保证下次能正常发起
  }
}

function renderLocalInfo(d) {
  $('local-time').textContent = d.checked_at ? '更新于 ' + fmtTime(d.checked_at) : '';

  $('interfaces').innerHTML = (d.interfaces || []).map((it) =>
    '<div class="loc-item">' +
      '<div class="loc-item-top">' +
        '<span class="loc-name">' + esc(it.name || '(未命名)') + '</span>' +
        '<span class="pill ' + (it.up ? 'ok' : 'bad') + '"><span class="dot ' + (it.up ? 'ok' : 'bad') + '"></span>' + (it.up ? 'UP' : 'DOWN') + '</span>' +
      '</div>' +
      '<div class="loc-meta">IP：<span class="mono">' + esc(it.ips || '—') + '</span></div>' +
      '<div class="loc-meta">MAC：<span class="mono">' + esc(it.mac || '—') + '</span></div>' +
    '</div>'
  ).join('') || '<p class="empty">未发现网卡信息。</p>';

  $('dns-servers').innerHTML = Object.entries(d.dns_servers || {}).map(([server, ok]) =>
    '<div class="loc-item">' +
      '<div class="loc-item-top">' +
        '<span class="loc-name mono">' + esc(server) + '</span>' +
        '<span class="pill ' + (ok ? 'ok' : 'bad') + '"><span class="dot ' + (ok ? 'ok' : 'bad') + '"></span>' + (ok ? '可用' : '不可用') + '</span>' +
      '</div>' +
    '</div>'
  ).join('') || '<p class="empty">未发现 DNS 服务器。</p>';
}

function setLocalInterval(ms) {
  clearInterval(localTimer);
  localTimer = setInterval(refreshLocalInfo, ms);
}

$('local-interval').addEventListener('change', (e) => setLocalInterval(Number(e.target.value)));
$('local-refresh').addEventListener('click', refreshLocalInfo);

loadConfig();
refreshStatus();
setInterval(refreshStatus, 3000);

refreshLocalInfo();
setLocalInterval(300000); // 默认 5 分钟
