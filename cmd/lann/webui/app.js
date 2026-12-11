'use strict';

function $(sel) { return document.querySelector(sel); }

async function api(path, opts) {
  const res = await fetch(path, opts || {});
  const text = await res.text();
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch (e) { data = { raw: text }; }
  }
  if (!res.ok) {
    const err = new Error((data && data.error) || ('HTTP ' + res.status));
    err.data = data;
    throw err;
  }
  return data;
}

function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined && text !== null) n.textContent = String(text);
  return n;
}

function pill(label, value, tone) {
  const n = el('span', 'pill' + (tone ? ' ' + tone : ''));
  n.appendChild(el('span', 'pill-k', label));
  n.appendChild(el('span', 'pill-v', value));
  return n;
}

function updateListen(l) {
  if (!l) return;
  const running = !!l.running;
  const state = $('#listen-state');
  state.textContent = running ? ('运行中 pid=' + l.pid + ' 自 ' + l.started_at) : ('未运行' + (l.error ? '（' + l.error + '）' : ''));
  state.className = running ? 'state good' : 'state';
  $('#listen-start').disabled = running;
  $('#listen-stop').disabled = !running;
}

async function loadStatus() {
  const st = await api('/api/status');
  const pills = $('#status-pills');
  pills.replaceChildren(
    pill('节点', st.name),
    pill('ID', st.node_id.slice(0, 8) + '…'),
    pill('端口', st.port),
    pill('组播组', st.group),
    pill('安全', st.security, st.security.indexOf('open') === 0 ? 'warn' : 'good'),
    pill('通知后端', st.notifier, st.notifier === 'log' ? 'warn' : 'good')
  );
  const ifs = (st.interfaces || []).map(function (i) {
    return i.name + (i.virtual ? '(虚拟)' : '');
  }).join(', ');
  $('#status-meta').textContent = '配置 ' + st.config_path + ' | 网卡 ' + (ifs || '无') + ' | 版本 ' + st.version;
  updateListen(st.listen);
}

function renderSend(r) {
  const out = $('#send-result');
  out.hidden = false;
  const parts = ['exit=' + r.exit_code];
  if (r.result) parts.push(JSON.stringify(r.result, null, 2));
  else if (r.stdout) parts.push(r.stdout.trim());
  if (r.stderr) parts.push('[stderr] ' + r.stderr.trim());
  out.textContent = parts.join('\n');
  out.className = 'result' + (r.exit_code === 0 ? '' : ' err');
}

function isLocalTarget(to, ifaces) {
  const host = (to.split(':')[0] || '').toLowerCase();
  if (host === '127.0.0.1' || host === 'localhost' || host === '0.0.0.0') return true;
  return (ifaces || []).some(function (i) { return i.ipv4 === host; });
}

async function onSend(e) {
  e.preventDefault();
  const f = e.target;
  const payload = {
    to: f.to.value.trim(),
    title: f.title.value,
    body: f.body.value,
    level: f.level.value,
    repeat: parseInt(f.repeat.value || '1', 10),
    rate: parseFloat(f.rate.value || '0'),
    wait_seconds: parseFloat(f.wait.value || '0')
  };
  const out = $('#send-result');
  out.hidden = false;
  out.textContent = '发送中…';
  out.className = 'result';
  try {
    const st = await api('/api/status');
    if (!(st.listen && st.listen.running) && isLocalTarget(payload.to, st.interfaces)) {
      if (confirm('本机监听还没启动，发到 ' + payload.to + ' 会没人接收（等 ACK 超时，exit=4）。要现在启动监听吗？')) {
        await api('/api/listen/start', { method: 'POST' });
        await new Promise(function (resolve) { setTimeout(resolve, 800); });
      }
    }
  } catch (err) {
    // preflight is best-effort; fall through to the actual send
  }
  try {
    const r = await api('/api/send', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    renderSend(r);
  } catch (err) {
    out.textContent = '请求失败：' + err.message;
    out.className = 'result err';
  }
}

function renderPeers(res) {
  const box = $('#peers');
  box.replaceChildren();
  const result = res.result || {};
  const peers = result.peers || [];
  const statics = result.statics || [];
  if (!peers.length && !statics.length) {
    box.appendChild(el('p', 'muted', '没有发现节点。试试 --peer 静态地址，或检查组播/防火墙。'));
    return;
  }
  if (peers.length) {
    const table = el('table');
    const head = el('tr');
    ['名称', '地址', '来源', '网卡', '最后活跃'].forEach(function (h) { head.appendChild(el('th', '', h)); });
    table.appendChild(head);
    peers.forEach(function (p) {
      const tr = el('tr');
      tr.appendChild(el('td', '', p.Name || '(unnamed)'));
      tr.appendChild(el('td', 'mono', p.Addr));
      tr.appendChild(el('td', '', p.Source));
      tr.appendChild(el('td', 'mono', p.Iface || '-'));
      tr.appendChild(el('td', 'mono', (p.LastSeen || '').replace('T', ' ').slice(0, 19)));
      table.appendChild(tr);
    });
    box.appendChild(table);
  }
  statics.forEach(function (s) {
    const line = el('p', 'muted', '静态 peer ' + s.Addr + (s.Seen ? ' 已响应' : ' 未响应'));
    box.appendChild(line);
  });
}

async function onDiscover() {
  const box = $('#peers');
  box.replaceChildren(el('p', 'muted', '扫描中…'));
  try {
    const timeout = parseFloat($('#discover-timeout').value || '3');
    const r = await api('/api/discover', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ timeout_seconds: timeout })
    });
    if (r.exit_code !== 0) {
      box.replaceChildren(el('p', 'err', '扫描失败 exit=' + r.exit_code + ' ' + (r.stderr || '')));
      return;
    }
    renderPeers(r);
  } catch (err) {
    box.replaceChildren(el('p', 'err', '请求失败：' + err.message));
  }
}

