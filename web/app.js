const state = { config: null, session: null, files: [] };

const elements = {
  loginView: document.querySelector('#login-view'),
  appView: document.querySelector('#app-view'),
  loginForm: document.querySelector('#login-form'),
  loginButton: document.querySelector('#login-button'),
  loginError: document.querySelector('#login-error'),
  site: document.querySelector('#site'),
  apiKey: document.querySelector('#api-key'),
  toggleKey: document.querySelector('#toggle-key'),
  logoutButton: document.querySelector('#logout-button'),
  dropZone: document.querySelector('#drop-zone'),
  fileInput: document.querySelector('#file-input'),
  queue: document.querySelector('#queue'),
  fileList: document.querySelector('#file-list'),
  fileCount: document.querySelector('#file-count'),
  toast: document.querySelector('#toast'),
};

function showToast(message) {
  elements.toast.textContent = message;
  elements.toast.hidden = false;
  window.clearTimeout(showToast.timer);
  showToast.timer = window.setTimeout(() => { elements.toast.hidden = true; }, 2600);
}

async function api(path, options = {}) {
  const headers = new Headers(options.headers || {});
  if (state.session?.csrf_token && options.method && options.method !== 'GET') {
    headers.set('X-CSRF-Token', state.session.csrf_token);
  }
  const response = await fetch(path, { credentials: 'same-origin', ...options, headers });
  const payload = await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(payload.error || '请求失败，请稍后重试');
    error.status = response.status;
    throw error;
  }
  return payload;
}

function showLogin() {
  state.session = null;
  state.files = [];
  elements.appView.hidden = true;
  elements.loginView.hidden = false;
  elements.apiKey.value = '';
}

function showApp(session) {
  state.session = session;
  elements.loginView.hidden = true;
  elements.appView.hidden = false;
  document.querySelector('#session-site').textContent = session.site_label;
  document.querySelector('#max-size-label').textContent = `单个文件最大 ${formatBytes(session.max_upload_bytes)}`;
  document.querySelector('#retention-label').textContent = `保存 ${session.retention_hours} 小时`;
}

