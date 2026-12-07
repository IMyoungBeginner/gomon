// trend.js：趋势页逻辑。按 1/5/15/60 分钟区间读取历史采样点，
// 用 Canvas 自绘 CPU/内存/负载/网络折线，并提供 CSV 导出链接。
(function () {
  'use strict';

  var $ = function (id) { return document.getElementById(id); };
  var rangeMin = 60;
  var timer = null;
  var lastData = null;

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n <= 0) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB'];
    var i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    var digits = n >= 100 ? 0 : n >= 10 ? 1 : 2;
    return n.toFixed(digits) + ' ' + units[i];
  }

  function fmtRate(n) { return fmtBytes(n) + '/s'; }

  function fmtDur(sec) {
    sec = Math.max(0, Math.floor(Number(sec) || 0));
    var d = Math.floor(sec / 86400);
    var h = Math.floor((sec % 86400) / 3600);
    var m = Math.floor((sec % 3600) / 60);
    if (d > 0) return d + ' 天 ' + h + ' 小时';
    if (h > 0) return h + ' 小时 ' + m + ' 分';
    return m + ' 分 ' + (sec % 60) + ' 秒';
  }

  function fmtTime(ts) {
    return new Date(ts * 1000).toLocaleTimeString('zh-CN', { hour12: false });
  }

  function drawChart(canvas, points, series, max, yFormat) {
    if (!canvas) return;
    var dpr = window.devicePixelRatio || 1;
    var w = canvas.clientWidth || 600;
    var h = canvas.clientHeight || 160;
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

    var padB = 16;
    var plotH = h - padB;
    ctx.strokeStyle = 'rgba(255,255,255,0.05)';
    ctx.lineWidth = 1;
    for (var g = 0; g < 4; g++) {
      var gy = Math.round(plotH * g / 4) + 0.5;
      ctx.beginPath();
      ctx.moveTo(0, gy);
      ctx.lineTo(w, gy);
      ctx.stroke();
    }

    ctx.fillStyle = '#5d6a78';
    ctx.font = '10px ui-monospace, SFMono-Regular, Menlo, Consolas, monospace';
    ctx.textAlign = 'left';
    ctx.fillText(yFormat(max), 2, 10);

    max = Math.max(Number(max) || 0, 1);
    var n = points.length;
    if (n >= 2) {
      var stepX = w / (n - 1);
      series.forEach(function (s) {
        var pts = [];
        for (var i = 0; i < n; i++) {
          var v = Math.min(Number(s.key(points[i])) || 0, max);
          pts.push([i * stepX, plotH - 3 - (v / max) * (plotH - 10)]);
        }
        var grad = ctx.createLinearGradient(0, 0, 0, plotH);
        grad.addColorStop(0, s.fill);
        grad.addColorStop(1, 'rgba(0,0,0,0)');
        ctx.beginPath();
        ctx.moveTo(pts[0][0], plotH);
        for (var i = 0; i < pts.length; i++) ctx.lineTo(pts[i][0], pts[i][1]);
        ctx.lineTo(pts[pts.length - 1][0], plotH);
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
      });

      ctx.fillStyle = '#5d6a78';
      ctx.textAlign = 'left';
      ctx.fillText(fmtTime(points[0].ts), 2, h - 3);
      ctx.textAlign = 'right';
      ctx.fillText(fmtTime(points[n - 1].ts), w - 2, h - 3);
    } else {
      ctx.fillStyle = '#5d6a78';
      ctx.textAlign = 'center';
      ctx.fillText('数据不足', w / 2, plotH / 2);
    }
  }

  function maxOf(points, keys) {
    var max = 0;
    points.forEach(function (p) {
      keys.forEach(function (k) {
        var v = Number(p[k]) || 0;
        if (v > max) max = v;
      });
    });
    return max;
  }

  function render(data) {
    lastData = data;
    var points = data.points || [];
    var last = points[points.length - 1] || {};
    $('pointCount').textContent = points.length + ' 个采样点 · 间隔 ' + (data.interval || 5) + 's';

    $('cpuNow').textContent = Number(last.cpu || 0).toFixed(1) + '%';
    $('cpuNow').className = 'stat' + (last.cpu >= 90 ? ' crit' : last.cpu >= 75 ? ' warn' : '');
    $('memNow').textContent = Number(last.mem || 0).toFixed(1) + '%';
    $('memNow').className = 'stat' + (last.mem >= 92 ? ' crit' : last.mem >= 80 ? ' warn' : '');
    $('loadNow').textContent = Number(last.load || 0).toFixed(2);
    $('netNow').textContent = '↓ ' + fmtRate(last.rx) + '  ↑ ' + fmtRate(last.tx);

    drawChart($('cpuChart'), points, [
      { key: function (p) { return p.cpu; }, color: '#4f9cff', fill: 'rgba(79,156,255,0.2)' }
    ], 100, function (v) { return v + '%'; });

    drawChart($('memChart'), points, [
      { key: function (p) { return p.mem; }, color: '#a371f7', fill: 'rgba(163,113,247,0.18)' }
    ], 100, function (v) { return v + '%'; });

    var loadMax = Math.max(1, maxOf(points, ['load'])) * 1.15;
    drawChart($('loadChart'), points, [
      { key: function (p) { return p.load; }, color: '#3fb950', fill: 'rgba(63,185,80,0.16)' }
    ], loadMax, function (v) { return v.toFixed(2); });

    var netMax = Math.max(1024, maxOf(points, ['rx', 'tx'])) * 1.15;
    drawChart($('netChart'), points, [
      { key: function (p) { return p.rx; }, color: '#4f9cff', fill: 'rgba(79,156,255,0.16)' },
      { key: function (p) { return p.tx; }, color: '#f0883e', fill: 'rgba(240,136,62,0.12)' }
    ], netMax, fmtRate);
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
      $('live').textContent = '已同步';
      $('live').className = 'badge live';
    } else {
      pulse.classList.remove('live');
      $('live').textContent = '已断开';
      $('live').className = 'badge err';
    }
  }

  function schedule() {
    clearTimeout(timer);
    if (!document.hidden) timer = setTimeout(load, 10000);
  }

  function load() {
    fetchJSON('/api/history?minutes=' + rangeMin).then(function (d) {
      render(d);
      setLive(true);
    }).catch(function () {
      setLive(false);
    });

    fetchJSON('/api/stat').then(function (d) {
      $('hostName').textContent = (d.host && d.host.name) || '--';
      $('hostOS').textContent = [(d.host && d.host.os), (d.host && d.host.kernel)].filter(Boolean).join(' · ') || '--';
      $('uptime').textContent = fmtDur(d.uptime);
      $('updated').textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    }).catch(function () {
      $('updated').textContent = '--';
    }).then(schedule);
  }

  $('rangeSeg').addEventListener('click', function (e) {
    var btn = e.target.closest('button[data-min]');
    if (!btn) return;
    rangeMin = Number(btn.getAttribute('data-min')) || 60;
    Array.prototype.forEach.call($('rangeSeg').children, function (b) {
      b.classList.toggle('on', b === btn);
    });
    var csv = $('csvLink');
    if (csv) csv.href = '/api/export?type=trend&minutes=' + rangeMin;
    clearTimeout(timer);
    load();
  });

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) {
      clearTimeout(timer);
    } else {
      load();
    }
  });

  window.addEventListener('resize', function () {
    clearTimeout(window.__trendResize);
    window.__trendResize = setTimeout(function () {
      if (lastData) render(lastData);
    }, 150);
  });

  load();
})();