async function startListen() {
  $('#listen-state').textContent = '启动中…';
  try {
    const r = await api('/api/listen/start', { method: 'POST' });
    updateListen(r.listen);
    refreshLogs();
  } catch (err) {
    $('#listen-state').textContent = '启动失败：' + err.message;
  }
}

async function stopListen() {
  try {
    const r = await api('/api/listen/stop', { method: 'POST' });
    updateListen(r.listen);
    refreshLogs();
  } catch (err) {
    $('#listen-state').textContent = '停止失败：' + err.message;
  }
}

async function refreshLogs() {
  try {
    const r = await api('/api/listen/logs?lines=60');
    const lines = r.lines || [];
    $('#listen-log').textContent = lines.length ? lines.join('\n') : '(暂无日志)';
    updateListen(r.listen);
  } catch (err) {
    // keep the previous log on transient failures
  }
}

function renderDoctor(r) {
  const box = $('#doctor-result');
  box.replaceChildren();
  if (r.exit_code !== 0) {
    box.appendChild(el('p', 'err', '自检退出码 ' + r.exit_code + (r.stderr ? '：' + r.stderr : '')));
  }
  const checks = r.result || [];
  if (!checks.length) {
    box.appendChild(el('p', 'muted', '没有返回检查项。'));
    return;
  }
  const table = el('table');
  const head = el('tr');
  ['结果', '检查', '详情'].forEach(function (h) { head.appendChild(el('th', '', h)); });
  table.appendChild(head);
  checks.forEach(function (c) {
    const tr = el('tr');
    tr.appendChild(el('td', c.ok ? 'good' : 'err', c.ok ? 'ok' : 'FAIL'));
    tr.appendChild(el('td', '', c.name));
    const detail = el('td', '', c.detail || '');
    if (c.hint) detail.appendChild(el('span', 'hint', ' — ' + c.hint));
    tr.appendChild(detail);
    table.appendChild(tr);
  });
  box.appendChild(table);
}

async function onDoctor() {
  const box = $('#doctor-result');
  box.replaceChildren(el('p', 'muted', '自检中（最多几十秒）…'));
  try {
    const r = await api('/api/doctor', { method: 'POST' });
    renderDoctor(r);
  } catch (err) {
    box.replaceChildren(el('p', 'err', '请求失败：' + err.message));
  }
}

document.addEventListener('DOMContentLoaded', function () {
  $('#send-form').addEventListener('submit', onSend);
  $('#discover-btn').addEventListener('click', onDiscover);
  $('#listen-start').addEventListener('click', startListen);
  $('#listen-stop').addEventListener('click', stopListen);
  $('#doctor-btn').addEventListener('click', onDoctor);
  $('#refresh').addEventListener('click', function () {
    loadStatus().catch(function (e) { $('#status-meta').textContent = '状态加载失败：' + e.message; });
    refreshLogs();
  });
  loadStatus().catch(function (e) { $('#status-meta').textContent = '状态加载失败：' + e.message; });
  refreshLogs();
  setInterval(refreshLogs, 3000);
});