function formatBytes(bytes) {
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KB`;
  return `${Math.round(bytes / 1024 / 1024)} MB`;
}

function formatExpiry(value) {
  return new Intl.DateTimeFormat('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }).format(new Date(value));
}

function extensionOf(name) {
  const index = name.lastIndexOf('.');
  return index > 0 ? name.slice(index).toLowerCase() : '';
}

function typeLabel(contentType) {
  if (contentType.startsWith('image/')) return 'IMG';
  if (contentType.startsWith('video/')) return 'VID';
  return 'AUD';
}

function renderFiles() {
  elements.fileCount.textContent = `${state.files.length} 个文件`;
  elements.fileList.replaceChildren();
  if (state.files.length === 0) {
    const empty = document.createElement('div');
    empty.className = 'empty-state';
    const symbol = document.createElement('span');
    symbol.setAttribute('aria-hidden', 'true');
    symbol.textContent = '□';
    const message = document.createElement('p');
    message.textContent = '还没有上传文件';
    empty.append(symbol, message);
    elements.fileList.append(empty);
    return;
  }
  const sorted = [...state.files].sort((a, b) => new Date(b.expires_at) - new Date(a.expires_at));
  for (const item of sorted) {
    const row = document.createElement('article');
    row.className = 'file-row';

    const badge = document.createElement('div');
    badge.className = 'file-type';
    badge.textContent = typeLabel(item.content_type);

    const preview = document.createElement('div');
    preview.className = 'media-preview';
    let media;
    if (item.content_type.startsWith('image/')) {
      media = document.createElement('img');
      media.alt = '已上传图片预览';
      media.loading = 'lazy';
    } else if (item.content_type.startsWith('video/')) {
      media = document.createElement('video');
      media.controls = true;
      media.preload = 'metadata';
    } else {
      media = document.createElement('audio');
      media.controls = true;
      media.preload = 'metadata';
    }
    media.src = item.url;
    preview.append(media);

    const meta = document.createElement('div');
    meta.className = 'file-meta';
    const link = document.createElement('a');
    link.href = item.url;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.textContent = item.url;
    const detail = document.createElement('small');
    detail.textContent = `${formatBytes(item.size)} · ${formatExpiry(item.expires_at)} 到期`;
    meta.append(link, detail);

    const actions = document.createElement('div');
    actions.className = 'file-actions';
    const copy = document.createElement('button');
    copy.type = 'button';
    copy.textContent = '复制链接';
    copy.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(item.url);
        showToast('链接已复制');
      } catch {
        showToast('复制失败，请打开链接后手动复制');
      }
    });
    const remove = document.createElement('button');
    remove.type = 'button';
    remove.className = 'delete';
    remove.textContent = '删除';
    remove.addEventListener('click', () => deleteFile(item, remove));
    actions.append(copy, remove);
    row.append(preview, badge, meta, actions);
    elements.fileList.append(row);
  }
}

async function loadFiles() {
  const payload = await api('/api/files');
  state.files = payload.items || [];
  renderFiles();
}

async function deleteFile(item, button) {
  button.disabled = true;
  try {
    await api('/api/files', {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: item.key }),
    });
    state.files = state.files.filter((candidate) => candidate.key !== item.key);
    renderFiles();
    showToast('文件已删除');
  } catch (error) {
    button.disabled = false;
    showToast(error.message);
  }
}

function queueRow(file) {
  const row = document.createElement('div');
  row.className = 'queue-item';
  const top = document.createElement('div');
  top.className = 'queue-top';
  const name = document.createElement('strong');
  name.textContent = file.name;
  const status = document.createElement('span');
  status.textContent = '等待上传';
  top.append(name, status);
  const progress = document.createElement('div');
  progress.className = 'progress';
  const bar = document.createElement('span');
  progress.append(bar);
  row.append(top, progress);
  elements.queue.append(row);
  return { row, status, bar };
}

function uploadOne(file, view) {
  return new Promise((resolve) => {
    const request = new XMLHttpRequest();
    request.open('POST', '/api/files');
    request.withCredentials = true;
    request.setRequestHeader('X-CSRF-Token', state.session.csrf_token);
    request.setRequestHeader('X-File-Extension', extensionOf(file.name));
    request.setRequestHeader('Content-Type', file.type || 'application/octet-stream');
    request.upload.addEventListener('progress', (event) => {
      if (!event.lengthComputable) return;
      const percent = Math.round((event.loaded / event.total) * 100);
      view.bar.style.width = `${percent}%`;
      view.status.textContent = `${percent}%`;
    });
    request.addEventListener('load', () => {
      let payload = {};
      try { payload = JSON.parse(request.responseText); } catch {}
      if (request.status >= 200 && request.status < 300) {
        view.bar.style.width = '100%';
        view.status.textContent = '已完成';
        state.files.push(payload);
        renderFiles();
      } else {
        view.row.classList.add('error');
        view.status.textContent = payload.error || '上传失败';
        if (request.status === 401) showLogin();
      }
      resolve();
    });
    request.addEventListener('error', () => {
      view.row.classList.add('error');
      view.status.textContent = '网络错误';
      resolve();
    });
    request.send(file);
  });
}

async function uploadFiles(fileList) {
  const files = [...fileList];
  if (!state.session || files.length === 0) return;
  for (const file of files) {
    const view = queueRow(file);
    if (file.size <= 0 || file.size > state.session.max_upload_bytes) {
      view.row.classList.add('error');
      view.status.textContent = '文件大小超出限制';
      continue;
    }
    await uploadOne(file, view);
  }
  elements.fileInput.value = '';
}

elements.loginForm.addEventListener('submit', async (event) => {
  event.preventDefault();
  elements.loginError.hidden = true;
  elements.loginButton.disabled = true;
  elements.loginButton.textContent = '正在验证…';
  const data = new FormData(elements.loginForm);
  try {
    const session = await api('/api/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ site: data.get('site'), api_key: data.get('api_key') }),
    });
    showApp(session);
    await loadFiles();
  } catch (error) {
    elements.loginError.textContent = error.message;
    elements.loginError.hidden = false;
  } finally {
    elements.loginButton.disabled = false;
    elements.loginButton.textContent = '验证并进入';
    elements.apiKey.value = '';
  }
});

elements.toggleKey.addEventListener('click', () => {
  const visible = elements.apiKey.type === 'text';
  elements.apiKey.type = visible ? 'password' : 'text';
  elements.toggleKey.textContent = visible ? '显示' : '隐藏';
  elements.toggleKey.setAttribute('aria-label', visible ? '显示 API Key' : '隐藏 API Key');
  elements.toggleKey.setAttribute('aria-pressed', String(!visible));
});

elements.logoutButton.addEventListener('click', async () => {
  try { await api('/api/logout', { method: 'POST' }); } catch {}
  showLogin();
});

elements.dropZone.addEventListener('click', () => elements.fileInput.click());
elements.dropZone.addEventListener('keydown', (event) => {
  if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault();
    elements.fileInput.click();
  }
});
elements.fileInput.addEventListener('change', () => uploadFiles(elements.fileInput.files));
for (const eventName of ['dragenter', 'dragover']) {
  elements.dropZone.addEventListener(eventName, (event) => {
    event.preventDefault();
    elements.dropZone.classList.add('dragging');
  });
}
for (const eventName of ['dragleave', 'drop']) {
  elements.dropZone.addEventListener(eventName, (event) => {
    event.preventDefault();
    elements.dropZone.classList.remove('dragging');
  });
}
elements.dropZone.addEventListener('drop', (event) => uploadFiles(event.dataTransfer.files));

(async () => {
  try {
    state.config = await api('/api/config');
    elements.site.value = state.config.site;
  } catch {
    elements.loginError.textContent = '暂时无法读取站点配置，请稍后刷新';
    elements.loginError.hidden = false;
    elements.loginButton.disabled = true;
    showLogin();
    return;
  }
  try {
    const session = await api('/api/session');
    showApp(session);
    await loadFiles();
  } catch {
    showLogin();
  }
})();
