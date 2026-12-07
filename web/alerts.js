// alerts.js：告警中心页逻辑。渲染告警规则状态与最近触发事件，
// 通过 WebSocket 实时接收告警变化，断线时回退轮询。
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
    if (m > 0) return m + ' 分';
    return sec + ' 秒';
  }

  function unit(metric) { return metric === 'load' || metric === 'probe' ? '' : '%'; }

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

  function renderRules(state) {
    var rules = state.rules || [];
    $('firingCount').textContent = (state.firing || 0) + ' 条触发';
    $('firingCount').className = 'stat' + (state.firing > 0 ? ' crit' : '');
    $('ruleCount').textContent = String(rules.length);
    $('webhookState').textContent = state.webhook ? '已配置' : '未配置';

    var body = $('ruleBody');
    body.textContent = '';
    if (!rules.length) {
      var tr = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 5;
      td.className = 'empty';
      td.textContent = '未配置告警规则，请在配置文件 alerts.rules 中添加';
      tr.appendChild(td);
      body.appendChild(tr);
      return;
    }

    var frag = document.createDocumentFragment();
    rules.forEach(function (r) {
      var tr = document.createElement('tr');
      if (r.firing) tr.className = 'firing';

      var nameTd = document.createElement('td');
      nameTd.className = 'name';
      nameTd.textContent = r.name;
      if (r.severity === 'critical') {
        var sev = document.createElement('span');
        sev.className = 'tag crit';
        sev.textContent = '严重';
        nameTd.appendChild(sev);
      }

      var condTd = document.createElement('td');
      condTd.className = 'mono';
      if (r.metric === 'probe') {
        condTd.textContent = '探测失败';
      } else {
        condTd.textContent = r.op + ' ' + Number(r.threshold) + unit(r.metric);
      }

      var valTd = document.createElement('td');
      valTd.className = 'num mono';
      if (r.metric === 'probe') {
        valTd.textContent = Number(r.value) > 0.5 ? '失败' : '正常';
      } else {
        valTd.textContent = Number(r.value).toFixed(1) + unit(r.metric);
      }

      var stateTd = document.createElement('td');
      var tag = document.createElement('span');
      tag.className = 'tag ' + (r.firing ? 'crit' : 'ok');
      tag.textContent = r.firing ? '触发中' : '正常';
      stateTd.appendChild(tag);

      var sinceTd = document.createElement('td');
      sinceTd.className = 'mono';
      sinceTd.textContent = r.since ? fmtDur(Date.now() / 1000 - r.since) : '--';

      tr.appendChild(nameTd);
      tr.appendChild(condTd);
      tr.appendChild(valTd);
      tr.appendChild(stateTd);
      tr.appendChild(sinceTd);
      frag.appendChild(tr);
    });
    body.appendChild(frag);
  }

  function renderEvents(state) {
    var events = state.events || [];
    $('eventCount').textContent = events.length + ' 条';
    var box = $('evList');
    box.textContent = '';
    if (!events.length) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = '暂无告警事件';
      box.appendChild(empty);
      return;
    }

    var frag = document.createDocumentFragment();
    events.forEach(function (ev) {
      var row = document.createElement('div');
      row.className = 'ev';

      var time = document.createElement('span');
      time.className = 'ev-time';
      time.textContent = new Date(ev.ts * 1000).toLocaleTimeString('zh-CN', { hour12: false });

      var tag = document.createElement('span');
      tag.className = 'tag ' + (ev.state === 'resolved' ? 'ok' : (ev.severity === 'critical' ? 'crit' : 'warn'));
      tag.textContent = ev.state === 'resolved' ? '恢复' : '触发';

      var msg = document.createElement('span');
      msg.className = 'ev-msg';
      msg.textContent = ev.message || ev.rule;

      row.appendChild(time);
      row.appendChild(tag);
      row.appendChild(msg);
      frag.appendChild(row);
    });
    box.appendChild(frag);
  }

  function applyAlerts(state) {
    if (!state) return;
    renderRules(state);
    renderEvents(state);
  }

  function schedule() {
    clearTimeout(timer);
    if (!wsActive && !document.hidden) timer = setTimeout(load, 5000);
  }

  function load() {
    if (wsActive) return;
    fetchJSON('/api/alerts').then(function (d) {
      if (!wsActive) applyAlerts(d);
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
    else if (msg.type === 'alerts') applyAlerts(msg.data);
  }

  function startRealtime() {
    if (realtime) realtime.close();
    wsActive = false;
    realtime = GomonRealtime.connect({
      channels: 'stat,alerts',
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
