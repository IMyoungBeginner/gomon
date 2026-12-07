// network.js：网络页逻辑。渲染公网 IP 与 NAT 类型、网卡、路由、DNS、ARP、
// 监听端口、TCP 状态与 socket/conntrack 统计，支持关键字过滤与协议筛选。
(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var statesEl = $('states');
  var bodyEl = $('listenBody');
  var ifaceBodyEl = $('ifaceBody');
  var routeBodyEl = $('routeBody');
  var arpBodyEl = $('arpBody');
  var filterEl = $('filter');
  var protoSeg = $('protoSeg');
  var routeSeg = $('routeSeg');
  var onlyExposedEl = $('onlyExposed');
  var connTotalEl = $('connTotal');
  var listenTotalEl = $('listenTotal');
  var exposedTotalEl = $('exposedTotal');
  var liveEl = $('live');
  var updatedEl = $('updated');

  var net = {
    ts: 0, listeners: [], tcp: [], total: 0,
    interfaces: [], routes: [], dns: { servers: [], search: [] }, arp: [],
    sockstat: {}, conntrack: {}, public_ips: [], nat: {}
  };
  var proto = '';
  var routeFamily = '';
  var realtime = null;
  var wsActive = false;
  var timer = null;

  var STATE_CLASS = {
    ESTABLISHED: 'ok',
    LISTEN: 'info',
    TIME_WAIT: 'warn',
    CLOSE_WAIT: 'warn',
    SYN_SENT: 'warn',
    SYN_RECV: 'warn'
  };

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

  function fmtUtil(v) {
    v = Number(v);
    if (!isFinite(v) || v < 0) return '--';
    return v.toFixed(1) + '%';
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

  function fetchJSON(url, opts) {
    return fetch(url, opts).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (body) {
        if (!res.ok) throw new Error((body && body.error) || ('HTTP ' + res.status));
        return body;
      });
    });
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

  function renderHeader(d) {
    $('hostName').textContent = (d.host && d.host.name) || '--';
    $('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';
    $('uptime').textContent = fmtDur(d.uptime);
    setLive(true);
  }

  function addrText(l) {
    if (l.proto.indexOf('6') > 0) return '[' + l.addr + ']:' + l.port;
    return l.addr + ':' + l.port;
  }

  function addCell(tr, text, cls) {
    var td = document.createElement('td');
    if (cls) td.className = cls;
    td.textContent = text;
    tr.appendChild(td);
    return td;
  }

  function stateTag(state) {
    var tag = document.createElement('span');
    tag.className = 'tag ' + (state === 'up' ? 'ok' : state === 'down' ? 'crit' : '');
    tag.textContent = state || 'unknown';
    return tag;
  }

  function renderStates() {
    statesEl.textContent = '';
    var tcp = net.tcp || [];
    connTotalEl.textContent = String(net.total || 0);
    if (!tcp.length) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = '暂无 TCP 连接';
      statesEl.appendChild(empty);
      return;
    }
    tcp.forEach(function (s) {
      var chip = document.createElement('span');
      chip.className = 'chip ' + (STATE_CLASS[s.name] || '');
      var name = document.createElement('span');
      name.textContent = s.name;
      var count = document.createElement('b');
      count.textContent = String(s.count);
      chip.appendChild(name);
      chip.appendChild(count);
      statesEl.appendChild(chip);
    });
  }

  function sumField(list, key) {
    var total = 0;
    (list || []).forEach(function (x) { total += Number(x[key]) || 0; });
    return total;
  }

  function fmtPublic(p) { return p.addr + ' (' + p.iface + ')'; }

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

  function renderPublic() {
    var list = net.public_ips || [];
    var v4 = list.filter(function (p) { return p.family !== 'ipv6'; });
    var v6 = list.filter(function (p) { return p.family === 'ipv6'; });
    $('publicCount').textContent = list.length ? list.length + ' 个' : '未发现';
    $('publicV4').textContent = v4.length ? v4.map(fmtPublic).join('  ') : '无';
    $('publicV6').textContent = v6.length ? v6.map(fmtPublic).join('  ') : '无';
    $('publicEmpty').hidden = list.length > 0;

    var nat = net.nat || {};
    $('natType').textContent = natLabel(nat);
    $('natMapped').textContent = nat.mapped_ip ? nat.mapped_ip + ':' + nat.mapped_port : '--';
    var note = '';
    if (!nat.enabled) {
      note = '未配置 STUN 服务器，已跳过 NAT 类型探测。';
    } else if (!nat.checked) {
      note = '正在进行 STUN 探测…';
    } else if (nat.error) {
      note = nat.error;
    } else if (nat.local_ip) {
      note = '本地 ' + nat.local_ip + '（' + (nat.iface || '--') + '）基于 STUN 映射行为判断，锥形 NAT 无法进一步区分全锥/受限/端口受限。';
    }
    $('natNote').textContent = note;
    $('natNote').hidden = !note;
  }

  function renderSummary() {    var ifaces = (net.interfaces || []).filter(function (f) { return !f.excluded; });
    if (ifaces.length) {
      $('rxErr').textContent = sumField(ifaces, 'rx_err') + ' / ' + sumField(ifaces, 'rx_drop');
      $('txErr').textContent = sumField(ifaces, 'tx_err') + ' / ' + sumField(ifaces, 'tx_drop');
    } else {
      $('rxErr').textContent = '--';
      $('txErr').textContent = '--';
    }

    var sock = net.sockstat || {};
    if (sock.sockets || sock.tcp_inuse || sock.udp_inuse) {
      $('sockUse').textContent = (sock.sockets || 0) + ' / ' + (sock.tcp_inuse || 0) + ' / ' + (sock.udp_inuse || 0);
    } else {
      $('sockUse').textContent = '--';
    }

    var ct = net.conntrack || {};
    if (ct.available) {
      $('conntrack').textContent = ct.count + ' / ' + ct.max + ' (' + Number(ct.pct || 0).toFixed(1) + '%)';
    } else {
      $('conntrack').textContent = '不可用';
    }
  }

  function renderInterfaces() {
    var rows = net.interfaces || [];
    $('ifaceCount').textContent = rows.length ? rows.length + ' 个网卡' : '--';
    ifaceBodyEl.textContent = '';
    if (!rows.length) {
      var tr = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 8;
      td.className = 'empty';
      td.textContent = '未发现网卡';
      tr.appendChild(td);
      ifaceBodyEl.appendChild(tr);
      return;
    }
    var frag = document.createDocumentFragment();
    rows.forEach(function (f) {
      var tr = document.createElement('tr');

      var nameTd = document.createElement('td');
      nameTd.className = 'name mono';
      nameTd.textContent = f.name;
      if (f.excluded) {
        var tag = document.createElement('span');
        tag.className = 'tag';
        tag.textContent = '排除';
        tag.style.marginLeft = '6px';
        nameTd.appendChild(tag);
      }
      tr.appendChild(nameTd);

      var stateTd = document.createElement('td');
      stateTd.appendChild(stateTag(f.state));
      tr.appendChild(stateTd);

      addCell(tr, '↓ ' + fmtRate(f.rx_rate) + '  ↑ ' + fmtRate(f.tx_rate), 'num');
      addCell(tr, '↓ ' + fmtRate(f.rx_peak) + '  ↑ ' + fmtRate(f.tx_peak), 'num');
      addCell(tr, fmtUtil(f.rx_util) + ' / ' + fmtUtil(f.tx_util), 'num');
      addCell(tr, f.mtu ? String(f.mtu) : '--', 'num mono');

      addCell(tr, f.mac || '--', 'mono');

      var addrTd = document.createElement('td');
      addrTd.className = 'mono addr-cell';
      var addrs = f.addrs || [];
      if (!addrs.length) {
        addrTd.textContent = '--';
      } else {
        addrs.forEach(function (a) {
          var line = document.createElement('div');
          line.textContent = (a.family === 'inet6' ? 'v6 ' : 'v4 ') + a.addr;
          addrTd.appendChild(line);
        });
      }
      tr.appendChild(addrTd);

      frag.appendChild(tr);
    });
    ifaceBodyEl.appendChild(frag);
  }

  function visibleRoutes() {
    return (net.routes || []).filter(function (r) {
      return !routeFamily || r.family === routeFamily;
    });
  }

  function renderRoutes() {
    var rows = visibleRoutes();
    routeBodyEl.textContent = '';
    if (!rows.length) {
      var tr = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 5;
      td.className = 'empty';
      td.textContent = '未发现路由';
      tr.appendChild(td);
      routeBodyEl.appendChild(tr);
      return;
    }
    var frag = document.createDocumentFragment();
    rows.forEach(function (r) {
      var tr = document.createElement('tr');
      addCell(tr, r.family === 'ipv6' ? 'IPv6' : 'IPv4', 'mono');

      var destTd = document.createElement('td');
      destTd.className = 'mono';
      destTd.textContent = r.destination || '--';
      if (r.default) {
        var tag = document.createElement('span');
        tag.className = 'tag exposed';
        tag.textContent = '默认';
        tag.style.marginLeft = '6px';
        destTd.appendChild(tag);
      }
      tr.appendChild(destTd);

      addCell(tr, r.gateway || '--', 'mono');
      addCell(tr, r.iface || '--', 'mono');
      addCell(tr, String(r.metric || 0), 'num');
      frag.appendChild(tr);
    });
    routeBodyEl.appendChild(frag);
  }

  function renderDNS() {
    var dns = net.dns || {};
    $('dnsSource').textContent = dns.source || '--';
    $('dnsServers').textContent = (dns.servers || []).join('  ') || '--';
    $('dnsSearch').textContent = (dns.search || []).join('  ') || '--';
  }

  function renderARP() {
    var rows = net.arp || [];
    arpBodyEl.textContent = '';
    if (!rows.length) {
      var tr = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 4;
      td.className = 'empty';
      td.textContent = '暂无邻居记录';
      tr.appendChild(td);
      arpBodyEl.appendChild(tr);
      return;
    }
    var frag = document.createDocumentFragment();
    rows.forEach(function (a) {
      var tr = document.createElement('tr');
      addCell(tr, a.ip || '--', 'mono');
      addCell(tr, a.mac || '--', 'mono');
      addCell(tr, a.iface || '--', 'mono');
      var stateTd = document.createElement('td');
      var tag = document.createElement('span');
      tag.className = 'tag ' + (a.state === 'reachable' ? 'ok' : a.state === 'permanent' ? 'exposed' : 'warn');
      tag.textContent = a.state || '--';
      stateTd.appendChild(tag);
      tr.appendChild(stateTd);
      frag.appendChild(tr);
    });
    arpBodyEl.appendChild(frag);
  }

  function visibleListeners() {
    var q = filterEl.value.trim().toLowerCase();
    var onlyExposed = onlyExposedEl.checked;
    return (net.listeners || []).filter(function (l) {
      if (onlyExposed && !l.exposed) return false;
      if (proto && l.proto.indexOf(proto) !== 0) return false;
      if (!q) return true;
      var text = (l.addr + ' ' + l.port + ' ' + (l.process || '') + ' ' + (l.user || '') + ' ' + l.proto).toLowerCase();
      return text.indexOf(q) >= 0;
    });
  }

  function renderTable() {
    var rows = visibleListeners();
    bodyEl.textContent = '';
    if (!rows.length) {
      var tr = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 6;
      td.className = 'empty';
      td.textContent = (net.listeners || []).length ? '没有匹配的监听端口' : '未发现监听端口';
      tr.appendChild(td);
      bodyEl.appendChild(tr);
      return;
    }
    var frag = document.createDocumentFragment();
    rows.forEach(function (l) {
      var tr = document.createElement('tr');

      var protoTd = document.createElement('td');
      var protoTag = document.createElement('span');
      protoTag.className = 'mono';
      protoTag.textContent = l.proto;
      protoTd.appendChild(protoTag);
      tr.appendChild(protoTd);

      var addrTd = document.createElement('td');
      addrTd.className = 'mono';
      addrTd.textContent = addrText(l);
      tr.appendChild(addrTd);

      var portTd = document.createElement('td');
      portTd.className = 'num mono';
      portTd.textContent = String(l.port);
      tr.appendChild(portTd);

      var procTd = document.createElement('td');
      procTd.className = 'name';
      procTd.textContent = l.process ? l.process + ' (' + l.pid + ')' : '未知';
      tr.appendChild(procTd);

      var userTd = document.createElement('td');
      userTd.textContent = l.user || '--';
      tr.appendChild(userTd);

      var scopeTd = document.createElement('td');
      var tag = document.createElement('span');
      tag.className = 'tag ' + (l.exposed ? 'exposed' : 'local');
      tag.textContent = l.exposed ? '对外' : '本机';
      scopeTd.appendChild(tag);
      tr.appendChild(scopeTd);

      frag.appendChild(tr);
    });
    bodyEl.appendChild(frag);
  }

  function renderAll() {
    renderPublic();
    renderStates();
    renderSummary();
    renderInterfaces();
    renderRoutes();
    renderDNS();
    renderARP();
    renderTable();
    var list = net.listeners || [];
    listenTotalEl.textContent = String(list.length);
    exposedTotalEl.textContent = String(list.filter(function (l) { return l.exposed; }).length);
    updatedEl.textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
  }

  function applyNet(d) {
    if (d) net = d;
    renderAll();
    setLive(true);
  }

  function schedule() {
    clearTimeout(timer);
    if (!wsActive && !document.hidden) timer = setTimeout(load, 5000);
  }

  // loadStat 只用于补齐顶栏主机信息，指标请求统走 /api/net。
  function loadStat() {
    fetchJSON('/api/stat').then(function (d) {
      if (!wsActive) renderHeader(d);
    }).catch(function () {
      /* 保留上一次数据 */
    });
  }

  function load() {
    if (wsActive) return;
    fetchJSON('/api/net').then(function (d) {
      if (!wsActive) applyNet(d);
    }).catch(function () {
      if (!wsActive) setLive(false);
    }).then(schedule);
  }

  function refreshData() {
    if (!wsActive || !realtime.send({ type: 'refresh' })) load();
  }

  function handleRealtime(msg) {
    if (!msg || !msg.data) return;
    if (msg.type === 'stat') renderHeader(msg.data);
    else if (msg.type === 'net') applyNet(msg.data);
  }

  function startRealtime() {
    if (realtime) realtime.close();
    wsActive = false;
    realtime = GomonRealtime.connect({
      channels: 'stat,net',
      onOpen: function () {
        wsActive = true;
        clearTimeout(timer);
      },
      onMessage: handleRealtime,
      onClose: function () {
        wsActive = false;
        setLive(false);
        loadStat();
        load();
      }
    });
  }

  filterEl.addEventListener('input', renderTable);
  onlyExposedEl.addEventListener('change', renderTable);
  $('refresh').addEventListener('click', refreshData);
  protoSeg.addEventListener('click', function (e) {
    var btn = e.target.closest('button[data-proto]');
    if (!btn) return;
    proto = btn.getAttribute('data-proto');
    Array.prototype.forEach.call(protoSeg.children, function (b) {
      b.classList.toggle('on', b === btn);
    });
    renderTable();
  });
  routeSeg.addEventListener('click', function (e) {
    var btn = e.target.closest('button[data-family]');
    if (!btn) return;
    routeFamily = btn.getAttribute('data-family');
    Array.prototype.forEach.call(routeSeg.children, function (b) {
      b.classList.toggle('on', b === btn);
    });
    renderRoutes();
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

  loadStat();
  startRealtime();
})();
