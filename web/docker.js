// docker.js：Docker 容器页逻辑。渲染容器卡片与 Compose 项目分组，
// 支持过滤、启停重启与日志查看，通过 WebSocket 接收容器状态变化。
// 另提供 Compose 部署面板（提交 compose 内容部署项目）与项目下线操作。
(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var listEl = $('list');
  var filterEl = $('filter');
  var onlyRunEl = $('onlyRunning');
  var countEl = $('count');
  var noticeEl = $('notice');
  var liveEl = $('live');
  var updatedEl = $('updated');
  var tpl = $('cardTpl');
  var composeCard = $('composeCard');
  var composeState = $('composeState');
  var composeLog = $('composeLog');

  var cards = new Map();
  var groups = new Map();
  var items = [];
  var expanded = new Set();
  var composeWrite = false;
  var composeUp = false;
  var composeChecked = false;
  var timer = null;
  var noticeTimer = null;
  var realtime = null;
  var wsActive = false;

  var STATE_LABEL = {
    running: '运行中',
    exited: '已停止',
    paused: '已暂停',
    created: '已创建',
    restarting: '重启中',
    removing: '删除中',
    dead: '异常',
    unknown: '未知'
  };

  var emptyEl = document.createElement('div');
  emptyEl.className = 'empty';
  emptyEl.textContent = '加载中…';
  listEl.appendChild(emptyEl);

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n <= 0) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB'];
    var i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    var digits = n >= 100 ? 0 : n >= 10 ? 1 : 2;
    return n.toFixed(digits) + ' ' + units[i];
  }

  function fmtDur(sec) {
    sec = Math.max(0, Math.floor(Number(sec) || 0));
    var d = Math.floor(sec / 86400);
    var h = Math.floor((sec % 86400) / 3600);
    var m = Math.floor((sec % 3600) / 60);
    if (d > 0) return d + ' 天 ' + h + ' 小时';
    if (h > 0) return h + ' 小时 ' + m + ' 分';
    return m + ' 分 ' + (sec % 60) + ' 秒';
  }

  function fmtPort(p) {
    var proto = p.type || 'tcp';
    if (p.public_port) {
      var ip = p.ip || '';
      if (ip === '0.0.0.0' || ip === '::') ip = '';
      return (ip ? ip + ':' : '') + p.public_port + ' → ' + p.private_port + '/' + proto;
    }
    return p.private_port + '/' + proto;
  }

  function shortID(id) { return (id || '').slice(0, 12); }

  function fetchJSON(url, opts) {
    return fetch(url, opts).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (body) {
        if (!res.ok) throw new Error((body && body.error) || ('HTTP ' + res.status));
        return body;
      });
    });
  }

  function showNotice(text, kind) {
    noticeEl.textContent = text;
    noticeEl.className = 'notice ' + (kind || 'err');
    noticeEl.hidden = false;
    clearTimeout(noticeTimer);
    noticeTimer = setTimeout(function () { noticeEl.hidden = true; }, kind === 'ok' ? 2600 : 8000);
  }

  function setLive(ok) {
    var pulse = $('pulse');
    if (ok) {
      pulse.classList.add('live');
      liveEl.textContent = '实时';
      liveEl.className = 'badge live';
    } else {
      pulse.classList.remove('live');
      liveEl.textContent = '已断开';
      liveEl.className = 'badge err';
    }
  }

  function rank(s) {
    switch (s) {
      case 'running': return 0;
      case 'restarting': return 1;
      case 'paused': return 2;
      case 'created': return 3;
      case 'exited': return 4;
      case 'dead': return 5;
      default: return 6;
    }
  }

  function getCard(c) {
    var card = cards.get(c.id);
    if (card) return card;

    var node = tpl.content.firstElementChild.cloneNode(true);
    card = {
      id: c.id,
      root: node,
      dot: node.querySelector('.dot'),
      name: node.querySelector('.dname'),
      state: node.querySelector('.dstate'),
      image: node.querySelector('.dimage'),
      status: node.querySelector('.dstatus'),
      ports: node.querySelector('.dports'),
      startBtn: node.querySelector('button[data-act="start"]'),
      stopBtn: node.querySelector('button[data-act="stop"]'),
      restartBtn: node.querySelector('button[data-act="restart"]'),
      toggle: node.querySelector('.toggle'),
      detail: node.querySelector('.ddetail'),
      cpu: node.querySelector('.dcpu'),
      mem: node.querySelector('.dmem'),
      net: node.querySelector('.dnet'),
      pids: node.querySelector('.dpids'),
      log: node.querySelector('.dlog'),
      logBtn: node.querySelector('.logbtn'),
      statsBusy: false,
      logBusy: false
    };

    node.querySelector('.dactions').addEventListener('click', function (e) {
      var btn = e.target.closest('button[data-act]');
      if (!btn) return;
      var act = btn.getAttribute('data-act');
      if (act === 'toggle') return;
      doAction(card, act, btn);
    });

    card.toggle.addEventListener('click', function () {
      var open = card.detail.hidden;
      card.detail.hidden = !open;
      card.toggle.textContent = open ? '收起' : '详情';
      card.toggle.setAttribute('aria-expanded', String(open));
      if (open) {
        expanded.add(card.id);
        loadStats(card);
        loadLogs(card);
      } else {
        expanded.delete(card.id);
      }
    });

    card.logBtn.addEventListener('click', function () { loadLogs(card); });

    if (expanded.has(c.id)) {
      card.detail.hidden = false;
      card.toggle.textContent = '收起';
      card.toggle.setAttribute('aria-expanded', 'true');
    }

    cards.set(c.id, card);
    return card;
  }

  function updateCard(card, c) {
    card.root.className = 'dcard state-' + c.state;
    card.dot.className = 'dot ' + c.state;
    card.name.textContent = c.name || shortID(c.id);
    card.name.title = c.name || c.id;
    card.state.textContent = STATE_LABEL[c.state] || c.state;
    card.image.textContent = c.image || '';
    card.image.title = c.image || '';
    card.status.textContent = c.status || '';
    card.ports.textContent = (c.ports || []).map(fmtPort).join(' · ') || '无端口映射';

    var running = c.state === 'running';
    card.startBtn.disabled = running;
    card.stopBtn.disabled = !running;
    card.restartBtn.disabled = !running;

    if (expanded.has(c.id)) loadStats(card);
  }

  function loadStats(card) {
    if (card.statsBusy) return;
    card.statsBusy = true;
    fetchJSON('/api/docker/containers/' + encodeURIComponent(card.id) + '/stats')
      .then(function (s) {
        var pct = Number(s.mem_pct) || 0;
        card.cpu.textContent = (Number(s.cpu) || 0).toFixed(1) + '%';
        card.mem.textContent = fmtBytes(s.mem_used) + ' / ' + fmtBytes(s.mem_limit);
        card.mem.title = '占用 ' + pct.toFixed(1) + '%';
        card.net.textContent = '↓ ' + fmtBytes(s.net_rx) + '  ↑ ' + fmtBytes(s.net_tx);
        card.pids.textContent = String(Number(s.pids) || 0);
      })
      .catch(function (e) {
        card.cpu.textContent = '--';
        card.mem.textContent = '不可用';
        card.mem.title = e.message;
        card.net.textContent = '--';
        card.pids.textContent = '--';
      })
      .then(function () { card.statsBusy = false; });
  }

  function loadLogs(card) {
    if (card.logBusy) return;
    card.logBusy = true;
    card.log.textContent = '加载中…';
    fetchJSON('/api/docker/containers/' + encodeURIComponent(card.id) + '/logs?tail=200')
      .then(function (d) {
        card.log.textContent = d.text || '（暂无日志输出）';
        card.log.scrollTop = card.log.scrollHeight;
      })
      .catch(function (e) {
        card.log.textContent = '日志获取失败：' + e.message;
      })
      .then(function () { card.logBusy = false; });
  }

  function doAction(card, act, btn) {
    var label = act === 'start' ? '启动' : act === 'stop' ? '停止' : '重启';
    btn.disabled = true;
    fetchJSON('/api/docker/containers/' + encodeURIComponent(card.id) + '/' + act, {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    }).then(function () {
      showNotice(label + '指令已发送', 'ok');
      setTimeout(refreshData, 800);
      setTimeout(function () { btn.disabled = false; }, 2500);
    }).catch(function (e) {
      showNotice(label + '失败：' + e.message, 'err');
      btn.disabled = false;
    });
  }

  function visibleItems() {
    var q = filterEl.value.trim().toLowerCase();
    var onlyRun = onlyRunEl.checked;
    return items.filter(function (c) {
      if (onlyRun && c.state !== 'running') return false;
      if (!q) return true;
      return ((c.name || '') + ' ' + (c.image || '') + ' ' + c.id).toLowerCase().indexOf(q) >= 0;
    });
  }

  function updateCount() {
    var running = 0;
    items.forEach(function (c) { if (c.state === 'running') running++; });
    countEl.textContent = '运行中 ' + running + ' / 共 ' + items.length;
  }

  function getGroup(project) {
    var g = groups.get(project);
    if (g) return g;

    var root = document.createElement('section');
    root.className = 'dgroup';
    var head = document.createElement('div');
    head.className = 'dgroup-head';
    var kind = document.createElement('span');
    kind.className = 'tag exposed';
    kind.textContent = '项目';
    var name = document.createElement('span');
    name.className = 'dgroup-name';
    var sum = document.createElement('span');
    sum.className = 'dgroup-sum';
    var actions = document.createElement('div');
    actions.className = 'dactions';
    var buttons = {};
    [['start', '启动项目'], ['stop', '停止项目'], ['restart', '重启项目']].forEach(function (pair) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'btn sm' + (pair[0] === 'start' ? '' : ' ghost');
      b.textContent = pair[1];
      b.addEventListener('click', function () { projectAction(project, pair[0], b); });
      actions.appendChild(b);
      buttons[pair[0]] = b;
    });
    var downBtn = document.createElement('button');
    downBtn.type = 'button';
    downBtn.className = 'btn sm ghost';
    downBtn.textContent = '下线';
    downBtn.addEventListener('click', function () { projectDown(project, downBtn); });
    actions.appendChild(downBtn);
    buttons.down = downBtn;
    var host = document.createElement('div');
    host.className = 'dgroup-cards';
    head.appendChild(kind);
    head.appendChild(name);
    head.appendChild(sum);
    head.appendChild(actions);
    root.appendChild(head);
    root.appendChild(host);

    g = { root: root, kind: kind, name: name, sum: sum, actions: actions, host: host, buttons: buttons };
    groups.set(project, g);
    return g;
  }

  function projectAction(project, act, btn) {
    var label = act === 'start' ? '启动' : act === 'stop' ? '停止' : '重启';
    if (act !== 'start' && !window.confirm(label + '项目 ' + project + ' 的全部容器？')) return;
    btn.disabled = true;
    fetchJSON('/api/docker/projects/' + encodeURIComponent(project) + '/' + act, {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    }).then(function (d) {
      showNotice(label + '项目 ' + project + ' 完成（' + (d.count || 0) + ' 个容器）', 'ok');
      setTimeout(refreshData, 800);
    }).catch(function (e) {
      showNotice('项目' + label + '失败：' + e.message, 'err');
    }).then(function () {
      setTimeout(function () { btn.disabled = false; }, 2500);
    });
  }

  // projectDown 下线项目：停止并移除该项目下的容器与网络，数据卷保留。
  function projectDown(project, btn) {
    if (!window.confirm('下线项目 ' + project + '？将移除该项目下的全部容器与网络，数据卷保留。')) return;
    btn.disabled = true;
    fetchJSON('/api/docker/compose/down?project=' + encodeURIComponent(project), {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    }).then(function (d) {
      showNotice('项目 ' + project + ' 已下线（移除 ' + (d.count || 0) + ' 个容器）', 'ok');
      setTimeout(refreshData, 800);
    }).catch(function (e) {
      showNotice('项目下线失败：' + e.message, 'err');
    }).then(function () {
      setTimeout(function () { btn.disabled = false; }, 2500);
    });
  }

  function render() {
    var ids = {};
    items.forEach(function (c) { ids[c.id] = true; });
    cards.forEach(function (card, id) {
      if (!ids[id]) {
        if (card.root.parentNode) card.root.parentNode.removeChild(card.root);
        cards.delete(id);
        expanded.delete(id);
      }
    });

    var visible = visibleItems();
    var projects = {};
    visible.forEach(function (c) { projects[c.project || ''] = true; });
    groups.forEach(function (g, p) {
      if (!(p in projects)) {
        if (g.root.parentNode) g.root.parentNode.removeChild(g.root);
        groups.delete(p);
      }
    });

    if (!visible.length) {
      groups.forEach(function (g) {
        if (g.root.parentNode) g.root.parentNode.removeChild(g.root);
      });
      groups.clear();
      emptyEl.hidden = false;
      emptyEl.textContent = items.length ? '没有匹配的容器' : '未发现容器';
      listEl.appendChild(emptyEl);
      updateCount();
      return;
    }
    emptyEl.hidden = true;

    var order = Object.keys(projects).sort(function (a, b) {
      if (!a) return 1;
      if (!b) return -1;
      return a.localeCompare(b);
    });
    order.forEach(function (p) {
      var list = visible.filter(function (c) { return (c.project || '') === p; });
      var g = getGroup(p);
      g.host.textContent = '';
      if (p) {
        var running = list.filter(function (c) { return c.state === 'running'; }).length;
        g.kind.hidden = false;
        g.name.textContent = p;
        g.name.title = 'Compose 项目：' + p;
        g.sum.textContent = list.length + ' 个服务 · ' + running + ' 运行中';
        g.actions.hidden = !composeWrite;
        g.buttons.start.disabled = !composeWrite || running === list.length;
        g.buttons.stop.disabled = !composeWrite || running === 0;
        g.buttons.restart.disabled = !composeWrite || running === 0;
        // 下线会删除容器与网络，属破坏性操作，需开启危险操作开关。
        g.buttons.down.hidden = !composeUp;
        g.buttons.down.disabled = !composeUp;
      } else {
        g.kind.hidden = true;
        g.name.textContent = '独立容器';
        g.sum.textContent = list.length + ' 个';
        g.actions.hidden = true;
      }
      list.forEach(function (c) {
        var card = getCard(c);
        updateCard(card, c);
        g.host.appendChild(card.root);
      });
      listEl.appendChild(g.root);
    });
    updateCount();
  }

  function schedule() {
    clearTimeout(timer);
    if (!wsActive && !document.hidden) timer = setTimeout(load, 5000);
  }

  function renderHeader(d) {
    $('hostName').textContent = (d.host && d.host.name) || '--';
    $('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';
    $('uptime').textContent = fmtDur(d.uptime);
    updatedEl.textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    setLive(true);
  }

  function loadHeader() {
    fetchJSON('/api/stat').then(function (d) {
      if (!wsActive) renderHeader(d);
    }).catch(function () {
      if (!wsActive) setLive(false);
    });
  }

  function applyContainers(d) {
    items = d.items || [];
    items.sort(function (a, b) {
      var ra = rank(a.state);
      var rb = rank(b.state);
      if (ra !== rb) return ra - rb;
      return (a.name || '').localeCompare(b.name || '');
    });
    render();
  }

  function handleRealtime(msg) {
    if (!msg || !msg.data) return;
    if (msg.type === 'stat') {
      renderHeader(msg.data);
    } else if (msg.type === 'docker') {
      applyContainers(msg.data);
    } else if (msg.type === 'docker_error') {
      showNotice('无法获取容器列表：' + (msg.data.error || '未知错误'), 'err');
      if (!items.length) {
        emptyEl.hidden = false;
        emptyEl.textContent = 'Docker 暂时不可用';
        listEl.appendChild(emptyEl);
      }
    }
  }

  function startRealtime() {
    if (realtime) realtime.close();
    wsActive = false;
    realtime = GomonRealtime.connect({
      channels: 'stat,docker',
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

  function refreshData() {
    if (!wsActive || !realtime.send({ type: 'refresh' })) load();
  }

  function load() {
    if (wsActive) return;
    loadHeader();
    fetchJSON('/api/docker/containers').then(function (d) {
      if (!wsActive) applyContainers(d);
    }).catch(function (e) {
      showNotice('无法获取容器列表：' + e.message, 'err');
      if (!items.length) {
        emptyEl.hidden = false;
        emptyEl.textContent = 'Docker 暂时不可用';
        listEl.appendChild(emptyEl);
      }
    }).then(schedule);
  }

  filterEl.addEventListener('input', function () { render(); });
  onlyRunEl.addEventListener('change', function () { render(); });
  $('refresh').addEventListener('click', function () { refreshData(); });
  $('composeToggle').addEventListener('click', toggleComposeCard);
  $('composeDeploy').addEventListener('click', deployCompose);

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

  fetchJSON('/api/meta').then(function (d) {
    composeWrite = !!d.compose_write;
    composeUp = !!d.compose_up;
    $('composeToggle').hidden = !composeUp;
    render();
  }).catch(function () {
    /* 能力探测失败时保持只读，不展示项目操作 */
  });

  // toggleComposeCard 展开或收起 Compose 部署面板。
  function toggleComposeCard() {
    var show = composeCard.hidden;
    composeCard.hidden = !show;
    if (show && !composeChecked) loadComposeStatus();
  }

  // loadComposeStatus 探测本机 docker compose 是否可用。
  function loadComposeStatus() {
    composeChecked = true;
    fetchJSON('/api/docker/compose/status').then(function (d) {
      composeState.textContent = d.available ? 'docker compose 可用' : '未检测到 docker compose';
      composeState.className = 'stat' + (d.available ? '' : ' warn');
      $('composeDeploy').disabled = !d.available;
    }).catch(function (e) {
      composeState.textContent = '检测失败：' + e.message;
      composeState.className = 'stat warn';
    });
  }

  // deployCompose 提交 compose 内容或主机文件路径并部署项目。
  function deployCompose() {
    var project = $('composeProject').value.trim();
    if (!project) {
      showNotice('请填写项目名', 'err');
      return;
    }
    var body = {
      project: project,
      content: $('composeContent').value,
      file: $('composeFile').value.trim(),
      dir: $('composeDir').value.trim()
    };
    var btn = $('composeDeploy');
    btn.disabled = true;
    composeLog.hidden = false;
    composeLog.textContent = '部署中，请稍候…';
    fetchJSON('/api/docker/compose/deploy', {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon', 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    }).then(function (d) {
      composeLog.textContent = d.output || '部署完成';
      showNotice('项目 ' + project + ' 部署完成', 'ok');
      setTimeout(refreshData, 800);
    }).catch(function (e) {
      composeLog.textContent = '部署失败：' + e.message;
      showNotice('项目 ' + project + ' 部署失败：' + e.message, 'err');
    }).then(function () {
      btn.disabled = false;
    });
  }

  startRealtime();
})();
