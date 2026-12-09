// 认证状态中心：token 持久化、当前用户与权限点、登录/注册/登出。
// 权限判断的唯一可信来源是后端 /auth/me 下发的 permissions 数组，
// 前端不得按角色名自行推断权限。
import { api, getToken, setToken, clearToken } from './api.js';

const authState = {
  user: null,
  permissions: [],
};

export function currentUser() {
  return authState.user;
}

export function permissions() {
  return authState.permissions;
}

// hasPermission 全局权限 gating 的唯一入口；未登录或无权限点一律拒绝。
export function hasPermission(perm) {
  return !!perm && authState.permissions.includes(perm);
}

export function isAuthenticated() {
  return !!getToken() && !!authState.user;
}

function applyAuthResult(result) {
  setToken(result.token);
  authState.user = result.user;
  authState.permissions = Array.isArray(result.permissions) ? result.permissions : [];
  return result;
}

// fetchMe 启动时用存量 token 拉取当前用户；401 由 api 层统一处理。
export async function fetchMe() {
  const result = await api.get('/auth/me');
  applyAuthResult(result);
  return result;
}

export async function login(email, password) {
  const result = await api.post('/auth/login', { email, password });
  return applyAuthResult(result);
}

export async function register(payload) {
  const result = await api.post('/auth/register', payload);
  return applyAuthResult(result);
}

export async function sendVerifyCode(email) {
  return api.post('/auth/send-code', { email });
}

// logout 通知后端销毁会话，无论成功与否都清本地状态。
export async function logout() {
  try {
    await api.post('/auth/logout', {});
  } finally {
    resetSession();
  }
}

// resetSession 仅清本地状态，用于 401 守卫等被动失效场景。
export function resetSession() {
  clearToken();
  authState.user = null;
  authState.permissions = [];
}
