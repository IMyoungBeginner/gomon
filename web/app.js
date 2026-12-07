// app.js：概览页逻辑。拉取并渲染健康评分、CPU/内存/负载/网络曲线、磁盘与服务列表、
// 进程表格（含排序、过滤与详情弹窗），优先用 WebSocket 实时更新，断线时回退轮询。
(function () {
  'use strict';

  var HIST = 60; // 保留最近 60 个采样点
  var hist = { cpu: [], mem: [], load: [], rx: [], tx: [] };
  var $ = function (id) { return document.getElementById(id); };

  var statTimer = null;
  var procTimer = null;
  var serviceTimer = null;
  var intervalMs = 5000;
  var sortBy = 'cpu';
  var procItems = [];
  var realtime = null;
  var wsActive = false;
  var canKillProc = false;
  var procModalOpen = false;
  var toastTimer = null;
  var lastNetMax = 1024;
  var lastLoadMax = 1;

  function clampPct(v) {
    v = Number(v) || 0;
    return v < 0 ? 0 : v > 100 ? 100 : v;
  }

  function heat(v, warn, crit) {
    v = Number(v) || 0;
    if (v >= crit) return 'crit';
    if (v >= warn) return 'warn';
    return '';
  }

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n <= 0) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    var i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    var digits = n >= 100 ? 0 : n >= 10 ? 1 : 2;
    return n.toFixed(digits) + ' ' + units[i];
  }

  function fmtRate(n) { return fmtBytes(n) + '/s'; }

  function natLabel(nat) {
    if (!nat || !nat.enabled) return '未启用';
    if (!nat.checked) return '探测中…';
    switch (nat.type) {
      case 'none': return '无 NAT';
      case 'cone': return '锥形 NAT（NAT1-3）';
      case 'symmetric': return '对称 NAT（NAT4）';
      default: return '未知';
    }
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

  function push(key, v) {
    var a = hist[key];
    a.push(Number(v) || 0);
    if (a.length > HIST) a.shift();
  }

  function drawChart(canvas, series, max) {
    if (!canvas) return;
    var dpr = window.devicePixelRatio || 1;
    var w = canvas.clientWidth || 320;
    var h = canvas.clientHeight || 72;
    var pw = Math.round(w * dpr);
    var ph = Math.round(h * dpr);
    if (canvas.width !== pw || canvas.height !== ph) {
      canvas.width = pw;
      canvas.height = ph;
    }
    var ctx = canvas.getContext('2d');
    if (!ctx) return;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);

    ctx.strokeStyle = 'rgba(255,255,255,0.05)';
    ctx.lineWidth = 1;
    for (var g = 1; g < 4; g++) {
      var gy = Math.round(h * g / 4) + 0.5;
      ctx.beginPath();
      ctx.moveTo(0, gy);
      ctx.lineTo(w, gy);
      ctx.stroke();
    }

    max = Math.max(Number(max) || 0, 1);

    series.forEach(function (s) {
      var data = s.data;
      if (data.length < 2) return;
      // 数据不足 60 点时横向铺满，避免曲线挤在右侧看不见
      var stepX = data.length >= HIST ? w / (HIST - 1) : w / (data.length - 1);
      var pts = data.map(function (v, i) {
        var x = i * stepX;
        var y = h - 3 - (Math.min(v, max) / max) * (h - 6);
        return [x, y];
      });

      var grad = ctx.createLinearGradient(0, 0, 0, h);
      grad.addColorStop(0, s.fill);
      grad.addColorStop(1, 'rgba(0,0,0,0)');
      ctx.beginPath();
      ctx.moveTo(pts[0][0], h);
      for (var i = 0; i < pts.length; i++) ctx.lineTo(pts[i][0], pts[i][1]);
      ctx.lineTo(pts[pts.length - 1][0], h);
      ctx.closePath();
      ctx.fillStyle = grad;
      ctx.fill();

      ctx.beginPath();
      for (var j = 0; j < pts.length; j++) {
        if (j === 0) ctx.moveTo(pts[j][0], pts[j][1]);
        else ctx.lineTo(pts[j][0], pts[j][1]);
      }
      ctx.strokeStyle = s.color;
      ctx.lineWidth = 1.6;
      ctx.lineJoin = 'round';
      ctx.stroke();

      var last = pts[pts.length - 1];
      ctx.beginPath();
      ctx.arc(last[0], last[1], 2.2, 0, Math.PI * 2);
      ctx.fillStyle = s.color;
      ctx.fill();
    });
  }

  function renderCores(cores) {
    var box = $('cores');
    if (!box) return;
    if (cores.length !== box.childElementCount) {
      box.textContent = '';
      var frag = document.createDocumentFragment();
      cores.forEach(function (_, i) {
        var row = document.createElement('div');
        row.className = 'core';
        var label = document.createElement('span');
        label.textContent = String(i);
        var bar = document.createElement('div');
        bar.className = 'core-bar';
        var fill = document.createElement('i');
        bar.appendChild(fill);
        row.appendChild(label);
        row.appendChild(bar);
        frag.appendChild(row);
      });
      box.appendChild(frag);
    }
    cores.forEach(function (v, i) {
      var row = box.children[i];
      if (!row) return;
      var fill = row.querySelector('i');
      if (!fill) return;
      var p = clampPct(v);
      fill.style.width = p + '%';
      fill.className = heat(p, 75, 90);
      row.title = 'CPU' + i + ' ' + p.toFixed(1) + '%';
    });
  }

  function renderDisks(disks) {
    var box = $('disks');
    if (!box) return;
    box.textContent = '';
    if (!disks.length) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = '未发现真实块设备挂载点';
      box.appendChild(empty);
      return;
    }
    var frag = document.createDocumentFragment();
    disks.forEach(function (d) {
      var item = document.createElement('div');
      item.className = 'disk';

      var top = document.createElement('div');
      top.className = 'disk-top';
      var name = document.createElement('span');
      name.className = 'disk-name';
      name.textContent = d.mount;
      var pct = document.createElement('span');
      pct.className = 'disk-pct ' + heat(d.pct, 80, 90);
      pct.textContent = Number(d.pct).toFixed(1) + '%';
      top.appendChild(name);
      top.appendChild(pct);

      var bar = document.createElement('div');
      bar.className = 'bar';
      var fill = document.createElement('i');
      fill.className = heat(d.pct, 80, 90);
      fill.style.width = clampPct(d.pct) + '%';
      bar.appendChild(fill);

      var meta = document.createElement('div');
      meta.className = 'disk-meta';
      meta.textContent = fmtBytes(d.used) + ' / ' + fmtBytes(d.total) +
        ' · 可用 ' + fmtBytes(d.avail) + ' · ' + d.fstype + ' · ' + d.device;
      if (Number(d.inodes_total) > 0) {
        meta.textContent += ' · inode ' + Number(d.inodes_pct || 0).toFixed(1) + '%';
      }

      var io = document.createElement('div');
      io.className = 'disk-meta';
      io.textContent = '读 ' + fmtRate(d.read_rate) + ' · 写 ' + fmtRate(d.write_rate) +
        ' · IOPS ' + Number(d.read_iops || 0).toFixed(0) + '/' + Number(d.write_iops || 0).toFixed(0) +
        ' · 繁忙 ' + Number(d.util || 0).toFixed(1) + '%';

      item.appendChild(top);
      item.appendChild(bar);
      item.appendChild(meta);
      item.appendChild(io);
      frag.appendChild(item);
    });
    box.appendChild(frag);
  }

  function renderIfaces(ifaces) {
    var box = $('ifaces');
    if (!box) return;
    box.textContent = '';
    // 过滤虚拟网桥/容器网卡与零流量接口，按累计流量排序
    var VIRTUAL = /^(veth|virbr|br-|docker|cni|flannel|kube|lxc|dummy)/;
    var names = Object.keys(ifaces).filter(function (n) {
      if (VIRTUAL.test(n)) return false;
      var f = ifaces[n];
      return (Number(f.rx_total) || 0) + (Number(f.tx_total) || 0) > 0;
    }).sort(function (a, b) {
      var fa = ifaces[a], fb = ifaces[b];
      return (fb.rx_total + fb.tx_total) - (fa.rx_total + fa.tx_total);
    });
    names.slice(0, 4).forEach(function (n) {
      var el = document.createElement('div');
      el.className = 'iface';
      var name = document.createElement('span');
      name.textContent = n;
      var rate = document.createElement('span');
      rate.textContent = '↓ ' + fmtRate(ifaces[n].rx_rate) + '  ↑ ' + fmtRate(ifaces[n].tx_rate);
      if (Number(ifaces[n].rx_err) + Number(ifaces[n].tx_err) > 0) {
        rate.textContent += '  错误 ' + (Number(ifaces[n].rx_err) + Number(ifaces[n].tx_err));
        rate.className = 'crit';
      }
      el.appendChild(name);
      el.appendChild(rate);
      box.appendChild(el);
    });
  }

  function renderStat(d) {
    $('hostName').textContent = (d.host && d.host.name) || '--';
    $('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';

    var cpu = clampPct(d.cpu ? d.cpu.pct : 0);
    $('cpuPct').textContent = cpu.toFixed(1) + '%';
    $('cpuPct').className = 'stat ' + heat(cpu, 75, 90);
    push('cpu', cpu);
    drawChart($('cpuChart'), [{ data: hist.cpu, color: '#4f9cff', fill: 'rgba(79,156,255,0.22)' }], 100);
    renderCores((d.cpu && d.cpu.cores) || []);

    var mem = clampPct(d.mem ? d.mem.pct : 0);
    $('memPct').textContent = mem.toFixed(1) + '%';
    $('memPct').className = 'stat ' + heat(mem, 80, 92);
    push('mem', mem);
    drawChart($('memChart'), [{ data: hist.mem, color: '#a371f7', fill: 'rgba(163,113,247,0.2)' }], 100);
    $('memUsed').textContent = fmtBytes(d.mem.used);
    $('memAvail').textContent = fmtBytes(d.mem.available);
    $('memCached').textContent = fmtBytes(d.mem.cached);
    if (d.mem.swap_total > 0) {
      $('swapRow').hidden = false;
      $('swapUsed').textContent = fmtBytes(d.mem.swap_used) + ' / ' + fmtBytes(d.mem.swap_total);
    } else {
      $('swapRow').hidden = true;
    }

    var load = d.load || [0, 0, 0];
    var cores = Math.max(1, (d.cpu && d.cpu.cores) ? d.cpu.cores.length : 1);
    $('load1').textContent = Number(load[0]).toFixed(2);
    $('load1v').textContent = Number(load[0]).toFixed(2);
    $('load5v').textContent = Number(load[1]).toFixed(2);
    $('load15v').textContent = Number(load[2]).toFixed(2);
    $('tasks').textContent = d.tasks ? (d.tasks.running + ' / ' + d.tasks.total) : '--';
    push('load', load[0]);
    lastLoadMax = Math.max.apply(null, [cores, 1].concat(hist.load));
    drawChart($('loadChart'), [{ data: hist.load, color: '#3fb950', fill: 'rgba(63,185,80,0.18)' }], lastLoadMax);

    var net = d.net || {};
    var rx = Number(net.rx_rate) || 0;
    var tx = Number(net.tx_rate) || 0;
    $('netRate').textContent = '↓ ' + fmtRate(rx);
    $('rxRate').textContent = fmtRate(rx);
    $('txRate').textContent = fmtRate(tx);
    $('netTotal').textContent = fmtBytes(net.rx_total) + ' / ' + fmtBytes(net.tx_total);
    var pub = net.public_ips || [];
    $('publicIP').textContent = pub.length
      ? pub.map(function (p) { return p.addr + ' (' + p.iface + ')'; }).join('  ')
      : '无';
    $('natType').textContent = natLabel(net.nat);
    push('rx', rx);
    push('tx', tx);
    lastNetMax = Math.max.apply(null, [1024].concat(hist.rx, hist.tx));
    drawChart($('netChart'), [
      { data: hist.rx, color: '#4f9cff', fill: 'rgba(79,156,255,0.18)' },
      { data: hist.tx, color: '#f0883e', fill: 'rgba(240,136,62,0.14)' }
    ], lastNetMax);
    renderIfaces(net.ifaces || {});

    $('uptime').textContent = fmtDur(d.uptime);
    $('updated').textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    $('diskCount').textContent = ((d.disks && d.disks.length) || 0) + ' 个挂载点';
    renderDisks(d.disks || []);
  }

  function renderHealth(d) {
    var card = $('healthCard');
    if (!card) return;
    var ring = $('healthRing');
    var gradeEl = $('healthGrade');
    var list = $('healthList');
    var scoreEl = $('healthScore');
    var countEl = $('healthIssueCount');
    list.textContent = '';

    if (!d || !d.ready) {
      card.classList.remove('lv-notice', 'lv-risk', 'lv-critical');
      gradeEl.textContent = '评估中…';
      gradeEl.className = 'health-grade';
      scoreEl.textContent = '--';
      countEl.textContent = '';
      ring.style.setProperty('--p', '0');
      return;
    }

    var score = Math.max(0, Math.min(100, Number(d.score) || 0));
    var grade = d.grade || 'healthy';
    card.classList.remove('lv-notice', 'lv-risk', 'lv-critical');
    if (grade === 'notice' || grade === 'risk' || grade === 'critical') {
      card.classList.add('lv-' + grade);
    }
    scoreEl.textContent = score;
    gradeEl.textContent = d.grade_text || '评估中';
    gradeEl.className = 'health-grade' + (grade === 'healthy' ? '' : ' lv-' + grade);
    ring.style.setProperty('--p', String(score));

    var issues = (d.checks || []).filter(function (c) {
      return c.level === 'crit' || c.level === 'warn';
    });
    countEl.textContent = issues.length ? issues.length + ' 项待处理' : '全部正常';
    if (!issues.length) {
      var ok = document.createElement('li');
      ok.className = 'health-item ok';
      var okDot = document.createElement('i');
      var okBody = document.createElement('b');
      okBody.textContent = '未发现明显异常';
      ok.appendChild(okDot);
      ok.appendChild(okBody);
      list.appendChild(ok);
      return;
    }

    issues.slice(0, 4).forEach(function (c) {
      var li = document.createElement('li');
      li.className = 'health-item ' + c.level;
      var dot = document.createElement('i');
      var body = document.createElement('div');
      var title = document.createElement('b');
      title.textContent = c.title + (c.value ? ' ' + c.value : '');
      body.appendChild(title);
      if (c.detail) {
        var detail = document.createElement('span');
        detail.textContent = c.detail;
        body.appendChild(detail);
      }
      if (c.advice) {
        var advice = document.createElement('em');
        advice.textContent = '建议：' + c.advice;
        body.appendChild(advice);
      }
      li.appendChild(dot);
      li.appendChild(body);
      list.appendChild(li);
    });
    if (issues.length > 4) {
      var more = document.createElement('li');
      more.className = 'health-item ok';
      more.textContent = '另有 ' + (issues.length - 4) + ' 项异常，执行 gomon --diagnose 查看完整报告';
      list.appendChild(more);
    }
  }

  function loadHealth() {
    fetch('/api/health', { cache: 'no-store' }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (body) {
        if (!res.ok && res.status !== 503) throw new Error('HTTP ' + res.status);
        return body;
      });
    }).then(renderHealth).catch(function () {
      var card = $('healthCard');
      if (card) card.classList.remove('lv-notice', 'lv-risk', 'lv-critical');
      $('healthGrade').textContent = '评估不可用';
      $('healthScore').textContent = '--';
    });
  }

  function renderServices(list) {
    var card = $('svcCard');
    var box = $('svcList');
    if (!card || !box) return;
    list = list || [];
    if (!list.length) {
      card.hidden = true;
      return;
    }
    card.hidden = false;
    var running = list.filter(function (s) { return s.active === 'active'; }).length;
    $('svcSummary').textContent = running + '/' + list.length + ' 运行中';
    $('svcSummary').className = 'stat' + (running === list.length ? '' : ' warn');

    box.textContent = '';
    var frag = document.createDocumentFragment();
    list.forEach(function (s) {
      var row = document.createElement('div');
      row.className = 'svc';

      var dot = document.createElement('span');
      dot.className = 'dot ' + (s.active === 'active' ? 'running' : s.active === 'failed' ? 'failed' : 'inactive');

      var name = document.createElement('span');
      name.className = 'svc-name';
      name.textContent = s.name;

      var desc = document.createElement('span');
      desc.className = 'svc-desc';
      desc.textContent = s.description || '';

      var state = document.createElement('span');
      state.className = 'svc-state ' + (s.active || '');
      state.textContent = s.sub || s.active || '--';

      var extra = document.createElement('span');
      extra.className = 'svc-extra';
      var parts = [];
      if (s.memory) parts.push(fmtBytes(s.memory));
      if (s.restarts > 0) parts.push('重启 ' + s.restarts);
      if (s.since) parts.push('自 ' + new Date(s.since * 1000).toLocaleString('zh-CN', { hour12: false }));
      extra.textContent = parts.join(' · ');

      row.appendChild(dot);
      row.appendChild(name);
      row.appendChild(desc);
      row.appendChild(state);
      row.appendChild(extra);
      frag.appendChild(row);
    });
    box.appendChild(frag);
  }

  function renderProcs() {
    var body = $('procBody');
    if (!body) return;
    var q = $('filter').value.trim().toLowerCase();
    var items = procItems.filter(function (p) {
      if (!q) return true;
      return (p.name + ' ' + p.user + ' ' + p.cmd + ' ' + (p.wait_chan || '') + ' ' + (p.stuck_reason || '')).toLowerCase().indexOf(q) >= 0;
    });

    body.textContent = '';
    if (!items.length) {
      var tr = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 10;
      td.className = 'empty';
      td.textContent = procItems.length ? '没有匹配的进程' : '暂无数据';
      tr.appendChild(td);
      body.appendChild(tr);
      return;
    }

    var frag = document.createDocumentFragment();
    items.forEach(function (p) {
      var tr = document.createElement('tr');
      if (p.stuck) tr.classList.add('stuck');

      var cells = [
        String(p.pid),
        p.user,
        p.name,
        Number(p.cpu).toFixed(1),
        Number(p.mem).toFixed(1),
        fmtBytes(p.rss),
        String(p.threads),
        p.state
      ];
      cells.forEach(function (v, i) {
        var td = document.createElement('td');
        td.textContent = v;
        if (i === 2) td.className = 'name';
        else if (i >= 3 && i <= 6) td.className = 'num';
        if (i === 3 && Number(p.cpu) >= 50) td.classList.add('crit');
        if (i === 4 && Number(p.mem) >= 20) td.classList.add('crit');
        if (i === 7 && p.state === 'D') td.classList.add('warn');
        tr.appendChild(td);
      });

      // 等待点：显示内核等待符号，D 状态时提示已持续时长。
      var wc = document.createElement('td');
      wc.className = 'wait-chan';
      if (p.stuck) {
        wc.classList.add('stuck');
        wc.textContent = p.wait_chan || '未知';
        wc.title = p.stuck_reason || '疑似卡死';
      } else if (p.wait_chan) {
        wc.textContent = p.wait_chan;
        if (p.state === 'D') wc.title = '已持续 ' + fmtDur(p.state_seconds || 0);
      } else {
        wc.textContent = '--';
      }
      tr.appendChild(wc);

      // 操作列：卡死进程优先提示，其余按开关状态提供终止按钮。
      var act = document.createElement('td');
      act.className = 'act';
      if (p.stuck) {
        var tip = document.createElement('span');
        tip.className = 'stuck-tip';
        tip.textContent = '疑似卡死';
        tip.title = p.stuck_reason || '疑似卡死';
        act.appendChild(tip);
      }
      if (canKillProc) {
        var kill = document.createElement('button');
        kill.type = 'button';
        kill.className = 'btn sm danger';
        kill.textContent = '终止';
        kill.setAttribute('data-kill', String(p.pid));
        kill.setAttribute('data-name', p.name || String(p.pid));
        act.appendChild(kill);
      }
      tr.appendChild(act);

      tr.title = p.cmd;
      tr.setAttribute('data-pid', String(p.pid));
      frag.appendChild(tr);
    });
    body.appendChild(frag);
  }

  // killProc 调用终止接口，失败时在提示条中说明原因。
  function killProc(pid, name, action) {
    var body = new URLSearchParams();
    body.set('pid', String(pid));
    body.set('action', action);
    return fetch('/api/proc/kill', {
      method: 'POST',
      cache: 'no-store',
      headers: {
        'Content-Type': 'application/x-www-form-urlencoded',
        'X-Requested-With': 'gomon',
        Accept: 'application/json'
      },
      body: body.toString()
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        return data;
      });
    }).then(function () {
      toast((action === 'kill' ? '已强制终止' : '已发送终止信号') + '：' + name);
      loadProcs();
      if (procModalOpen) openProcDetail(pid);
    }).catch(function (err) {
      toast('终止失败：' + (err && err.message ? err.message : '未知错误'));
    });
  }

  function toast(msg) {
    var el = $('toast');
    if (!el) {
      el = document.createElement('div');
      el.id = 'toast';
      el.className = 'toast';
      document.body.appendChild(el);
    }
    el.textContent = msg;
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () {
      el.classList.remove('show');
    }, 4000);
  }

  function closeProcDetail() {
    var modal = $('procModal');
    if (modal) modal.hidden = true;
    procModalOpen = false;
  }

  function openProcDetail(pid) {
    var modal = $('procModal');
    var body = $('pdBody');
    if (!modal || !body) return;
    procModalOpen = true;

    body.textContent = '';
    var loading = document.createElement('div');
    loading.className = 'empty';
    loading.textContent = '加载中…';
    body.appendChild(loading);
    modal.hidden = false;

    fetchJSON('/api/proc?pid=' + encodeURIComponent(pid)).then(function (d) {
      $('pdTitle').textContent = '进程详情 · ' + (d.name || '') + ' (' + d.pid + ')';
      var rows = [
        ['父进程', d.ppid],
        ['用户', d.user],
        ['状态', d.state],
        ['等待点', d.wait_chan || '--'],
        ['状态持续', d.state_seconds ? fmtDur(d.state_seconds) : '--'],
        ['卡死判定', d.stuck ? (d.stuck_reason || '疑似卡死') : '正常'],
        ['等待锁持有者', d.blocked_by && d.blocked_by.length ? d.blocked_by.join(', ') : '--'],
        ['CPU', Number(d.cpu).toFixed(1) + '%'],
        ['内存', Number(d.mem).toFixed(1) + '%'],
        ['物理内存', fmtBytes(d.rss)],
        ['虚拟内存', fmtBytes(d.vm_size)],
        ['Swap', fmtBytes(d.swap)],
        ['线程', d.threads],
        ['文件描述符', d.fds],
        ['启动时间', d.started ? new Date(d.started * 1000).toLocaleString('zh-CN', { hour12: false }) : '--'],
        ['运行时长', d.uptime_seconds ? fmtDur(d.uptime_seconds) : '--'],
        ['可执行文件', d.exe || '--'],
        ['工作目录', d.cwd || '--'],
        ['读取总量', fmtBytes(d.read_bytes)],
        ['写入总量', fmtBytes(d.write_bytes)],
        ['cgroup', d.cgroup || '--', true],
        ['命令行', d.cmd || '--', true]
      ];
      body.textContent = '';
      var frag = document.createDocumentFragment();
      rows.forEach(function (r) {
        var item = document.createElement('div');
        item.className = 'pd-item' + (r[2] ? ' full' : '');
        var label = document.createElement('span');
        label.textContent = r[0];
        var val = document.createElement('b');
        val.textContent = String(r[1]);
        item.appendChild(label);
        item.appendChild(val);
        frag.appendChild(item);
      });
      body.appendChild(frag);
    }).catch(function (err) {
      body.textContent = '';
      var fail = document.createElement('div');
      fail.className = 'empty';
      fail.textContent = '读取失败：' + (err && err.message ? err.message : '进程可能已退出');
      body.appendChild(fail);
    });
  }

  function setLive(ok) {
    var pulse = $('pulse');
    var badge = $('live');
    if (ok) {
      pulse.classList.add('live');
      badge.textContent = '实时';
      badge.className = 'badge live';
    } else {
      pulse.classList.remove('live');
      badge.textContent = '已断开';
      badge.className = 'badge err';
    }
  }

  function fetchJSON(url) {
    return fetch(url, { cache: 'no-store', headers: { Accept: 'application/json' } })
      .then(function (res) {
        if (!res.ok) throw new Error(String(res.status));
        return res.json();
      });
  }

  function tick() {
    if (wsActive) return;
    fetchJSON('/api/stat').then(function (d) {
      if (wsActive) return;
      if (d.interval) intervalMs = Math.max(2, Number(d.interval)) * 1000;
      renderStat(d);
      loadHealth();
      setLive(true);
    }).catch(function () {
      if (!wsActive) setLive(false);
    }).then(scheduleStat);
  }

  function loadProcs() {
    if (wsActive) return;
    fetchJSON('/api/procs?sort=' + encodeURIComponent(sortBy) + '&limit=50').then(function (d) {
      if (wsActive) return;
      procItems = d.items || [];
      renderProcs();
    }).catch(function () {
      /* 保留上一次数据 */
    }).then(scheduleProcs);
  }

  function loadServices() {
    if (wsActive) return;
    fetchJSON('/api/services').then(function (d) {
      if (wsActive) return;
      renderServices(d.items || []);
    }).catch(function () {
      /* 保留上一次数据 */
    }).then(scheduleServices);
  }

  function scheduleServices() {
    clearTimeout(serviceTimer);
    if (!wsActive && !document.hidden) serviceTimer = setTimeout(loadServices, 15000);
  }

  function scheduleStat() {
    clearTimeout(statTimer);
    if (!wsActive && !document.hidden) statTimer = setTimeout(tick, intervalMs);
  }

  function scheduleProcs() {
    clearTimeout(procTimer);
    if (!wsActive && !document.hidden) procTimer = setTimeout(loadProcs, Math.max(intervalMs, 10000));
  }

  function handleRealtime(msg) {
    if (!msg || !msg.data) return;
    if (msg.type === 'stat') {
      if (msg.data.interval) intervalMs = Math.max(2, Number(msg.data.interval)) * 1000;
      renderStat(msg.data);
      loadHealth();
      setLive(true);
    } else if (msg.type === 'procs') {
      procItems = msg.data.items || [];
      renderProcs();
    } else if (msg.type === 'services') {
      renderServices(msg.data.items || []);
    }
  }

  function startRealtime() {
    if (realtime) realtime.close();
    wsActive = false;
    realtime = GomonRealtime.connect({
      channels: 'stat,procs,services',
      onOpen: function () {
        wsActive = true;
        clearTimeout(statTimer);
        clearTimeout(procTimer);
        clearTimeout(serviceTimer);
      },
      onMessage: handleRealtime,
      onClose: function () {
        wsActive = false;
        setLive(false);
        tick();
        loadProcs();
        loadServices();
      }
    });
  }

  function redraw() {
    drawChart($('cpuChart'), [{ data: hist.cpu, color: '#4f9cff', fill: 'rgba(79,156,255,0.22)' }], 100);
    drawChart($('memChart'), [{ data: hist.mem, color: '#a371f7', fill: 'rgba(163,113,247,0.2)' }], 100);
    drawChart($('loadChart'), [{ data: hist.load, color: '#3fb950', fill: 'rgba(63,185,80,0.18)' }], lastLoadMax);
    drawChart($('netChart'), [
      { data: hist.rx, color: '#4f9cff', fill: 'rgba(79,156,255,0.18)' },
      { data: hist.tx, color: '#f0883e', fill: 'rgba(240,136,62,0.14)' }
    ], lastNetMax);
  }

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) {
      clearTimeout(statTimer);
      clearTimeout(procTimer);
      clearTimeout(serviceTimer);
      if (realtime) realtime.close();
      realtime = null;
      wsActive = false;
    } else {
      startRealtime();
    }
  });

  var filter = $('filter');
  if (filter) filter.addEventListener('input', renderProcs);

  var procBody = $('procBody');
  if (procBody) {
    procBody.addEventListener('click', function (e) {
      // 终止按钮优先处理，避免同时触发详情打开。
      var killBtn = e.target.closest('button[data-kill]');
      if (killBtn) {
        e.stopPropagation();
        var pid = killBtn.getAttribute('data-kill');
        var name = killBtn.getAttribute('data-name') || pid;
        if (!window.confirm('确定要终止进程 ' + name + '（PID ' + pid + '）吗？')) return;
        killProc(pid, name, 'term');
        return;
      }
      var tr = e.target.closest('tr[data-pid]');
      if (tr) openProcDetail(tr.getAttribute('data-pid'));
    });
  }
  var pdClose = $('pdClose');
  if (pdClose) pdClose.addEventListener('click', closeProcDetail);
  var procModal = $('procModal');
  if (procModal) {
    procModal.addEventListener('click', function (e) {
      if (e.target === procModal) closeProcDetail();
    });
  }
  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') closeProcDetail();
  });

  var seg = $('sortSeg');
  if (seg) {
    seg.addEventListener('click', function (e) {
      var btn = e.target.closest('button[data-sort]');
      if (!btn) return;
      sortBy = btn.getAttribute('data-sort');
      Array.prototype.forEach.call(seg.children, function (b) {
        b.classList.toggle('on', b === btn);
      });
      if (!wsActive || !realtime.send({ type: 'procs', sort: sortBy, limit: 50 })) {
        loadProcs();
      }
    });
  }

  var resizeTimer = null;
  window.addEventListener('resize', function () {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(redraw, 120);
  });

  loadHealth();
  // 读取服务端能力位：未开启进程终止开关时不显示终止按钮。
  fetchJSON('/api/meta').then(function (d) {
    canKillProc = !!d.proc_kill;
    renderProcs();
  }).catch(function () {
    canKillProc = false;
  });
  startRealtime();
})();
