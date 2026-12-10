// 统一的后端请求封装：解析 {code,message,data} 包裹，失败抛出 Error。
// 鉴权职责：自动注入 Bearer token；401 统一清会话并触发登录视图（由 app.js 注册回调）。

const TOKEN_KEY = 'dockhive.token';

// 401 处理器，由 app.js 启动时注册；避免与 auth.js 形成循环依赖。
let unauthorizedHandler = null;
export function setUnauthorizedHandler(fn) {
  unauthorizedHandler = fn;
}

// handleUnauthorized 统一的 401 收敛：清本地会话并触发登录视图。
// 普通 JSON 请求在 request 内调用；镜像拉取等裸 fetch 流式接口也要显式调用，
// 否则流式请求绕过封装会漏掉「token 失效自动登出」语义。
export function handleUnauthorized() {
  clearToken();
  if (typeof unauthorizedHandler === 'function') unauthorizedHandler();
}

export function getToken() {
  return localStorage.getItem(TOKEN_KEY) || '';
}

export function setToken(token) {
  if (token) localStorage.setItem(TOKEN_KEY, token);
}

export function clearToken() {
  localStorage.removeItem(TOKEN_KEY);
}

async function request(path, options = {}) {
  const opts = { headers: {}, ...options };
  if (opts.body !== undefined && !(opts.body instanceof FormData)) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(opts.body);
  }
  const token = getToken();
  if (token) opts.headers.Authorization = `Bearer ${token}`;

  const resp = await fetch('/api' + path, opts);
  let payload = null;
  try {
    payload = await resp.json();
  } catch {
    /* 非 JSON 响应（如流式接口误用），交给状态码判断 */
  }
  if (resp.status === 401) {
    // token 缺失/失效/被登出：清本地会话并切登录页，避免后续请求继续 401 刷屏。
    handleUnauthorized();
    throw new Error(payload?.message || '登录已失效，请重新登录');
  }
  if (!resp.ok || (payload && payload.code !== 0)) {
    throw new Error(payload?.message || `请求失败 (HTTP ${resp.status})`);
  }
  return payload ? payload.data : null;
}

export const api = {
  get: (path) => request(path),
  post: (path, body) => request(path, { method: 'POST', body }),
  put: (path, body) => request(path, { method: 'PUT', body }),
  del: (path) => request(path, { method: 'DELETE' }),
};

// 读取 SSE/流式 URL：EventSource 无法自定义请求头，会话 token 走 query 参数通道。
export function eventSourceURL(path) {
  const url = '/api' + path;
  const token = getToken();
  if (!token) return url;
  return url + (path.includes('?') ? '&' : '?') + 'access_token=' + encodeURIComponent(token);
}
