// logs.js：日志查看页逻辑。按偏移增量拉取白名单日志、关键字过滤与自动滚动，
// 通过 WebSocket 接收日志推送，断线时回退轮询。
(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var MAX_BUFFER = 300 * 1024;
  var MAX_LINES = 3000;

  var files = [];
  var name = '';
  var offset = 0;
  var buffer = '';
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
      $('live').textContent = '实时';
      $('live').className = 'badge live';
    } else {
      pulse.classList.remove('live');
      $('live').textContent = '已断开';
      $('live').className = 'badge err';
    }
  }

  function showNotice(text, ok) {
    var el = $('logNotice');
    if (!text) {
      el.hidden = true;
      return;
    }
    el.hidden = false;
    el.textContent = text;
    el.className = 'notice' + (ok ? ' ok' : '');
  }

  function renderHeader(d) {
    $('hostName').textContent = (d.host && d.host.name) || '--';
    $('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';
    $('uptime').textContent = fmtDur(d.uptime);
    $('updated').textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    setLive(true);
  }

  function visibleLines() {
    var lines = buffer.split('\n');
    if (lines.length && lines[lines.length - 1] === '') lines.pop();
    var q = $('filter').value.trim().toLowerCase();
    if (q) {
      lines = lines.filter(function (l) { return l.toLowerCase().indexOf(q) >= 0; });
    }
    if (lines.length > MAX_LINES) lines = lines.slice(lines.length - MAX_LINES);
    return lines;
  }

  function renderLog() {
    var box = $('logBox');
    var empty = $('logEmpty');
    var lines = visibleLines();

    box.hidden = false;
    if (!lines.length) {
      box.textContent = '';
      empty.hidden = false;
      empty.textContent = buffer ? '没有匹配的日志行' : '等待日志输出…';
      return;
    }
    empty.hidden = true;

    var atBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
    box.textContent = lines.join('\n');
    if (atBottom) box.scrollTop = box.scrollHeight;
  }

  function updateMeta(chunk) {
    var parts = [name];
    if (chunk && chunk.size) parts.push('大小 ' + fmtBytes(chunk.size));
    parts.push('偏移 ' + offset);
    $('logMeta').textContent = parts.join(' · ');
  }

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n <= 0) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB'];
    var i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return n.toFixed(n >= 10 ? 0 : 1) + ' ' + units[i];
  }

  function handleChunk(chunk) {
    if (!chunk) return;
    if (chunk.name) name = chunk.name;
    if (typeof chunk.offset === 'number') offset = chunk.offset;
    if (chunk.content) {
      buffer += chunk.content;
      if (buffer.length > MAX_BUFFER) buffer = buffer.slice(buffer.length - MAX_BUFFER);
    }
    showNotice(chunk.truncated ? '文件较大，已从末尾 64KB 开始显示' : '', true);
    renderLog();
    updateMeta(chunk);
    schedule();
  }

  function schedule() {
    clearTimeout(timer);
    if (!document.hidden && $('follow').checked && name) {
      timer = setTimeout(poll, 2000);
    }
  }

  function httpChunk() {
    fetchJSON('/api/logs?name=' + encodeURIComponent(name) + '&offset=' + offset)
      .then(handleChunk)
      .catch(function (err) {
        showNotice('读取失败：' + (err && err.message ? err.message : '未知错误'));
        schedule();
      });
  }

  function poll() {
    if (!name) return;
    if (wsActive && realtime && realtime.send({ type: 'logs', name: name, offset: offset })) {
      return; // 等待服务端推送后由 handleChunk 继续调度
    }
    httpChunk();
  }

  function resetStream() {
    buffer = '';
    offset = 0;
    $('logBox').textContent = '';
    $('logEmpty').hidden = false;
    $('logEmpty').textContent = '加载中…';
    poll();
  }

  function populateFiles(list) {
    var sel = $('fileSel');
    files = list || [];
    sel.textContent = '';
    if (!files.length) {
      $('logEmpty').hidden = false;
      $('logEmpty').textContent = '尚未配置日志文件，请在配置文件 logs.files 中添加名称与绝对路径';
      $('logBox').hidden = true;
      $('logMeta').textContent = '--';
      return;
    }
    var frag = document.createDocumentFragment();
    files.forEach(function (f) {
      var opt = document.createElement('option');
      opt.value = f.name;
      opt.textContent = f.name + ' · ' + f.path;
      frag.appendChild(opt);
    });
    sel.appendChild(frag);
    name = files[0].name;
    resetStream();
  }

  function handleRealtime(msg) {
    if (!msg || !msg.data) return;
    if (msg.type === 'stat') renderHeader(msg.data);
    else if (msg.type === 'logs') handleChunk(msg.data);
    else if (msg.type === 'logs_error') showNotice(msg.data.error || '读取失败');
  }

  function startRealtime() {
    if (realtime) realtime.close();
    wsActive = false;
    realtime = GomonRealtime.connect({
      channels: 'stat,logs',
      onOpen: function () {
        wsActive = true;
        clearTimeout(timer);
        poll();
      },
      onMessage: handleRealtime,
      onClose: function () {
        wsActive = false;
        setLive(false);
        schedule();
      }
    });
  }

  $('fileSel').addEventListener('change', function () {
    name = $('fileSel').value;
    clearTimeout(timer);
    resetStream();
  });

  $('filter').addEventListener('input', renderLog);

  $('follow').addEventListener('change', function () {
    if ($('follow').checked) poll();
    else clearTimeout(timer);
  });

  $('wrap').addEventListener('change', function () {
    $('logBox').classList.toggle('nowrap', !$('wrap').checked);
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

  fetchJSON('/api/logs').then(function (d) {
    populateFiles(d.files);
  }).catch(function () {
    $('logEmpty').hidden = false;
    $('logEmpty').textContent = '无法加载日志文件列表';
  });

  startRealtime();
})();
