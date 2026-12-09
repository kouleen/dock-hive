// 登录/注册全屏视图：浅色简约卡片、Tab 切换、注册邮箱验证码 60s 倒计时。
// 全程 createElement + textContent 渲染，不用 innerHTML 拼接用户输入。
import { login, register, sendVerifyCode } from '../auth.js';
import { toast } from '../ui.js';

const RESEND_SECONDS = 60;

function field(labelText, inputType, name, placeholder, autocomplete) {
  const label = document.createElement('label');
  label.className = 'field';
  const span = document.createElement('span');
  span.textContent = labelText;
  const input = document.createElement('input');
  input.type = inputType;
  input.name = name;
  input.placeholder = placeholder || '';
  input.autocomplete = autocomplete || 'off';
  label.append(span, input);
  return { label, input };
}

// renderLogin 在 container 内渲染认证卡片，登录/注册成功后回调 onAuthed。
export function renderLogin(container, onAuthed) {
  container.innerHTML = '';
  document.body.classList.add('auth-screen');

  const screen = document.createElement('div');
  screen.className = 'auth-screen-inner';

  const card = document.createElement('div');
  card.className = 'panel auth-card';

  const brand = document.createElement('div');
  brand.className = 'auth-brand';
  const logo = document.createElement('span');
  logo.className = 'auth-logo';
  logo.textContent = '⛴';
  const title = document.createElement('div');
  title.className = 'auth-title';
  title.textContent = 'DockHive';
  const subtitle = document.createElement('div');
  subtitle.className = 'auth-subtitle';
  subtitle.textContent = '多机 Docker 管理面板';
  brand.append(logo, title, subtitle);

  // Tab 切换。
  const tabs = document.createElement('div');
  tabs.className = 'auth-tabs';
  const tabLogin = document.createElement('button');
  tabLogin.type = 'button';
  tabLogin.className = 'auth-tab active';
  tabLogin.textContent = '登录';
  const tabRegister = document.createElement('button');
  tabRegister.type = 'button';
  tabRegister.className = 'auth-tab';
  tabRegister.textContent = '注册';
  tabs.append(tabLogin, tabRegister);

  const errorBox = document.createElement('div');
  errorBox.className = 'auth-error';
  errorBox.hidden = true;

  // ---- 登录表单 ----
  const loginForm = document.createElement('form');
  loginForm.className = 'auth-form';
  const loginEmail = field('邮箱', 'email', 'email', 'name@example.com', 'email');
  const loginPassword = field('密码', 'password', 'password', '至少 8 位', 'current-password');
  const loginBtn = document.createElement('button');
  loginBtn.type = 'submit';
  loginBtn.className = 'btn btn-primary auth-submit';
  loginBtn.textContent = '登录';
  loginForm.append(loginEmail.label, loginPassword.label, loginBtn);

  // ---- 注册表单 ----
  const registerForm = document.createElement('form');
  registerForm.className = 'auth-form';
  registerForm.hidden = true;
  const regEmail = field('邮箱', 'email', 'email', 'name@example.com', 'email');
  const regName = field('展示名（可选）', 'text', 'display_name', '昵称');
  const regPassword = field('密码', 'password', 'password', '至少 8 位', 'new-password');

  const codeLabel = document.createElement('label');
  codeLabel.className = 'field';
  const codeSpan = document.createElement('span');
  codeSpan.textContent = '邮箱验证码';
  const codeRow = document.createElement('div');
  codeRow.className = 'auth-code-row';
  const codeInput = document.createElement('input');
  codeInput.type = 'text';
  codeInput.name = 'code';
  codeInput.placeholder = '6 位验证码';
  codeInput.maxLength = 6;
  codeInput.autocomplete = 'one-time-code';
  const sendCodeBtn = document.createElement('button');
  sendCodeBtn.type = 'button';
  sendCodeBtn.className = 'btn auth-code-btn';
  sendCodeBtn.textContent = '发送验证码';
  codeRow.append(codeInput, sendCodeBtn);
  codeLabel.append(codeSpan, codeRow);

  const registerBtn = document.createElement('button');
  registerBtn.type = 'submit';
  registerBtn.className = 'btn btn-primary auth-submit';
  registerBtn.textContent = '注册并登录';
  registerForm.append(regEmail.label, regName.label, regPassword.label, codeLabel, registerBtn);

  card.append(brand, tabs, errorBox, loginForm, registerForm);
  screen.appendChild(card);
  container.appendChild(screen);

  let countdownTimer = null;
  function showError(msg) {
    errorBox.textContent = msg;
    errorBox.hidden = !msg;
  }
  function switchTab(toRegister) {
    showError('');
    tabLogin.classList.toggle('active', !toRegister);
    tabRegister.classList.toggle('active', toRegister);
    loginForm.hidden = toRegister;
    registerForm.hidden = !toRegister;
  }
  tabLogin.onclick = () => switchTab(false);
  tabRegister.onclick = () => switchTab(true);

  function startCountdown() {
    let left = RESEND_SECONDS;
    sendCodeBtn.disabled = true;
    sendCodeBtn.textContent = `${left}s 后重发`;
    countdownTimer = setInterval(() => {
      left -= 1;
      if (left <= 0) {
        clearInterval(countdownTimer);
        countdownTimer = null;
        sendCodeBtn.disabled = false;
        sendCodeBtn.textContent = '发送验证码';
        return;
      }
      sendCodeBtn.textContent = `${left}s 后重发`;
    }, 1000);
  }

  sendCodeBtn.onclick = async () => {
    const email = regEmail.input.value.trim();
    if (!email) {
      showError('请先填写邮箱');
      return;
    }
    sendCodeBtn.disabled = true;
    try {
      await sendVerifyCode(email);
      toast('验证码已发送，请查收邮件', 'success');
      startCountdown();
    } catch (err) {
      sendCodeBtn.disabled = false;
      showError(err.message);
    }
  };

  loginForm.onsubmit = async (e) => {
    e.preventDefault();
    showError('');
    const email = loginEmail.input.value.trim();
    const password = loginPassword.input.value;
    if (!email || !password) {
      showError('请输入邮箱与密码');
      return;
    }
    loginBtn.disabled = true;
    try {
      await login(email, password);
      toast('登录成功', 'success');
      onAuthed();
    } catch (err) {
      showError(err.message);
    } finally {
      loginBtn.disabled = false;
    }
  };

  registerForm.onsubmit = async (e) => {
    e.preventDefault();
    showError('');
    const payload = {
      email: regEmail.input.value.trim(),
      display_name: regName.input.value.trim(),
      password: regPassword.input.value,
      code: codeInput.value.trim(),
    };
    if (!payload.email || !payload.password || !payload.code) {
      showError('邮箱、密码与验证码均为必填');
      return;
    }
    registerBtn.disabled = true;
    try {
      await register(payload);
      toast('注册成功，已自动登录', 'success');
      onAuthed();
    } catch (err) {
      showError(err.message);
    } finally {
      registerBtn.disabled = false;
    }
  };

  // 卸载回调：清理倒计时并移除 auth 屏样式。
  return () => {
    if (countdownTimer) clearInterval(countdownTimer);
    document.body.classList.remove('auth-screen');
  };
}
