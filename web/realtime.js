// realtime.js：WebSocket 连接的公共封装，供各页面共用。
// 统一处理连接建立、指数退避重连（1s 起，上限 10s）与 JSON 消息解析，
// 页面只需提供 onOpen / onMessage / onClose 回调。
(function () {
  'use strict';

  // GomonRealtime 统一管理 WS 连接、指数退避重连与 JSON 消息。
  window.GomonRealtime = {
    connect: function (options) {
      var closed = false;
      var socket = null;
      var retry = 1000;
      var retryTimer = null;

      function schedule() {
        if (closed || document.hidden) return;
        clearTimeout(retryTimer);
        retryTimer = setTimeout(open, retry);
        retry = Math.min(Math.round(retry * 1.7), 10000);
      }

      function open() {
        if (closed || document.hidden) return;
        var scheme = location.protocol === 'https:' ? 'wss://' : 'ws://';
        var url = scheme + location.host + '/ws?channels=' + encodeURIComponent(options.channels);
        try {
          socket = new WebSocket(url);
        } catch (e) {
          if (options.onClose) options.onClose();
          schedule();
          return;
        }
        socket.onopen = function () {
          retry = 1000;
          if (options.onOpen) options.onOpen();
        };
        socket.onmessage = function (event) {
          var msg;
          try { msg = JSON.parse(event.data); } catch (e) { return; }
          if (options.onMessage) options.onMessage(msg);
        };
        socket.onerror = function () { socket.close(); };
        socket.onclose = function () {
          if (closed) return;
          if (options.onClose) options.onClose();
          schedule();
        };
      }

      open();
      return {
        send: function (value) {
          if (!socket || socket.readyState !== WebSocket.OPEN) return false;
          socket.send(JSON.stringify(value));
          return true;
        },
        close: function () {
          closed = true;
          clearTimeout(retryTimer);
          if (socket) {
            socket.onclose = null;
            socket.close();
          }
        }
      };
    }
  };
})();
