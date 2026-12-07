// files.js：文件管理页逻辑。目录浏览与面包屑导航、文件上传（含文件夹）、
// 下载 / ZIP 打包、新建目录与删除，操作范围限制在服务端配置的文件管理根目录内。
(function () {
  'use strict';

  var noticeEl = document.getElementById('notice');
  var queueEl = document.getElementById('queue');
  var queueCard = document.getElementById('queueCard');
  var clearQueueBtn = document.getElementById('clearQueue');

  var paneEl = document.getElementById('filePane');
  var crumbsEl = document.getElementById('crumbs');
  var rowsEl = document.getElementById('rows');
  var emptyEl = document.getElementById('empty');
  var metaEl = document.getElementById('fileMeta');
  var allBox = document.getElementById('allBox');
  var selInfoEl = document.getElementById('selInfo');

  var upBtn = document.getElementById('upBtn');
  var refreshBtn = document.getElementById('refreshBtn');
  var uploadBtn = document.getElementById('uploadBtn');
  var uploadDirBtn = document.getElementById('uploadDirBtn');
  var mkdirBtn = document.getElementById('mkdirBtn');
  var downloadBtn = document.getElementById('downloadBtn');
  var deleteBtn = document.getElementById('deleteBtn');
  var fileInput = document.getElementById('fileInput');
  var dirInput = document.getElementById('dirInput');

  var curPath = '';
  var parentPath = '';
  var writable = false;
  var items = [];
  var selected = {};
  var anchor = -1;
  var noticeTimer = null;
  var realtime = null;

  // ---------- 工具 ----------
  function showNotice(text, kind) {
    noticeEl.textContent = text;
    noticeEl.className = 'notice' + (kind === 'ok' ? ' ok' : '');
    noticeEl.hidden = false;
    clearTimeout(noticeTimer);
    noticeTimer = setTimeout(function () { noticeEl.hidden = true; }, kind === 'ok' ? 2600 : 8000);
  }

  function enc(p) { return encodeURIComponent(p || ''); }
  function joinPath(dir, name) { return dir ? dir + '/' + name : name; }
  function baseOf(p) {
    var i = p.lastIndexOf('/');
    return i < 0 ? p : p.slice(i + 1);
  }

  function humanSize(n) {
    if (!n) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB'];
    var i = 0;
    var v = n;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return (i === 0 ? v : v.toFixed(1)) + ' ' + units[i];
  }

  function fmtTime(ts) {
    if (!ts) return '--';
    return new Date(ts * 1000).toLocaleString();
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

  function setLive(ok) {
    var pulse = document.getElementById('pulse');
    if (ok) {
      pulse.classList.add('live');
      document.getElementById('live').textContent = '实时';
      document.getElementById('live').className = 'badge live';
    } else {
      pulse.classList.remove('live');
      document.getElementById('live').textContent = '已断开';
      document.getElementById('live').className = 'badge err';
    }
  }

  function renderHeader(d) {
    document.getElementById('hostName').textContent = (d.host && d.host.name) || '--';
    document.getElementById('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';
    document.getElementById('uptime').textContent = fmtDur(d.uptime);
    document.getElementById('updated').textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    setLive(true);
  }

  function startRealtime() {
    if (realtime) realtime.close();
    realtime = GomonRealtime.connect({
      channels: 'stat',
      onMessage: function (msg) {
        if (msg && msg.type === 'stat' && msg.data) renderHeader(msg.data);
      },
      onClose: function () { setLive(false); }
    });
  }

  function postJSON(url, payload) {
    return fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'gomon' },
      body: JSON.stringify(payload)
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (body) {
        if (!res.ok) throw new Error((body && body.error) || ('HTTP ' + res.status));
        return body;
      });
    });
  }

  function triggerDownload(url) {
    var a = document.createElement('a');
    a.href = url;
    a.style.display = 'none';
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
  }

  // ---------- 传输队列 ----------
  var pendingJobs = [];
  var jobRunning = false;

  function enqueueJob(job) {
    pendingJobs.push(job);
    pumpJobs();
  }

  function pumpJobs() {
    if (jobRunning || pendingJobs.length === 0) return;
    jobRunning = true;
    var job = pendingJobs.shift();
    Promise.resolve()
      .then(function () { return job.start(); })
      .catch(function () {})
      .then(function () {
        jobRunning = false;
        pumpJobs();
      });
  }

  function createTask(title) {
    queueCard.hidden = false;

    var el = document.createElement('div');
    el.className = 'qitem';

    var head = document.createElement('div');
    head.className = 'qhead';

    var nameEl = document.createElement('span');
    nameEl.className = 'qname';
    nameEl.textContent = title;

    var statusEl = document.createElement('span');
    statusEl.className = 'qstatus';
    statusEl.textContent = '等待中';

    head.appendChild(nameEl);
    head.appendChild(statusEl);

    var barWrap = document.createElement('div');
    barWrap.className = 'qbar';
    var bar = document.createElement('i');
    barWrap.appendChild(bar);

    var cancelBtn = document.createElement('button');
    cancelBtn.className = 'btn sm ghost qcancel';
    cancelBtn.textContent = '取消';
    cancelBtn.hidden = true;

    el.appendChild(head);
    el.appendChild(barWrap);
    el.appendChild(cancelBtn);
    queueEl.insertBefore(el, queueEl.firstChild);

    return {
      el: el,
      setProgress: function (ratio, extra) {
        var pct = Math.max(0, Math.min(1, ratio || 0));
        bar.style.width = (pct * 100).toFixed(1) + '%';
        statusEl.textContent = (pct * 100).toFixed(0) + '%' + (extra ? ' · ' + extra : '');
      },
      setStatus: function (text) { statusEl.textContent = text; },
      setCancelable: function (fn) {
        cancelBtn.hidden = false;
        cancelBtn.onclick = function () { fn(); };
      },
      done: function (text) {
        el.classList.add('done');
        bar.style.width = '100%';
        statusEl.textContent = text || '完成';
        cancelBtn.hidden = true;
      },
      fail: function (text) {
        el.classList.add('err');
        statusEl.textContent = text;
        cancelBtn.hidden = true;
      }
    };
  }

  function speedText(loaded, started) {
    var sec = (Date.now() - started) / 1000;
    if (sec <= 0.2) return '';
    return humanSize(loaded / sec) + '/s';
  }

  // ---------- 上传 ----------
  function uploadOne(file, relPath) {
    return new Promise(function (resolve, reject) {
      var label = relPath ? relPath + '/' + file.name : file.name;
      var task = createTask(label);
      task.setStatus(humanSize(file.size));
      var started = Date.now();

      var fd = new FormData();
      if (relPath) fd.append('relpath', relPath);
      fd.append('file', file);

      var xhr = new XMLHttpRequest();
      xhr.open('POST', '/api/files/upload?path=' + enc(curPath));
      xhr.setRequestHeader('X-Requested-With', 'gomon');
      xhr.upload.onprogress = function (e) {
        if (!e.lengthComputable) return;
        task.setProgress(e.loaded / e.total, speedText(e.loaded, started));
      };
      xhr.onload = function () {
        var body = {};
        try { body = JSON.parse(xhr.responseText); } catch (e) { body = {}; }
        if (xhr.status >= 200 && xhr.status < 300) {
          task.done('完成');
          resolve(body);
        } else {
          var msg = (body && body.error) || ('HTTP ' + xhr.status);
          task.fail(msg);
          reject(new Error(msg));
        }
      };
      xhr.onerror = function () { task.fail('网络错误'); reject(new Error('网络错误')); };
      xhr.onabort = function () { task.fail('已取消'); reject(new Error('已取消')); };
      task.setCancelable(function () { xhr.abort(); });
      xhr.send(fd);
    });
  }

  function enqueueUploads(entries) {
    if (!entries.length) {
      showNotice('没有可上传的文件');
      return;
    }
    var remaining = entries.length;
    entries.forEach(function (ent) {
      enqueueJob({
        start: function () {
          return uploadOne(ent.file, ent.rel)
            .catch(function () {})
            .then(function () {
              remaining--;
              if (remaining === 0) load(curPath);
            });
        }
      });
    });
  }

  // ---------- 拖拽目录遍历 ----------
  function walkEntry(entry, out, prefix) {
    return new Promise(function (resolve) {
      if (entry.isFile) {
        entry.file(function (file) {
          out.push({ file: file, rel: prefix });
          resolve();
        }, function () { resolve(); });
        return;
      }
      if (entry.isDirectory) {
        var dirPrefix = prefix ? prefix + '/' + entry.name : entry.name;
        var reader = entry.createReader();
        var readBatch = function () {
          reader.readEntries(function (entries) {
            if (!entries.length) { resolve(); return; }
            var chain = Promise.resolve();
            entries.forEach(function (e) {
              chain = chain.then(function () { return walkEntry(e, out, dirPrefix); });
            });
            chain.then(readBatch, readBatch);
          }, function () { resolve(); });
        };
        readBatch();
        return;
      }
      resolve();
    });
  }

  function collectEntries(dt) {
    var out = [];
    var list = dt.items ? Array.prototype.slice.call(dt.items) : [];
    var roots = [];
    list.forEach(function (it) {
      if (it.kind !== 'file' || typeof it.webkitGetAsEntry !== 'function') return;
      var entry = null;
      try { entry = it.webkitGetAsEntry(); } catch (e) { entry = null; }
      if (entry) roots.push(entry);
    });
    if (roots.length) {
      return roots.reduce(function (p, entry) {
        return p.then(function () { return walkEntry(entry, out, ''); });
      }, Promise.resolve()).then(function () { return out; });
    }
    var files = dt.files ? Array.prototype.slice.call(dt.files) : [];
    return Promise.resolve(files.map(function (f) { return { file: f, rel: '' }; }));
  }

  // ---------- 列表渲染 ----------
  function load(path) {
    paneEl.classList.add('loading');
    return fetch('/api/files?path=' + enc(path), { headers: { 'X-Requested-With': 'gomon' } })
      .then(function (res) {
        return res.json().catch(function () { return {}; }).then(function (body) {
          if (!res.ok) throw new Error((body && body.error) || ('HTTP ' + res.status));
          return body;
        });
      })
      .then(function (data) {
        curPath = data.path || '';
        parentPath = data.parent || '';
        writable = !!data.writable;
        items = data.items || [];
        selected = {};
        anchor = -1;
        try { localStorage.setItem('gomon.files.path', curPath); } catch (e) { /* 忽略 */ }
        render();
      })
      .catch(function (err) {
        rowsEl.textContent = '';
        emptyEl.hidden = true;
        metaEl.textContent = '--';
        showNotice(err.message);
      })
      .then(function () { paneEl.classList.remove('loading'); });
  }

  function render() {
    renderCrumbs();

    upBtn.disabled = curPath === '';
    uploadBtn.hidden = !writable;
    uploadDirBtn.hidden = !writable;
    mkdirBtn.hidden = !writable;
    deleteBtn.hidden = !writable;
    downloadBtn.hidden = false;

    rowsEl.textContent = '';
    var frag = document.createDocumentFragment();
    items.forEach(function (item, i) {
      frag.appendChild(renderRow(item, i));
    });
    rowsEl.appendChild(frag);

    emptyEl.hidden = items.length !== 0;
    metaEl.textContent = items.length + ' 项';
    allBox.checked = false;
    updateSelection();
  }

  function renderCrumbs() {
    crumbsEl.textContent = '';
    var root = document.createElement('a');
    root.href = '#';
    root.textContent = '/';
    root.addEventListener('click', function (e) { e.preventDefault(); load(''); });
    crumbsEl.appendChild(root);
    if (!curPath) return;

    var acc = '';
    curPath.split('/').forEach(function (part) {
      acc = acc ? acc + '/' + part : part;
      var sep = document.createElement('span');
      sep.className = 'sep';
      sep.textContent = '/';
      crumbsEl.appendChild(sep);

      var a = document.createElement('a');
      a.href = '#';
      a.textContent = part;
      var target = acc;
      a.addEventListener('click', function (e) { e.preventDefault(); load(target); });
      crumbsEl.appendChild(a);
    });
  }

  function renderRow(item, index) {
    var tr = document.createElement('tr');
    tr.dataset.name = item.name;

    var tdSel = document.createElement('td');
    tdSel.className = 'sel';
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    tdSel.appendChild(cb);
    tr.appendChild(tdSel);

    var tdName = document.createElement('td');
    tdName.className = 'name';
    var wrap = document.createElement('span');
    wrap.className = 'fname-wrap';
    var icon = document.createElement('span');
    icon.className = 'ficon' + (item.is_dir ? ' dir' : '');
    var name = document.createElement('span');
    name.className = 'fname';
    name.textContent = item.is_dir ? item.name + '/' : item.name;
    wrap.appendChild(icon);
    wrap.appendChild(name);
    tdName.appendChild(wrap);
    tr.appendChild(tdName);

    tr.appendChild(cell(item.is_dir ? '-' : humanSize(item.size), 'num'));
    tr.appendChild(cell(fmtTime(item.mtime), 'time'));

    cb.addEventListener('change', function () {
      if (cb.checked) selected[item.name] = true;
      else delete selected[item.name];
      anchor = index;
      updateSelection();
    });

    tr.addEventListener('click', function (e) {
      if (e.target === cb) return;
      select(index, e.shiftKey, e.ctrlKey || e.metaKey);
    });

    tr.addEventListener('dblclick', function (e) {
      if (e.target === cb) return;
      if (item.is_dir) load(joinPath(curPath, item.name));
      else triggerDownload('/api/files/download?path=' + enc(joinPath(curPath, item.name)));
    });

    return tr;
  }

  function cell(text, cls) {
    var td = document.createElement('td');
    if (cls) td.className = cls;
    td.textContent = text;
    return td;
  }

  function select(index, shift, toggle) {
    var name = items[index].name;
    if (shift && anchor >= 0) {
      var a = Math.min(anchor, index);
      var b = Math.max(anchor, index);
      for (var i = a; i <= b; i++) selected[items[i].name] = true;
    } else if (toggle) {
      if (selected[name]) delete selected[name];
      else selected[name] = true;
      anchor = index;
    } else {
      selected = {};
      selected[name] = true;
      anchor = index;
    }
    updateSelection();
  }

  function selectedPaths() {
    return items
      .filter(function (it) { return selected[it.name]; })
      .map(function (it) { return joinPath(curPath, it.name); });
  }

  function updateSelection() {
    var count = 0;
    Array.prototype.forEach.call(rowsEl.children, function (tr) {
      var on = !!selected[tr.dataset.name];
      if (on) count++;
      tr.classList.toggle('sel-row', on);
      var cb = tr.querySelector('input[type="checkbox"]');
      if (cb) cb.checked = on;
    });
    selInfoEl.textContent = count ? ('已选 ' + count + ' 项') : '未选择';
    allBox.checked = count > 0 && count === items.length;
    downloadBtn.disabled = count === 0;
    deleteBtn.disabled = count === 0;
  }

  // ---------- 操作 ----------
  function download() {
    var paths = selectedPaths();
    if (!paths.length) return;
    if (paths.length === 1) {
      triggerDownload('/api/files/download?path=' + enc(paths[0]));
      return;
    }
    triggerDownload('/api/files/zip?' + paths.map(function (p) { return 'path=' + enc(p); }).join('&'));
  }

  function remove() {
    var paths = selectedPaths();
    if (!paths.length) return;
    var label = paths.length === 1 ? baseOf(paths[0]) : (paths.length + ' 项');
    if (!window.confirm('确定删除 ' + label + '？该操作不可撤销，目录会连同其中内容一起删除。')) return;
    postJSON('/api/files/delete', { paths: paths })
      .then(function (body) {
        var results = (body && body.items) || [];
        var fails = results.filter(function (i) { return !i.ok; });
        if (fails.length) {
          showNotice('部分删除失败: ' + fails.map(function (f) { return f.error; }).join('；'));
        } else {
          showNotice('已删除 ' + label, 'ok');
        }
        load(curPath);
      })
      .catch(function (err) { showNotice(err.message); });
  }

  function mkdir() {
    var name = window.prompt('新建目录名称');
    if (name === null) return;
    name = name.trim();
    if (!name) return;
    postJSON('/api/files/mkdir', { path: curPath, name: name })
      .then(function () {
        showNotice('已创建 ' + name, 'ok');
        load(curPath);
      })
      .catch(function (err) { showNotice(err.message); });
  }

  // ---------- 事件 ----------
  upBtn.addEventListener('click', function () { load(parentPath); });
  refreshBtn.addEventListener('click', function () { load(curPath); });
  uploadBtn.addEventListener('click', function () { fileInput.click(); });
  uploadDirBtn.addEventListener('click', function () { dirInput.click(); });
  mkdirBtn.addEventListener('click', mkdir);
  downloadBtn.addEventListener('click', download);
  deleteBtn.addEventListener('click', remove);

  allBox.addEventListener('change', function () {
    if (allBox.checked) {
      items.forEach(function (it) { selected[it.name] = true; });
    } else {
      selected = {};
    }
    updateSelection();
  });

  fileInput.addEventListener('change', function () {
    var files = Array.prototype.slice.call(fileInput.files || []);
    fileInput.value = '';
    if (!files.length) return;
    enqueueUploads(files.map(function (f) { return { file: f, rel: '' }; }));
  });

  dirInput.addEventListener('change', function () {
    var files = Array.prototype.slice.call(dirInput.files || []);
    dirInput.value = '';
    if (!files.length) return;
    var entries = files.map(function (f) {
      var rel = f.webkitRelativePath || '';
      var slash = rel.lastIndexOf('/');
      return { file: f, rel: slash >= 0 ? rel.slice(0, slash) : '' };
    });
    enqueueUploads(entries);
  });

  clearQueueBtn.addEventListener('click', function () {
    Array.prototype.slice.call(queueEl.children).forEach(function (el) {
      if (el.classList.contains('done') || el.classList.contains('err')) {
        el.parentNode.removeChild(el);
      }
    });
    if (queueEl.children.length === 0) queueCard.hidden = true;
  });

  paneEl.addEventListener('dragover', function (e) {
    e.preventDefault();
    e.dataTransfer.dropEffect = writable ? 'copy' : 'none';
    paneEl.classList.add('dragover');
  });
  paneEl.addEventListener('dragleave', function (e) {
    if (!paneEl.contains(e.relatedTarget)) paneEl.classList.remove('dragover');
  });
  paneEl.addEventListener('drop', function (e) {
    e.preventDefault();
    paneEl.classList.remove('dragover');
    if (!writable) {
      showNotice('当前目录不可写，请先开启危险操作开关');
      return;
    }
    collectEntries(e.dataTransfer).then(function (entries) {
      if (entries.length) enqueueUploads(entries);
    });
  });

  var start = '';
  try { start = localStorage.getItem('gomon.files.path') || ''; } catch (e) { start = ''; }

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) {
      if (realtime) realtime.close();
      realtime = null;
    } else {
      startRealtime();
    }
  });

  startRealtime();
  load(start);
})();
