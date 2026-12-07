// 登录页交互：切换密码明文显示。
(function () {
  'use strict';

  var btn = document.getElementById('reveal');
  var input = document.getElementById('password');
  if (!btn || !input) return;

  function apply(show) {
    input.type = show ? 'text' : 'password';
    btn.classList.toggle('on', show);
    btn.setAttribute('aria-pressed', show ? 'true' : 'false');
    btn.setAttribute('aria-label', show ? '隐藏密码' : '显示密码');
  }

  btn.addEventListener('click', function () {
    apply(input.type === 'password');
    input.focus();
  });
})();
