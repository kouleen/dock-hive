// 通用 UI 工具：toast、模态框、确认框、格式化、DOM 辅助。
// 全程不使用原生 alert/confirm，保证交互风格统一。

const modalRoot = () => document.getElementById('modalRoot');
const toastRoot = () => document.getElementById('toastRoot');

export function toast(message, type = 'info', duration = 3200) {
  const el = document.createElement('div');
  el.className = `toast ${type}`;
  el.textContent = message;
  toastRoot().appendChild(el);
  setTimeout(() => {
    el.style.opacity = '0';
    el.style.transition = 'opacity .25s';
    setTimeout(() => el.remove(), 260);
  }, duration);
}

// openModal 返回关闭函数；body 为 DOM 节点或 HTML 字符串。
// onClose 可选，弹窗以任意方式关闭（✕/遮罩/Esc/主动 close）后触发一次。
// fullscreen=true 时在头部 ✕ 之前渲染铺满/恢复图标按钮：唯一事实源是 .modal.fullscreen 类，
// 尺寸完全由 CSS 决定（JS 不写死宽高、不用 setTimeout 猜布局），切换后同步重排，
// onFullscreen(fs) 回调里读取 scrollHeight 即可拿到确定的新尺寸。
export function openModal({ title, body, footer, wide = false, fullscreen = false, onFullscreen, onClose }) {
  const mask = document.createElement('div');
  mask.className = 'modal-mask';
  const modal = document.createElement('div');
  modal.className = 'modal' + (wide ? ' wide' : '');

  const head = document.createElement('div');
  head.className = 'modal-head';
  const titleEl = document.createElement('div');
  titleEl.className = 'title';
  titleEl.textContent = title;
  const closeBtn = document.createElement('button');
  closeBtn.className = 'btn btn-ghost btn-sm';
  closeBtn.textContent = '✕';

  let fsBtn = null;
  if (fullscreen) {
    fsBtn = document.createElement('button');
    fsBtn.type = 'button';
    fsBtn.className = 'btn btn-ghost btn-sm modal-icon-btn';
    const syncFsBtn = () => {
      const fs = modal.classList.contains('fullscreen');
      fsBtn.innerHTML = fs ? ICON_FS_COMPRESS : ICON_FS_EXPAND;
      fsBtn.title = fs ? '恢复原弹窗尺寸' : '铺满屏幕展示日志';
      fsBtn.setAttribute('aria-label', fs ? '恢复小窗' : '大窗口');
      fsBtn.setAttribute('aria-pressed', String(fs));
    };
    fsBtn.addEventListener('click', () => {
      modal.classList.toggle('fullscreen');
      syncFsBtn();
      onFullscreen?.(modal.classList.contains('fullscreen'));
    });
    syncFsBtn();
    head.append(titleEl, fsBtn, closeBtn);
  } else {
    head.append(titleEl, closeBtn);
  }

  const bodyEl = document.createElement('div');
  bodyEl.className = 'modal-body';
  if (typeof body === 'string') bodyEl.innerHTML = body;
  else if (body) bodyEl.appendChild(body);

  modal.appendChild(head);
  modal.appendChild(bodyEl);

  const close = () => {
    if (!mask.isConnected) return;
    mask.remove();
    document.removeEventListener('keydown', onKey);
    // 仅当最后一个弹窗关闭时才释放背景锁，兼容 confirm 等嵌套弹窗叠加的场景。
    if (!modalRoot().querySelector('.modal-mask')) {
      document.body.classList.remove('modal-open');
      document.body.style.paddingRight = '';
    }
    onClose?.();
  };
  closeBtn.onclick = close;
  mask.addEventListener('click', (e) => { if (e.target === mask) close(); });
  function onKey(e) { if (e.key === 'Escape') close(); }
  document.addEventListener('keydown', onKey);

  if (footer) {
    const foot = document.createElement('div');
    foot.className = 'modal-foot';
    if (typeof footer === 'string') foot.innerHTML = footer;
    else foot.appendChild(footer);
    modal.appendChild(foot);
  }
  mask.appendChild(modal);
  modalRoot().appendChild(mask);
  // 锁定背景滚动：弹窗打开期间禁止底层页面滚动。否则当弹窗内滚动区内容不足一屏
  // （如日志只有几行）无法内部滚动时，滚轮/触摸会链式冒泡带动背景页一起滚动。
  // paddingRight 补偿被隐藏的滚动条宽度，避免正文横向抖动。
  const scrollbarWidth = window.innerWidth - document.documentElement.clientWidth;
  document.body.classList.add('modal-open');
  if (scrollbarWidth > 0) document.body.style.paddingRight = `${scrollbarWidth}px`;
  return { close, bodyEl, modal };
}

// 弹窗头部的铺满/恢复图标：向外四角箭头=进入大窗口，向内四角箭头=恢复原尺寸。
// 线性描边风格与头部 ✕ 按钮一致，颜色跟随 currentColor。
const ICON_FS_EXPAND = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 3H5a2 2 0 0 0-2 2v3"/><path d="M21 8V5a2 2 0 0 0-2-2h-3"/><path d="M3 16v3a2 2 0 0 0 2 2h3"/><path d="M16 21h3a2 2 0 0 0 2-2v-3"/></svg>';
const ICON_FS_COMPRESS = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 3v3a2 2 0 0 1-2 2H3"/><path d="M21 8h-3a2 2 0 0 1-2-2V3"/><path d="M3 16h3a2 2 0 0 1 2 2v3"/><path d="M16 21v-3a2 2 0 0 1 2-2h3"/></svg>';

// confirmDialog 返回 Promise<boolean>，danger=true 时主按钮标红。
export function confirmDialog({ title = '确认操作', content = '', danger = false, confirmText = '确认' }) {
  return new Promise((resolve) => {
    const footer = document.createElement('div');
    const cancelBtn = document.createElement('button');
    cancelBtn.className = 'btn';
    cancelBtn.textContent = '取消';
    const okBtn = document.createElement('button');
    okBtn.className = 'btn ' + (danger ? 'btn-danger' : 'btn-primary');
    okBtn.textContent = confirmText;
    footer.append(cancelBtn, okBtn);

    const { close } = openModal({ title, body: `<p style="margin:4px 0;color:var(--text-2)">${escapeHTML(content)}</p>`, footer });
    cancelBtn.onclick = () => { close(); resolve(false); };
    okBtn.onclick = () => { close(); resolve(true); };
  });
}

export function escapeHTML(s) {
  return String(s ?? '').replace(/[&<>"']/g, (ch) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[ch]));
}

export function formatBytes(bytes) {
  if (bytes === null || bytes === undefined || Number.isNaN(bytes)) return '-';
  if (bytes === 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  return `${(bytes / 1024 ** i).toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

export function formatTime(iso) {
  if (!iso) return '-';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '-';
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function debounce(fn, wait = 300) {
  let timer;
  return (...args) => {
    clearTimeout(timer);
    timer = setTimeout(() => fn(...args), wait);
  };
}

export function downloadText(filename, text) {
  const blob = new Blob([text], { type: 'text/plain;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  URL.revokeObjectURL(url);
}

// meterLevel 根据百分比返回资源条样式等级。
export function meterLevel(percent) {
  if (percent >= 90) return 'danger';
  if (percent >= 70) return 'warn';
  return '';
}

export function statusBadge(status) {
  const key = (status || 'unknown').toLowerCase();
  return `<span class="badge ${escapeHTML(key)}">${escapeHTML(status || 'unknown')}</span>`;
}
