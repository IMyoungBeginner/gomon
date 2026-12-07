// easytier.js：EasyTier 组网页逻辑。渲染本机节点、流量统计、组网对端与路由表，
// 并支持连接器的添加与移除，通过轮询保持数据新鲜。
(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var peersBodyEl = $('etPeers');
  var routesBodyEl = $('etRoutes');
  var connsBodyEl = $('etConns');
  var noticeEl = $('etNotice');
  var connURLEl = $('etConnURL');
  var updatedEl = $('updated');
  var liveEl = $('live');
  var configToggleEl = $('etConfigToggle');
  var configEditorEl = $('etConfigEditor');
  var configContentEl = $('etConfigContent');
  var configSecretEl = $('etConfigSecret');
  var configSaveEl = $('etConfigSave');
  var configPathEl = $('etConfigPath');
  var configModifiedEl = $('etConfigModified');

  var timer = null;
  var noticeTimer = null;
  var busy = false;
  // failed 记录本次刷新是否有接口失败。
  var failed = false;
  // peerTotal 为最近一次渲染的对端数，供流量分区展示。
  var peerTotal = 0;
  // pausedUntil 为轮询暂停截止时间（Unix 毫秒）。
  // 保存配置会重启组网服务，期间 CLI 连不上 core、接口必然报错，
  // 这段时间里暂停轮询，避免页面刷出「已断开」。
  var pausedUntil = 0;

  var POLL_MS = 5000;

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n <= 0) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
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
    var s = Math.floor(sec % 60);
    if (d > 0) return d + ' 天 ' + h + ' 小时';
    if (h > 0) return h + ' 小时 ' + m + ' 分';
    return m + ' 分 ' + s + ' 秒';
  }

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

  function setText(id, value) {
    var el = $(id);
    if (el) el.textContent = (value === undefined || value === null || value === '') ? '--' : String(value);
  }

  function clearRow(tbody, colspan, text) {
    tbody.textContent = '';
    var tr = document.createElement('tr');
    var td = document.createElement('td');
    td.colSpan = colspan;
    td.className = 'empty';
    td.textContent = text;
    tr.appendChild(td);
    tbody.appendChild(tr);
  }

  // renderHeader 填充顶部的主机信息与运行时长，与其它页面保持一致。
  function renderHeader(d) {
    setText('hostName', (d.host && d.host.name) || '--');
    setText('hostOS', [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--');
    setText('uptime', fmtDur(d.uptime));
  }

  function renderAccess(acc) {
    setText('etMeshURL', acc.mesh_url);
    setText('etListenAddr', acc.listen_addr);
    setText('etVirtualIP', acc.virtual_ip);
    setText('etPublicExposed', acc.public_exposed ? '是，面板可被公网直接访问' : '否，仅组网内可达');
    setText('etAuthState', acc.auth_enabled ? '已开启' : '未开启');
    setText('etExposeMode', acc.expose_enabled ? '已开启（仅监听虚拟 IP）' : '未开启（监听所有网卡）');

    var stateEl = $('etExposureState');
    if (stateEl) {
      stateEl.textContent = acc.public_exposed ? '暴露中' : (acc.expose_enabled ? '已收敛' : '组网可达');
      stateEl.className = 'stat' + (acc.public_exposed ? ' warn' : '');
    }

    var box = $('etExposure');
    if (!box) return;
    // 读取组网状态失败时说明原因，避免只显示一个空的虚拟 IP 而无从排查。
    if (acc.error) {
      box.textContent = '读取组网状态失败：' + acc.error + (acc.hint ? ' ' + acc.hint : '');
      box.className = 'notice';
      box.hidden = false;
    } else if (acc.public_exposed) {
      box.textContent = '面板当前监听所有网卡，仍可被公网直接访问。' + (acc.hint || '');
      box.className = 'notice';
      box.hidden = false;
    } else {
      box.hidden = true;
    }

    var btn = $('etExposeToggle');
    if (btn) {
      // 已收敛时提供「关闭」，否则提供「一键隐藏」。
      btn.textContent = acc.expose_enabled ? '关闭组网隐藏' : '一键隐藏（仅组网访问）';
      btn.dataset.on = acc.expose_enabled ? '1' : '0';
      // 状态恢复后重新启用按钮。
      btn.disabled = false;
    }
    setText('etExposeHint', acc.hint);
  }

  // renderInstallStatus 渲染 EasyTier 本体的安装状态。
  function renderInstallStatus(st) {
    setText('etInstalled', st.installed ? '已安装' : '未安装');
    setText('etCLIInstalled', st.cli_installed ? '已安装' : '未安装');
    setText('etCoreVersion', st.core_version);
    setText('etServiceActive', st.service_active ? '运行中' : '未运行');
    setText('etInstallPath', st.install_path);

    var stateEl = $('etInstallState');
    if (stateEl) {
      stateEl.textContent = st.installed ? (st.service_active ? '运行中' : '已安装') : '未安装';
      stateEl.className = 'stat' + (st.installed && st.service_active ? '' : ' warn');
    }
    // 状态恢复后重新启用操作按钮。
    ['etInstall', 'etUninstall'].forEach(function (id) {
      var el = $(id);
      if (el) el.disabled = false;
    });
  }

  // renderNodeFailed 在节点信息获取失败时给出明确提示，
  // 避免徽标一直停在「加载中…」让人以为还在转。
  function renderNodeFailed(e) {
    var stateEl = $('etState');
    if (stateEl) {
      stateEl.textContent = '获取失败';
      stateEl.className = 'stat crit';
    }
    var emptyEl = $('etNodeEmpty');
    if (emptyEl) {
      emptyEl.textContent = 'EasyTier 状态获取失败：' + (e && e.message ? e.message : '未知错误');
      emptyEl.hidden = false;
    }
  }

  // renderAccessFailed 在访问信息获取失败时清空相关字段。
  function renderAccessFailed(e) {
    var stateEl = $('etExposureState');
    if (stateEl) {
      stateEl.textContent = '获取失败';
      stateEl.className = 'stat crit';
    }
    setText('etMeshURL', '--');
    setText('etVirtualIP', '--');
    setText('etListenAddr', '--');
    setText('etExposeMode', '--');
    setText('etPublicExposed', '--');
    setText('etAuthState', '--');
    var btn = $('etExposeToggle');
    if (btn) {
      btn.disabled = true;
      btn.textContent = '状态不可用';
    }
  }

  // renderInstallStatusFailed 在安装状态获取失败时给出提示。
  function renderInstallStatusFailed(e) {
    var stateEl = $('etInstallState');
    if (stateEl) {
      stateEl.textContent = '获取失败';
      stateEl.className = 'stat crit';
    }
    ['etInstalled', 'etCLIInstalled', 'etCoreVersion', 'etServiceActive', 'etInstallPath'].forEach(function (id) {
      setText(id, '--');
    });
    var btn = $('etInstall');
    if (btn) btn.disabled = true;
    var unBtn = $('etUninstall');
    if (unBtn) unBtn.disabled = true;
  }

  function renderNode(node) {
    $('etNodeEmpty').hidden = true;
    setText('etNetName', node.network_name);
    setText('etIPv4', node.ipv4_addr);
    setText('etHost', node.hostname);
    setText('etPeerID', node.peer_id);
    setText('etVersion', node.version);
    setText('etNatType', node.nat_type);
    setText('etPublicIP', node.public_ip);
    setText('etListeners', (node.listeners || []).join(' · '));
    setText('etState', node.is_public_server ? '公共服务器' : '客户端');
    $('etState').className = 'stat';
  }

  function renderStats(traffic) {
    setText('etRx', fmtBytes(traffic.rx_bytes));
    setText('etTx', fmtBytes(traffic.tx_bytes));
    setText('etPeerNum', peerTotal);
    setText('etTraffic', '↓ ' + fmtBytes(traffic.rx_bytes) + '  ↑ ' + fmtBytes(traffic.tx_bytes));
  }

  function renderPeers(peers) {
    peerTotal = peers.length;
    setText('etPeerCount', peers.length + ' 个');
    if (!peers.length) {
      clearRow(peersBodyEl, 7, '暂无对端');
      return;
    }
    peersBodyEl.textContent = '';
    peers.forEach(function (p) {
      var tr = document.createElement('tr');
      var cells = [
        p.hostname || '--',
        p.ipv4 || '--',
        p.latency || '--',
        p.loss_rate || '--',
        p.tunnel_proto || '--',
        p.nat_type || '--',
        '↓ ' + (p.rx_bytes || '0') + '  ↑ ' + (p.tx_bytes || '0')
      ];
      cells.forEach(function (text, i) {
        var td = document.createElement('td');
        if (i === 2 || i === 3 || i === 6) td.className = 'num';
        td.textContent = text;
        tr.appendChild(td);
      });
      peersBodyEl.appendChild(tr);
    });
  }

  function renderRoutes(routes) {
    setText('etRouteCount', routes.length + ' 条');
    if (!routes.length) {
      clearRow(routesBodyEl, 4, '暂无路由');
      return;
    }
    routesBodyEl.textContent = '';
    routes.forEach(function (r) {
      var tr = document.createElement('tr');
      var cells = [r.ipv4 || '--', r.next_hop || '--', r.hostname || '--', r.cost || '--'];
      cells.forEach(function (text, i) {
        var td = document.createElement('td');
        if (i === 3) td.className = 'num';
        td.textContent = text;
        tr.appendChild(td);
      });
      routesBodyEl.appendChild(tr);
    });
  }

  function renderConnectors(list) {
    setText('etConnCount', list.length + ' 个');
    if (!list.length) {
      clearRow(connsBodyEl, 3, '暂无连接器');
      return;
    }
    connsBodyEl.textContent = '';
    list.forEach(function (c) {
      var tr = document.createElement('tr');

      var urlTd = document.createElement('td');
      urlTd.className = 'mono';
      urlTd.textContent = c.url || '--';
      tr.appendChild(urlTd);

      var statusTd = document.createElement('td');
      var tag = document.createElement('span');
      var ok = Number(c.status) === 0;
      tag.className = 'tag ' + (ok ? 'ok' : 'warn');
      tag.textContent = ok ? '已连接' : '异常 (' + c.status + ')';
      statusTd.appendChild(tag);
      tr.appendChild(statusTd);

      var actTd = document.createElement('td');
      actTd.className = 'act';
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn sm ghost';
      btn.textContent = '移除';
      btn.addEventListener('click', function () { removeConnector(c.url, btn); });
      actTd.appendChild(btn);
      tr.appendChild(actTd);

      connsBodyEl.appendChild(tr);
    });
  }

  function removeConnector(url, btn) {
    if (!url) return;
    if (!window.confirm('移除连接器 ' + url + '？')) return;
    btn.disabled = true;
    fetchJSON('/api/easytier/connectors/remove?url=' + encodeURIComponent(url), {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    }).then(function () {
      showNotice('连接器已移除', 'ok');
      load();
    }).catch(function (e) {
      showNotice('移除失败：' + e.message, 'err');
      btn.disabled = false;
    });
  }

  function addConnector() {
    var url = connURLEl.value.trim();
    if (!url) {
      showNotice('请填写连接器地址', 'err');
      return;
    }
    fetchJSON('/api/easytier/connectors/add?url=' + encodeURIComponent(url), {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    }).then(function () {
      showNotice('连接器已添加', 'ok');
      connURLEl.value = '';
      load();
    }).catch(function (e) {
      showNotice('添加失败：' + e.message, 'err');
    });
  }

  // postAction 发起一次写操作请求。
  function postAction(url) {
    return fetchJSON(url, {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    });
  }

  // toggleExpose 切换「仅监听虚拟 IP」的组网暴露开关。
  function toggleExpose(btn) {
    var on = btn.dataset.on === '1';
    var msg = on
      ? '关闭组网隐藏后，面板将恢复监听所有网卡，可被公网直接访问。确定继续？'
      : '开启后面板只监听 EasyTier 虚拟 IP，仅组网内可达，并会重启 gomon 生效。确定继续？';
    if (!window.confirm(msg)) return;

    btn.disabled = true;
    postAction('/api/easytier/expose?enabled=' + (on ? '0' : '1')).then(function (r) {
      showNotice(r.hint || '配置已保存，正在重启 gomon…', 'ok');
      // 服务重启期间页面会断开，等几秒后再拉一次。
      setTimeout(function () { window.location.reload(); }, 4000);
    }).catch(function (e) {
      showNotice('操作失败：' + e.message, 'err');
      btn.disabled = false;
    });
  }

  // runInstaller 执行安装或卸载。
  function runInstaller(btn, action, confirmText) {
    if (!window.confirm(confirmText)) return;
    btn.disabled = true;
    btn.textContent = action === 'install' ? '安装中…' : '卸载中…';

    postAction('/api/easytier/' + action).then(function (r) {
      showNotice(action === 'install' ? 'EasyTier 安装完成' : 'EasyTier 已卸载', 'ok');
      if (r && r.status) renderInstallStatus(r.status);
      btn.disabled = false;
      load();
    }).catch(function (e) {
      showNotice((action === 'install' ? '安装失败：' : '卸载失败：') + e.message, 'err');
      btn.disabled = false;
      btn.textContent = action === 'install' ? '安装' : '卸载';
    });
  }

  // loadConfig 读取配置文件并展开编辑器。
  //
  // 配置内容不进轮询：文本较长且只有编辑时才需要，
  // 每次刷新都拉一遍既浪费带宽也会打断正在编辑的内容。
  function loadConfig() {
    configToggleEl.disabled = true;
    fetchJSON('/api/easytier/config').then(function (cfg) {
      configPathEl.textContent = cfg.path || '--';
      configModifiedEl.textContent = cfg.modified_at
        ? new Date(cfg.modified_at * 1000).toLocaleString('zh-CN', { hour12: false })
        : '--';
      configContentEl.value = cfg.content || '';
      configSecretEl.value = '';
      configEditorEl.hidden = false;
      configToggleEl.textContent = '收起配置';
    }).catch(function (e) {
      showNotice('读取配置失败：' + e.message, 'err');
    }).then(function () {
      configToggleEl.disabled = false;
    });
  }

  // saveConfig 保存配置文件并触发组网服务重启。
  function saveConfig() {
    var content = configContentEl.value;
    if (!content.trim()) {
      showNotice('配置内容不能为空', 'err');
      return;
    }
    configSaveEl.disabled = true;
    configSaveEl.textContent = '保存中…';
    fetchJSON('/api/easytier/config', {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon', 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: content, secret: configSecretEl.value })
    }).then(function (r) {
      showNotice(r.hint || '配置已保存', 'ok');
      configSecretEl.value = '';
      // 重启组网期间接口会失败，暂停轮询，等服务起来再拉。
      pausedUntil = Date.now() + 12000;
      // 重启组网期间会短暂断连，等服务重启完再拉一次最新配置。
      setTimeout(loadConfig, 8000);
    }).catch(function (e) {
      showNotice('保存失败：' + e.message, 'err');
    }).then(function () {
      configSaveEl.disabled = false;
      configSaveEl.textContent = '保存并重启组网';
    });
  }

  // toggleConfig 展开或收起配置编辑器。
  function toggleConfig() {
    if (configEditorEl.hidden) {
      loadConfig();
      return;
    }
    configEditorEl.hidden = true;
    configSecretEl.value = '';
    configToggleEl.textContent = '编辑配置';
  }

  // settle 把单个请求的失败收敛成占位值，避免一个接口出错就拖垮整页。
  // failed 会被置为 true，用于汇总提示。
  function settle(promise, onFail) {
    return promise.then(
      function (r) { return { ok: true, value: r }; },
      function (e) { failed = true; onFail(e); return { ok: false, error: e }; }
    );
  }

  // load 刷新整页数据。
  //
  // 各分区互不等待：某个接口慢（例如安装状态需要查外部命令）时，
  // 其余分区照常渲染，避免整页停在「连接中」看起来像拿不到数据。
  function load() {
    if (busy) return;
    if (Date.now() < pausedUntil) {
      // 仍在组网重启窗口内，等一会儿再拉。
      clearTimeout(timer);
      timer = setTimeout(load, 2000);
      return;
    }
    busy = true;
    failed = false;
    var firstError = null;
    var pending = 7;

    function noteError(e) {
      if (!firstError) firstError = e;
    }

    // done 汇总全部请求结果，更新状态徽标与刷新时间。
    function done() {
      pending--;
      if (pending > 0) return;
      if (failed) {
        showNotice('EasyTier 状态获取失败：' + (firstError ? firstError.message : '未知错误'), 'err');
        setLive(false);
      } else {
        setLive(true);
      }
      updatedEl.textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
      busy = false;
      schedule();
    }

    // request 发起单个请求：成功即渲染对应分区，失败只标记错误。
    function request(url, onOk, onFail) {
      settle(fetchJSON(url), onFail).then(function (r) {
        if (r.ok) onOk(r.value);
        done();
      });
    }

    request('/api/easytier/node', renderNode, renderNodeFailed);
    request('/api/easytier/peers', function (v) {
      renderPeers(v.items || []);
    }, function () {
      clearRow(peersBodyEl, 7, '数据不可用');
    });
    request('/api/easytier/routes', function (v) {
      renderRoutes(v.items || []);
    }, function () {
      clearRow(routesBodyEl, 4, '数据不可用');
    });
    request('/api/easytier/stats', function (v) {
      renderStats(v);
    }, function () {});
    request('/api/easytier/connectors', function (v) {
      renderConnectors(v.items || []);
    }, function () {
      clearRow(connsBodyEl, 3, '数据不可用');
    });
    request('/api/easytier/access', renderAccess, renderAccessFailed);
    request('/api/easytier/install-status', renderInstallStatus, renderInstallStatusFailed);
    // 顶部主机信息来自快照接口；失败不影响组网分区，仅保留占位符。
    request('/api/stat', renderHeader, function () {});
  }

  function schedule() {
    clearTimeout(timer);
    if (!document.hidden) timer = setTimeout(load, POLL_MS);
  }

  $('etConnAdd').addEventListener('click', addConnector);
  connURLEl.addEventListener('keydown', function (e) {
    if (e.key === 'Enter') {
      e.preventDefault();
      addConnector();
    }
  });
  $('etExposeToggle').addEventListener('click', function () { toggleExpose(this); });
  configToggleEl.addEventListener('click', toggleConfig);
  configSaveEl.addEventListener('click', saveConfig);
  $('etConfigCancel').addEventListener('click', toggleConfig);
  configSecretEl.addEventListener('keydown', function (e) {
    if (e.key === 'Enter') {
      e.preventDefault();
      saveConfig();
    }
  });
  $('etInstall').addEventListener('click', function () {
    runInstaller(this, 'install', '将使用官方脚本安装 EasyTier（含代理加速），确定继续？');
  });
  $('etUninstall').addEventListener('click', function () {
    runInstaller(this, 'uninstall', '将卸载 EasyTier 并删除组网服务，确定继续？');
  });

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) {
      clearTimeout(timer);
    } else {
      load();
    }
  });

  load();
})();
