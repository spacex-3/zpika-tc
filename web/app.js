const $ = (id) => document.getElementById(id);

function addIcon(button, name) {
  const svg = $('docs').querySelector('svg').cloneNode(true);
  svg.querySelector('use').setAttribute('href', '/assets/icons.svg#' + name);
  button.prepend(svg);
}

function guide(limits) {
  const url = location.origin + '/v1/files';
  const auth = '-H "Authorization: Bearer $ZPIKA_API_KEY"';
  return `ZPika 参考素材图床 API
地址  ${url}
使用个人 API Key，无需网页登录。请在客户端安全设置环境变量 ZPIKA_API_KEY，不要把真实 Key 发给 AI 或写入代码、URL、日志。

1. 上传图片、音频或视频
POST multipart/form-data，每个文件重复使用字段 file。
curl -sS ${auth} -F "file=@image.png" -F "file=@clip.mp4" "${url}"

成功 HTTP 201，items 按提交顺序排列，removed 为本次自动清理的数量。将 items[0].url 传给生成服务，下载时无需鉴权。
{"items":[{"url":"https://example.com/file.png","key":"对象路径","content_type":"image/png","size":1234,"expires_at":"2027-01-01T00:00:00Z"}],"removed":0}

2. 查询文件和用量
curl -sS ${auth} "${url}"
GET 返回当前 Key 的 items（最新在前）、账号合计 used_files（文件数）、used_bytes（字节）和 limits。

3. 删除文件
curl -sS -X DELETE ${auth} -H "Content-Type: application/json" --data '{"key":"替换为 items 中的 key"}' "${url}"
成功返回 {"ok":true}。key 是对象路径，删除后链接失效。

限制
每批最多 ${Math.min(limits.batch,limits.max_files)} 个文件，文件合计最多 ${Math.min(limits.max_upload_bytes,limits.max_bytes)} 字节。大文件请分批。支持 JPG、PNG、WebP、GIF、AVIF、HEIC、HEIF、MP4、MOV、M4V、WebM、MPEG、MPG、MP3、WAV、OGG、M4A、AAC 和 FLAC。
同一账号的所有 Key 共用  ${limits.max_files} 个文件、${limits.max_bytes/1e6} MB，超过任一上限时从最早上传的文件开始删除。保存 ${limits.retention_hours} 小时。链接公开，请勿上传隐私文件。

错误
400 格式或批次无效，401 Key 无效，404 无权访问，413 文件过大，429 请稍后重试，502 上游暂不可用，507 图床空间已满。错误信息见 error。网络中断或服务异常时先查询列表，避免重复上传触发清理。`;
}

$('docs').onclick = () => $('api-dialog').showModal();
$('close').onclick = () => $('api-dialog').close();
$('copy-docs').onclick = async () => {
  try {
    await navigator.clipboard.writeText($('guide').textContent);
    $('copy-docs').lastChild.textContent = '已复制';
  } catch {
    window.getSelection().selectAllChildren($('guide'));
    $('copy-docs').lastChild.textContent = '已选中，请手动复制';
  }
  setTimeout(() => { $('copy-docs').lastChild.textContent = '复制完整文档'; }, 2000);
};
$('refresh').onclick = () => loadFiles().catch(e => showToast(e.message));

function updateUsage() {
  const {max_bytes, max_files} = state.session.limits;
  const count = state.usage?.used_files ?? state.files.length;
  const size = state.usage?.used_bytes ?? state.files.reduce((sum,item) => sum + item.size, 0);
  $('usage-count').textContent = '文件数　' + count + ' / ' + max_files;
  $('usage-size').textContent = '存储量　' + (size/1e6).toFixed(2) + ' / ' + max_bytes/1e6 + ' MB';
  $('count-meter').max = max_files;
  $('count-meter').value = count;
  $('size-meter').max = max_bytes;
  $('size-meter').value = size;
}

const state = { config: null, session: null, files: [], revision: 0, batch: null };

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
  toast: document.querySelector('#toast'),
};

function showToast(message) {
  elements.toast.textContent = message;
  elements.toast.hidden = false;
  window.clearTimeout(showToast.timer);
  showToast.timer = window.setTimeout(() => { elements.toast.hidden = true; }, 2600);
}

async function api(path, options = {}) {
  const active = state.session;
  const headers = new Headers(options.headers || {});
  if (state.session?.csrf_token && options.method && options.method !== 'GET') {
    headers.set('X-CSRF-Token', state.session.csrf_token);
  }
  const response = await fetch(path, { credentials: 'same-origin', ...options, headers });
  const payload = await response.json().catch(() => ({}));
  if (!response.ok) {
    if (response.status === 401 && active && active === state.session) showLogin();
    const error = new Error(payload.error || '请求失败，请稍后重试');
    error.status = response.status;
    throw error;
  }
  return payload;
}

