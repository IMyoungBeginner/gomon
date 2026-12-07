// probes.js：拨测监控页逻辑。渲染各拨测目标的可用性、延迟与证书剩余天数，
// 通过 WebSocket 实时更新并支持手动触发检测。
(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var realtime = null;
  var wsActive = false;
  var timer = null;

  function fmtDur(sec) {
    sec = Math.max(0, Math.floor(Number(sec) || 0));
    var d = Math.floor(sec / 86400);
    var h = Math.floor((sec % 86400) / 3600);
    var m = Math.floor((sec % 3600) / 60);
    if (d > 0) return d + ' 天 ' + h + ' 小时';
    if (h > 0) return h + ' 小时 ' + m + ' 分';
    return m + ' 分 ' + (sec % 60) + ' 秒';
  }

  function fetchJSON(url) {
    return fetch(url, { cache: 'no-store', headers: { Accept: 'application/json' } })
      .then(function (res) {
        if (!res.ok) throw new Error(String(res.status));
        return res.json();
      });
  }

  function setLive(ok) {
    var pulse = $('pulse');
    if (ok) {
      pulse.classList.add('live');
      $('live').textContent = '实时';
      $('live').className = 'badge live';
    } else {
      pulse.classList.remove('live');
      $('live').textContent = '已断开';
      $('live').className = 'badge err';
    }
  }

  function renderHeader(d) {
    $('hostName').textContent = (d.host && d.host.name) || '--';
    $('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';
    $('uptime').textContent = fmtDur(d.uptime);
    $('updated').textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    setLive(true);
  }

  function render(list) {
    var items = (list && list.items) || [];
    var box = $('probeList');
    $('probeCount').textContent = items.length + ' 个目标';

    box.textContent = '';
    if (!items.length) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = '尚未配置拨测目标，请在配置文件 probes.targets 中添加 http 或 tcp 目标';
      box.appendChild(empty);
      return;
    }

    var frag = document.createDocumentFragment();
    items.forEach(function (p) {
      var card = document.createElement('div');
      card.className = 'probe ' + (p.ok ? 'ok' : 'fail');

      var head = document.createElement('div');
      head.className = 'probe-head';

      var dot = document.createElement('span');
      dot.className = 'dot ' + (p.ok ? 'running' : 'failed');

      var name = document.createElement('strong');
      name.className = 'probe-name';
      name.textContent = p.name;

      var type = document.createElement('span');
      type.className = 'tag';
      type.textContent = String(p.type).toUpperCase();

      var target = document.createElement('span');
      target.className = 'probe-target mono';
      target.textContent = p.target;

      var state = document.createElement('span');
      state.className = 'tag ' + (p.ok ? 'ok' : 'crit');
      state.textContent = p.ok ? '正常' : '失败';

      head.appendChild(dot);
      head.appendChild(name);
      head.appendChild(type);
      head.appendChild(target);
      head.appendChild(state);

      var meta = document.createElement('div');
      meta.className = 'probe-meta';
      var parts = ['延迟 ' + Number(p.latency_ms || 0).toFixed(1) + ' ms'];
      if (p.status) parts.push('状态码 ' + p.status);
      if (p.cert_days) parts.push('证书剩余 ' + p.cert_days + ' 天');
      if (p.ts) parts.push('检测于 ' + new Date(p.ts * 1000).toLocaleTimeString('zh-CN', { hour12: false }));
      parts.forEach(function (t) {
        var s = document.createElement('span');
        s.textContent = t;
        meta.appendChild(s);
      });

      card.appendChild(head);
      card.appendChild(meta);

      if (p.error && !p.ok) {
        var err = document.createElement('div');
        err.className = 'probe-err';
        err.textContent = p.error;
        card.appendChild(err);
      }
      frag.appendChild(card);
    });
    box.appendChild(frag);
  }

  function schedule() {
    clearTimeout(timer);
    if (!wsActive && !document.hidden) timer = setTimeout(load, 10000);
  }

  function load() {
    if (wsActive) return;
    fetchJSON('/api/probes').then(function (d) {
      if (!wsActive) render(d);
    }).catch(function () {
      /* 保留上一次数据 */
    });
    fetchJSON('/api/stat').then(function (d) {
      if (!wsActive) renderHeader(d);
    }).catch(function () {
      if (!wsActive) setLive(false);
    }).then(schedule);
  }

  function handleRealtime(msg) {
    if (!msg || !msg.data) return;
    if (msg.type === 'stat') renderHeader(msg.data);
    else if (msg.type === 'probes') render(msg.data);
  }

  function startRealtime() {
    if (realtime) realtime.close();
    wsActive = false;
    realtime = GomonRealtime.connect({
      channels: 'stat,probes',
      onOpen: function () {
        wsActive = true;
        clearTimeout(timer);
      },
      onMessage: handleRealtime,
      onClose: function () {
        wsActive = false;
        setLive(false);
        load();
      }
    });
  }

  $('refresh').addEventListener('click', function () {
    if (!wsActive || !realtime.send({ type: 'refresh' })) load();
  });

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) {
      clearTimeout(timer);
      if (realtime) realtime.close();
      realtime = null;
      wsActive = false;
    } else {
      startRealtime();
    }
  });

  startRealtime();
})();
