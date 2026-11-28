(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var gridEl = $('grid');
  var catsEl = $('cats');
  var countEl = $('count');
  var noticeEl = $('notice');
  var hintEl = $('guardHint');
  var tpl = $('appTpl');

  var items = [];
  var destructive = false;
  var activeCat = '';
  var busy = {};
  var pollTimer = null;
  var noticeTimer = null;
  var hadActive = false;

  var STATE_LABEL = {
    running: '运行中',
    exited: '已停止',
    paused: '已暂停',
    created: '已创建',
    restarting: '重启中',
    dead: '异常'
  };

  var JOB_ACTIVE = { pulling: true, creating: true, starting: true };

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

  function hasActiveJob(a) { return !!(a.job && JOB_ACTIVE[a.job.status]); }

  function anyActive() {
    for (var i = 0; i < items.length; i++) {
      if (hasActiveJob(items[i])) return true;
    }
    return false;
  }

  function catalogPorts(a) {
    return (a.ports || []).map(function (p) {
      return p.host + ' → ' + p.container + '/' + (p.proto || 'tcp');
    }).join(' · ');
  }

  function publishedPorts(a) {
    return (a.published || []).map(function (p) {
      if (!p.public_port) return p.private_port + '/' + (p.type || 'tcp');
      var ip = p.ip || '';
      if (ip === '0.0.0.0' || ip === '::') ip = '';
      return (ip ? ip + ':' : '') + p.public_port + ' → ' + p.private_port + '/' + (p.type || 'tcp');
    }).join(' · ');
  }

  function categories() {
    var seen = {};
    var out = [];
    items.forEach(function (a) {
      if (!a.category || seen[a.category]) return;
      seen[a.category] = true;
      out.push(a.category);
    });
    return out;
  }

  function renderCats() {
    catsEl.textContent = '';
    var cats = categories();
    if (activeCat && cats.indexOf(activeCat) < 0) activeCat = '';
    [{ key: '', label: '全部' }].concat(cats.map(function (c) { return { key: c, label: c }; })).forEach(function (c) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'chip' + (activeCat === c.key ? ' on' : '');
      b.textContent = c.label;
      b.addEventListener('click', function () {
        activeCat = c.key;
        render();
      });
      catsEl.appendChild(b);
    });
  }

  function makeButton(label, cls, disabled, onClick) {
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'btn sm' + (cls ? ' ' + cls : '');
    b.textContent = label;
    b.disabled = !!disabled;
    b.addEventListener('click', onClick);
    return b;
  }

  function renderCard(a) {
    var node = tpl.content.firstElementChild.cloneNode(true);
    var active = hasActiveJob(a);
    node.className = 'appcard' + (a.installed ? (a.state === 'running' ? ' installed' : ' stopped') : '');

    var dot = node.querySelector('.dot');
    dot.className = 'dot ' + (a.installed ? a.state : 'unknown');

    node.querySelector('.aname').textContent = a.name;
    node.querySelector('.acat').textContent = a.category;
    var stateEl = node.querySelector('.astate');
    if (!a.installed) {
      stateEl.textContent = '未安装';
    } else {
      stateEl.textContent = STATE_LABEL[a.state] || a.state;
      stateEl.className = 'tag astate ' + (a.state === 'running' ? 'ok' : 'warn');
    }
    node.querySelector('.adesc').textContent = a.description;
    node.querySelector('.aimage').textContent = a.image + ':' + a.tag;

    var portsEl = node.querySelector('.aports');
    if (a.installed) {
      portsEl.textContent = publishedPorts(a) || '无端口映射';
      portsEl.title = '容器 ' + a.container;
    } else {
      portsEl.textContent = '将映射 ' + (catalogPorts(a) || '无端口');
    }

    var jobEl = node.querySelector('.ajob');
    var jobMsg = node.querySelector('.ajobmsg');
    if (active) {
      jobEl.hidden = false;
      jobMsg.textContent = a.job.message || '处理中…';
    } else if (a.job && a.job.status === 'error') {
      jobEl.hidden = false;
      jobEl.className = 'ajob err';
      node.querySelector('.spin').hidden = true;
      jobMsg.textContent = a.job.message || '安装失败';
    }

    var actions = node.querySelector('.dactions');
    if (active) {
      actions.hidden = true;
      return node;
    }
    if (!a.installed) {
      actions.appendChild(makeButton('安装', '', !destructive || busy[a.id], function (e) {
        act(a.id, 'install', e.target);
      }));
    } else {
      var running = a.state === 'running';
      actions.appendChild(makeButton('启动', '', running || busy[a.id], function (e) {
        act(a.id, 'start', e.target);
      }));
      actions.appendChild(makeButton('停止', 'ghost', !running || busy[a.id], function (e) {
        act(a.id, 'stop', e.target);
      }));
      actions.appendChild(makeButton('卸载', 'ghost', !destructive || busy[a.id], function (e) {
        act(a.id, 'uninstall', e.target);
      }));
      if (a.website) {
        var link = document.createElement('a');
        link.className = 'btn sm ghost';
        link.href = a.website;
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
        link.textContent = '官网';
        actions.appendChild(link);
      }
    }
    return node;
  }

  function render() {
    renderCats();
    gridEl.textContent = '';

    var visible = items.filter(function (a) {
      return !activeCat || a.category === activeCat;
    });
    if (!visible.length) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = items.length ? '该分类下暂无应用' : '暂无可安装的应用';
      gridEl.appendChild(empty);
    } else {
      visible.forEach(function (a) { gridEl.appendChild(renderCard(a)); });
    }

    var installed = items.filter(function (a) { return a.installed; }).length;
    countEl.textContent = '已安装 ' + installed + ' / 共 ' + items.length;
  }

  function act(id, action, btn) {
    if (action === 'uninstall' && !window.confirm('确定卸载该应用？容器会被删除，数据卷会保留。')) return;
    var names = { install: '安装', start: '启动', stop: '停止', uninstall: '卸载' };
    busy[id] = true;
    if (btn) btn.disabled = true;
    fetchJSON('/api/apps/' + encodeURIComponent(id) + '/' + action, {
      method: 'POST',
      headers: { 'X-Requested-With': 'gomon' }
    }).then(function () {
      showNotice(names[action] + '请求已提交', 'ok');
      setTimeout(load, action === 'install' ? 300 : 900);
    }).catch(function (e) {
      showNotice(names[action] + '失败：' + e.message, 'err');
      busy[id] = false;
      load();
    });
  }

  function load() {
    clearTimeout(pollTimer);
    fetchJSON('/api/apps/').then(function (d) {
      destructive = !!d.destructive;
      items = d.items || [];
      busy = {};
      hintEl.hidden = destructive;
      render();

      var active = anyActive();
      if (active) {
        hadActive = true;
        pollTimer = setTimeout(load, 1200);
      } else if (hadActive) {
        // 任务刚结束，再取一次以刷新容器状态。
        hadActive = false;
        pollTimer = setTimeout(load, 800);
      }
    }).catch(function (e) {
      gridEl.textContent = '';
      var div = document.createElement('div');
      div.className = 'empty';
      div.textContent = '应用列表加载失败：' + e.message;
      gridEl.appendChild(div);
      pollTimer = setTimeout(load, 5000);
    });
  }

  $('refresh').addEventListener('click', function () { load(); });

  load();
})();
