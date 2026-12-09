// 用户与角色管理视图：用户 CRUD、启停/重置密码、角色权限编辑、节点授权勾选。
// 仅持有 user:manage 的账号可见此路由（app.js 路由守卫 + 后端接口双重拦截）。
// 全程 textContent/escapeHTML 渲染，不使用 innerHTML 拼接用户输入。
import { api } from '../api.js';
import { openModal, confirmDialog, toast, escapeHTML, formatTime } from '../ui.js';
import { currentUser } from '../auth.js';

let usersCache = [];
let nodesCache = [];

export const usersView = {
  async render(el) {
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="auth-tabs" style="margin:0;max-width:280px">
            <button type="button" class="auth-tab active" data-tab="users">用户管理</button>
            <button type="button" class="auth-tab" data-tab="roles">角色与权限</button>
          </div>
          <div class="spacer"></div>
          <button class="btn btn-primary" id="btnCreateUser">＋ 新建用户</button>
        </div>
        <div class="panel-body" id="adminBody"><div class="loading">加载中…</div></div>
      </div>`;
    el.querySelectorAll('[data-tab]').forEach((tab) => {
      tab.onclick = () => {
        el.querySelectorAll('[data-tab]').forEach((t) => t.classList.toggle('active', t === tab));
        document.getElementById('btnCreateUser').style.display = tab.dataset.tab === 'users' ? '' : 'none';
        if (tab.dataset.tab === 'users') renderUsers();
        else renderRoles();
      };
    });
    document.getElementById('btnCreateUser').onclick = () => userModal(null);
    await renderUsers();
  },
};

async function loadBase() {
  const [users, nodes] = await Promise.all([api.get('/users'), api.get('/nodes')]);
  usersCache = users;
  nodesCache = nodes;
}

function userName(uid) {
  const u = usersCache.find((x) => x.id === uid);
  return u ? (u.display_name || u.email) : (uid ? `用户#${uid}` : '无主节点');
}

// ========== 用户 ==========
async function renderUsers() {
  const box = document.getElementById('adminBody');
  if (!box) return;
  box.innerHTML = '<div class="loading">加载中…</div>';
  try {
    await loadBase();
    const me = currentUser();
    box.innerHTML = `
      <div class="table-wrap">
        <table class="data">
          <thead><tr><th>邮箱</th><th>展示名</th><th>角色</th><th>状态</th><th>创建时间</th><th>操作</th></tr></thead>
          <tbody>
            ${usersCache.map((u) => `
              <tr>
                <td data-label="邮箱" class="mono">${escapeHTML(u.email)}${u.id === me.id ? ' <span class="tag">我</span>' : ''}</td>
                <td data-label="展示名">${escapeHTML(u.display_name || '-')}</td>
                <td data-label="角色">${escapeHTML(u.role_name)}</td>
                <td data-label="状态">
                  <span class="badge ${u.status === 'enabled' ? 'online' : 'offline'}">
                    ${u.status === 'enabled' ? '启用' : '停用'}
                  </span>
                </td>
                <td data-label="创建时间" class="mono">${formatTime(u.created_at)}</td>
                <td data-label="操作" class="actions-cell">
                  <button class="btn btn-sm" data-act="edit" data-id="${u.id}">编辑</button>
                  <button class="btn btn-sm" data-act="nodes" data-id="${u.id}">节点授权</button>
                  <button class="btn btn-sm" data-act="password" data-id="${u.id}">重置密码</button>
                  <button class="btn btn-sm" data-act="toggle" data-id="${u.id}">
                    ${u.status === 'enabled' ? '停用' : '启用'}
                  </button>
                  <button class="btn btn-sm btn-danger" data-act="delete" data-id="${u.id}"
                    ${u.id === me.id ? 'disabled title="不能操作自己"' : ''}>删除</button>
                </td>
              </tr>`).join('')}
          </tbody>
        </table>
      </div>`;
    box.querySelectorAll('button[data-act]').forEach((btn) => {
      if (btn.disabled) return;
      btn.onclick = () => handleUserAction(btn.dataset.act, Number(btn.dataset.id));
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

async function handleUserAction(act, id) {
  const user = usersCache.find((u) => u.id === id);
  if (!user) return;
  if (act === 'edit') return userModal(user);
  if (act === 'nodes') return grantModal('user', user);
  if (act === 'password') return passwordModal(user);
  if (act === 'toggle') return toggleUser(user);
  if (act === 'delete') {
    const confirmed = await confirmDialog({
      title: '删除用户',
      content: `确认删除用户「${user.email}」？其追加节点授权将一并清理，名下节点变为仅管理员可见。`,
      danger: true, confirmText: '删除',
    });
    if (!confirmed) return;
    await api.del(`/users/${id}`);
    toast('用户已删除', 'success');
    return renderUsers();
  }
}

async function toggleUser(user) {
  const next = user.status === 'enabled' ? 'disabled' : 'enabled';
  try {
    await api.put(`/users/${user.id}`, {
      display_name: user.display_name,
      role_id: user.role_id,
      status: next,
    });
    toast(`已${next === 'enabled' ? '启用' : '停用'} ${user.email}`, 'success');
    renderUsers();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

function userModal(user) {
  const isEdit = !!user;
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>邮箱 *</span>
      <input id="umEmail" type="email" placeholder="name@example.com" value="${escapeHTML(user?.email || '')}" ${isEdit ? 'disabled' : ''}/></label>
    <label class="field"><span>展示名</span>
      <input id="umName" placeholder="昵称" value="${escapeHTML(user?.display_name || '')}"/></label>
    <label class="field"><span>角色 *</span><select id="umRole"></select></label>
    ${isEdit ? `
    <label class="field"><span>状态</span>
      <select id="umStatus">
        <option value="enabled" ${user.status === 'enabled' ? 'selected' : ''}>启用</option>
        <option value="disabled" ${user.status === 'disabled' ? 'selected' : ''}>停用</option>
      </select></label>` : ''}
    ${!isEdit ? '<label class="field"><span>初始密码 *<span class="hint">至少 8 位，首次登录后可自行修改</span></span><input id="umPassword" type="password" autocomplete="new-password"/></label>' : ''}
    <div id="umError" class="auth-error" hidden></div>`;

  const modal = openModal({ title: isEdit ? '编辑用户' : '新建用户', body: form });
  const roleSelect = form.querySelector('#umRole');
  api.get('/roles').then((roles) => {
    roleSelect.innerHTML = roles
      .map((r) => `<option value="${r.id}" ${user && r.id === user.role_id ? 'selected' : ''}>${escapeHTML(r.name)}</option>`)
      .join('');
  });

  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const saveBtn = document.createElement('button');
  saveBtn.className = 'btn btn-primary';
  saveBtn.textContent = '保存';
  footer.append(cancelBtn, saveBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;

  saveBtn.onclick = async () => {
    const errBox = form.querySelector('#umError');
    errBox.hidden = true;
    try {
      if (isEdit) {
        await api.put(`/users/${user.id}`, {
          display_name: form.querySelector('#umName').value.trim(),
          role_id: Number(roleSelect.value),
          status: form.querySelector('#umStatus').value,
        });
      } else {
        await api.post('/users', {
          email: form.querySelector('#umEmail').value.trim(),
          display_name: form.querySelector('#umName').value.trim(),
          role_id: Number(roleSelect.value),
          password: form.querySelector('#umPassword').value,
        });
      }
      toast(isEdit ? '用户已更新' : '用户已创建', 'success');
      modal.close();
      renderUsers();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

function passwordModal(user) {
  const form = document.createElement('div');
  form.innerHTML = `
    <p class="muted" style="margin-top:0">为「${escapeHTML(user.email)}」设置新密码，至少 8 位。</p>
    <label class="field"><span>新密码 *</span>
      <input id="rpInput" type="password" autocomplete="new-password"/></label>
    <div id="rpError" class="auth-error" hidden></div>`;
  const modal = openModal({ title: '重置密码', body: form });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const okBtn = document.createElement('button');
  okBtn.className = 'btn btn-primary';
  okBtn.textContent = '确认重置';
  footer.append(cancelBtn, okBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;
  okBtn.onclick = async () => {
    const errBox = form.querySelector('#rpError');
    errBox.hidden = true;
    try {
      await api.post(`/users/${user.id}/password`, { password: form.querySelector('#rpInput').value });
      toast('密码已重置', 'success');
      modal.close();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

// ========== 角色 ==========
async function renderRoles() {
  const box = document.getElementById('adminBody');
  if (!box) return;
  box.innerHTML = '<div class="loading">加载中…</div>';
  try {
    const roles = await api.get('/roles');
    box.innerHTML = `
      <div class="table-wrap">
        <table class="data">
          <thead><tr><th>角色</th><th>标识</th><th>类型</th><th>权限点数</th><th>操作</th></tr></thead>
          <tbody>
            ${roles.map((r) => `
              <tr>
                <td data-label="角色"><b>${escapeHTML(r.name)}</b></td>
                <td data-label="标识" class="mono">${escapeHTML(r.code)}</td>
                <td data-label="类型">${r.built_in ? '<span class="tag">内置</span>' : '<span class="tag">自定义</span>'}</td>
                <td data-label="权限点数">${r.permissions.length}</td>
                <td data-label="操作" class="actions-cell">
                  <button class="btn btn-sm" data-act="perms" data-id="${r.id}">编辑权限</button>
                  <button class="btn btn-sm" data-act="nodes" data-id="${r.id}">节点授权</button>
                </td>
              </tr>`).join('')}
          </tbody>
        </table>
      </div>`;
    box.querySelectorAll('button[data-act]').forEach((btn) => {
      btn.onclick = () => {
        const role = roles.find((r) => r.id === Number(btn.dataset.id));
        if (btn.dataset.act === 'perms') rolePermModal(role);
        else grantModal('role', role);
      };
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

async function rolePermModal(role) {
  const catalog = await api.get('/roles/catalog');
  const form = document.createElement('div');
  const desc = document.createElement('p');
  desc.className = 'muted';
  desc.style.marginTop = '0';
  desc.textContent = `勾选「${role.name}」拥有的权限点，保存后该角色用户下一次请求即按新集合鉴权。`;
  form.appendChild(desc);

  const groups = document.createElement('div');
  groups.className = 'perm-groups';
  catalog.groups.forEach((g) => {
    const section = document.createElement('div');
    section.className = 'perm-group';
    const head = document.createElement('div');
    head.className = 'perm-group-title';
    head.textContent = g.label;
    section.appendChild(head);
    g.permissions.forEach((p) => {
      const label = document.createElement('label');
      label.className = 'switch perm-item';
      const input = document.createElement('input');
      input.type = 'checkbox';
      input.value = p;
      input.checked = role.permissions.includes(p);
      const track = document.createElement('span');
      track.className = 'track';
      const text = document.createElement('span');
      text.className = 'switch-label';
      text.textContent = catalog.labels[p] || p;
      label.append(input, track, text);
      section.appendChild(label);
    });
    groups.appendChild(section);
  });
  form.appendChild(groups);
  const errBox = document.createElement('div');
  errBox.className = 'auth-error';
  errBox.hidden = true;
  form.appendChild(errBox);

  const modal = openModal({ title: `编辑权限 · ${role.name}`, body: form, wide: true });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const saveBtn = document.createElement('button');
  saveBtn.className = 'btn btn-primary';
  saveBtn.textContent = '保存';
  footer.append(cancelBtn, saveBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;
  saveBtn.onclick = async () => {
    const perms = [...form.querySelectorAll('input:checked')].map((i) => i.value);
    try {
      await api.put(`/roles/${role.id}/permissions`, { permissions: perms });
      toast('角色权限已更新，下次请求生效', 'success');
      modal.close();
      renderRoles();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

// grantModal 角色/用户的节点授权全量覆盖勾选弹窗，节点标注 owner。
async function grantModal(kind, subject) {
  const isRole = kind === 'role';
  const basePath = isRole ? `/roles/${subject.id}/nodes` : `/users/${subject.id}/nodes`;
  const [granted] = await Promise.all([api.get(basePath)]);
  const selected = new Set(granted.node_ids || []);
  if (!nodesCache.length) await loadBase();

  const form = document.createElement('div');
  const desc = document.createElement('p');
  desc.className = 'muted';
  desc.style.marginTop = '0';
  desc.textContent = isRole
    ? `角色「${subject.name}」内的所有用户将继承勾选节点的访问权。`
    : `在角色继承之外，为用户「${subject.email}」追加勾选节点的访问权。`;
  form.appendChild(desc);

  if (!nodesCache.length) {
    const empty = document.createElement('div');
    empty.className = 'empty';
    empty.textContent = '当前没有可选节点';
    form.appendChild(empty);
  }
  const list = document.createElement('div');
  list.className = 'grant-list';
  nodesCache.forEach((n) => {
    const label = document.createElement('label');
    label.className = 'switch perm-item';
    const input = document.createElement('input');
    input.type = 'checkbox';
    input.value = String(n.id);
    input.checked = selected.has(n.id);
    const track = document.createElement('span');
    track.className = 'track';
    const text = document.createElement('span');
    text.className = 'switch-label';
    text.textContent = `${n.name}（owner：${userName(n.created_by)}）`;
    label.append(input, track, text);
    list.appendChild(label);
  });
  form.appendChild(list);

  const modal = openModal({ title: isRole ? `角色节点授权 · ${subject.name}` : `用户节点授权 · ${subject.email}`, body: form });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const saveBtn = document.createElement('button');
  saveBtn.className = 'btn btn-primary';
  saveBtn.textContent = '保存授权';
  footer.append(cancelBtn, saveBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;
  saveBtn.onclick = async () => {
    const ids = [...form.querySelectorAll('input:checked')].map((i) => Number(i.value));
    try {
      await api.put(basePath, { node_ids: ids });
      toast('节点授权已更新，下次请求生效', 'success');
      modal.close();
    } catch (err) {
      toast(err.message, 'error', 5000);
    }
  };
}