function showLogin() {
  state.session = null;
  state.usage = null;
  state.batch?.request?.abort();
  state.batch = null;
  state.files = [];
  elements.queue.replaceChildren();
  elements.fileList.replaceChildren();
  $('api-dialog').close();
  if (elements.apiKey.type === 'text') elements.toggleKey.click();
  elements.appView.hidden = true;
  elements.loginView.hidden = false;
  elements.apiKey.value = '';
}

function showApp(session) {
  state.session = session;
  $('guide').textContent = guide(session.limits);
  $('policy').textContent = `文件保存 ${session.retention_hours} 小时。同一账号的所有 Key 共用额度。超限时，自动删除账号中最早上传的文件，直到两项都符合限制。`;
  updateUsage();
  elements.loginView.hidden = true;
  elements.appView.hidden = false;
  document.querySelector('#session-site').textContent = session.site_label;
  document.querySelector('#max-size-label').textContent = `单个文件最大 ${formatBytes(Math.min(session.max_upload_bytes,session.limits.max_bytes))}`;
  document.querySelector('#retention-label').textContent = `保存 ${session.retention_hours} 小时`;
}

function formatBytes(bytes) {
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KB`;
  return `${Math.round(bytes / 1024 / 1024)} MiB`;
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
  updateUsage();
  if (state.files.length === 0) {
    const empty = document.createElement('div');
    empty.className = 'empty-state';
    const symbol = document.createElement('span');
    symbol.setAttribute('aria-hidden', 'true');
    addIcon(symbol, 'Images');
    const message = document.createElement('p');
    message.textContent = '还没有上传文件';
    empty.append(symbol, message);
    elements.fileList.replaceChildren(empty);
    return;
  }
  // Keep unchanged previews mounted so updating the list doesn't restart playback.
  const keys = new Set(state.files.map(item => item.key));
  for (const node of [...elements.fileList.children]) {
    if (!keys.has(node.dataset.key)) node.remove();
  }
  for (const [index, item] of state.files.entries()) {
    const next = elements.fileList.children[index];
    if (next?.dataset.key === item.key) continue;
    const row = document.createElement('article');
    row.dataset.key = item.key;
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
    addIcon(copy,'Copy');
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
    addIcon(remove,'Trash2');
    remove.addEventListener('click', () => deleteFile(item, remove));
    actions.append(copy, remove);
    row.append(preview, badge, meta, actions);
    elements.fileList.insertBefore(row, next || null);
  }
}

async function loadFiles() {
  const active = state.session;
  const revision = ++state.revision;
  const payload = await api('/api/files');
  if (active !== state.session || revision !== state.revision) return;
  state.usage = payload;
  state.files = payload.items || [];
  renderFiles();
}

async function deleteFile(item, button) {
  if (!confirm('删除后，使用此链接的生成任务可能失败。确认删除？')) return;
  const active = state.session;
  button.disabled = true;
  try {
    const result = await api('/api/files', {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: item.key }),
    });
    if(active !== state.session) return;
    state.revision++;
    state.usage = result;
    state.files = state.files.filter((candidate) => candidate.key !== item.key);
    renderFiles();
    showToast('文件已删除');
  } catch (error) {
    button.disabled = false;
    showToast(error.message);
  }
}

function queueRow(label) {
  const row = document.createElement('div');
  row.className = 'queue-item';
  const top = document.createElement('div');
  top.className = 'queue-top';
  const name = document.createElement('strong');
  name.textContent = label;
  const status = document.createElement('span');
  status.textContent = '等待上传';
  top.append(name, status);
  const bar = document.createElement('progress');
  bar.setAttribute('aria-label', label);
  bar.max = 100;
  row.append(top, bar);
  elements.queue.append(row);
  return { row, status, bar };
}

function uploadOne(file, view, batch, report) {
  return new Promise((resolve, reject) => {
    const request = batch.request = new XMLHttpRequest();
    request.open('POST', '/api/files');
    request.withCredentials = true;
    request.setRequestHeader('X-CSRF-Token', state.session.csrf_token);
    request.setRequestHeader('X-File-Extension', extensionOf(file.name));
    request.setRequestHeader('Content-Type', file.type || 'application/octet-stream');
    request.timeout = 10 * 60 * 1000;
    view.status.textContent = '上传中 0%';
    function transfer(fraction) {
      const percent = Math.min(99, Math.floor(fraction * 100));
      view.bar.value = percent;
      view.status.textContent = fraction >= 1 ? '正在保存…' : `上传中 ${percent}%`;
      report(file.size * fraction);
    }
    request.upload.addEventListener('progress', event => {
      if (event.lengthComputable && event.total) transfer(event.loaded / event.total);
    });
    request.upload.addEventListener('load', () => transfer(1));
    request.addEventListener('load', () => {
      if (state.batch !== batch) return resolve();
      let payload = {};
      try { payload = JSON.parse(request.responseText); } catch {}
      if (request.status === 401) {
        showLogin();
        showToast('登录已失效');
        return resolve();
      }
      if (request.status === 201 && payload?.key && payload.url) return resolve(payload);
      reject(new Error(payload?.error || '上传失败'));
    });
    request.onerror = () => reject(new Error('网络错误，请刷新列表确认'));
    request.ontimeout = () => reject(new Error('上传超时，请刷新列表确认'));
    request.onabort = () => reject(new Error('上传已取消'));
    request.send(file);
  });
}

async function uploadFiles(fileList) {
  const files = [...fileList];
  if (!state.session || files.length === 0) return;
  const active = state.session;
  elements.fileInput.value = '';
  if (files.length > active.limits.batch) return showToast('每批最多上传 10 个文件，请重新选择');
  if (state.batch) return showToast('请等待本批上传完成');
  const batch = state.batch = {};
  elements.queue.replaceChildren();
  const summary = files.length > 1 ? queueRow('整体进度') : null;
  const limit = Math.min(active.max_upload_bytes, active.limits.max_bytes);
  const valid = file => file.size > 0 && file.size <= limit && /^\.[a-z0-9]{2,5}$/.test(extensionOf(file.name));
  const total = files.filter(valid).reduce((sum, file) => sum + file.size, 0);
  let saved = 0, failed = 0, processed = 0;
  let refresh = false;
  function report(bytes) {
    if (!summary) return;
    const percent = Math.min(99, Math.floor(100 * (processed + bytes) / (total || 1)));
    summary.bar.value = percent;
    summary.status.textContent = `已保存 ${saved}/${files.length}${failed ? ' · 失败 ' + failed : ''} · ${percent}%`;
  }
  try {
    for (const file of files) {
      report(0);
      const view = queueRow(file.name);
      try {
        if (!valid(file)) {
          throw new Error('文件大小或格式无效');
        }
        const result = await uploadOne(file, view, batch, report);
        if (active !== state.session) return;
        state.revision++;
        state.usage = result;
        state.files = result.items || [result, ...state.files];
        refresh = !result.items;
        renderFiles();
        saved++;
        view.row.remove();
      } catch (error) {
        if (active !== state.session) return;
        failed++;
        if (batch.request) refresh = true;
        view.row.classList.add('error');
        view.status.textContent = error.message;
        view.bar.hidden = true;
      }
      batch.request = null;
      if (valid(file)) processed += file.size;
    }
    if (summary) {
      summary.bar.value = 100;
      summary.bar.hidden = failed > 0;
      summary.status.textContent = `已保存 ${saved}/${files.length} · ${failed ? '失败 ' + failed : '100%'}`;
    }
    if (refresh) await loadFiles().catch(e => showToast(e.message));
  } finally {
    if (state.batch === batch) state.batch = null;
  }
}

elements.loginForm.addEventListener('submit', async (event) => {
  event.preventDefault();
  if (!state.config || elements.loginButton.disabled) return;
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
    renderFiles();
  } catch (error) {
    elements.loginError.textContent = error.message;
    elements.loginError.hidden = false;
  } finally {
    elements.loginButton.disabled = false;
    elements.loginButton.textContent = '验证并进入';
    addIcon(elements.loginButton, 'ArrowRight');
    elements.apiKey.value = '';
  }
  if (state.session) await loadFiles().catch(e=>showToast(e.message));
});

elements.toggleKey.addEventListener('click', () => {
  const visible = elements.apiKey.type === 'text';
  elements.apiKey.type = visible ? 'password' : 'text';
  elements.toggleKey.querySelector('use').setAttribute('href', visible ? '/assets/icons.svg#Eye' : '/assets/icons.svg#EyeOff');
  elements.toggleKey.setAttribute('aria-label', visible ? '显示 API Key' : '隐藏 API Key');
  elements.toggleKey.setAttribute('aria-pressed', String(!visible));
});

elements.logoutButton.addEventListener('click', async () => {
  try { await api('/api/logout', { method: 'POST' }); } catch (error) { return showToast(error.message); }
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
    if (elements.site.value !== state.config.site) throw new Error();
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
    await loadFiles().catch(e => showToast(e.message));
  } catch {
    showLogin();
  }
  elements.loginButton.disabled = false;
})();
