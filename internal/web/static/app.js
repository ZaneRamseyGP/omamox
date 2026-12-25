/* Omamox Embedded Web UI Application
 * Zero external dependencies. 100% offline/LAN native Omarchy appliance experience.
 */
(function () {
  'use strict';

  const QUICK_COMMANDS = [
    { label: 'htop', cmd: 'htop' },
    { label: 'tiny status', cmd: 'omarchy system tiny status' },
    { label: 'fastfetch', cmd: 'fastfetch || neofetch' },
    { label: 'ip -br a', cmd: 'ip -br a' },
    { label: 'greetd status', cmd: 'systemctl status greetd --no-pager' },
    { label: 'journal -n 40', cmd: 'journalctl -b -n 40 --no-pager' }
  ];

  const ENC = new TextEncoder();

  const DEFAULT_PRESETS = [
    { name: 'nano', description: 'Ultra-lean sandbox or headless agent runner', vcpus: 1, memory_mb: 1024, disk_gb: 20 },
    { name: 'small', description: 'Snappy Omarchy Tiny desktop + terminal + dev tools', vcpus: 2, memory_mb: 2048, disk_gb: 30 },
    { name: 'medium', description: 'Browser, builds, and heavier agent workloads', vcpus: 4, memory_mb: 4096, disk_gb: 50 },
    { name: 'large', description: 'Heavy compilation, containers, or multi-app workspace', vcpus: 6, memory_mb: 8192, disk_gb: 80 }
  ];

  const state = {
    view: 'instances', // instances | vm | images | ssh-key | tailnet | doctor
    selectedVM: null,
    vmTab: 'terminal', // terminal | desktop | snapshots | config | logs

    host: null,
    vms: [],
    images: [],
    pullJobs: [],
    dismissedPullIds: new Set(),
    presets: DEFAULT_PRESETS,
    doctor: [],
    sshKey: null,
    tailscale: null,
    authQR: null,
    pool: null,

    gliffCache: Object.create(null),     // vmName -> GliffInfo
    snapshotsCache: Object.create(null), // vmName -> Snapshot[]
    logsCache: Object.create(null),      // vmName -> string

    filterQuery: '',
    filterMode: 'all', // all | running | stopped | tiny | full

    // Multi-tab terminals persisted per VM:
    // termStore[vmName] = { initialized, activeId, seq, fontSize, zenMode, allowClipboard, tabs: [...] }
    termStore: Object.create(null),

    // Active VNC session (destroyed on leaving desktop tab)
    vnc: {
      vmName: null,
      client: null,
      state: 'disconnected',
      detail: 'Disconnected',
      fit: true,
      allowClipboard: false,
      width: 0,
      height: 0
    },

    auth: {
      required: false,
      authenticated: false,
      locked: false
    },

    eventsWS: null,
    eventsRetryTimer: null,
    eventsRetryMs: 1000,
    eventsConnectedOnce: false,
    dropdownOpen: null
  };

  // ---- Utilities ----
  function esc(str) {
    if (str === null || str === undefined) return '';
    return String(str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function formatBytes(bytes) {
    if (!bytes || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)));
    const val = bytes / Math.pow(1024, i);
    return `${val >= 10 || i === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[i]}`;
  }

  function formatMemoryMB(mb) {
    if (!mb) return '0 MB';
    if (mb >= 1024 && mb % 1024 === 0) return `${mb / 1024} GB`;
    if (mb >= 1024) return `${(mb / 1024).toFixed(1)} GB`;
    return `${mb} MB`;
  }

  function formatRelativeTime(iso) {
    if (!iso) return '—';
    const ts = new Date(iso).getTime();
    if (Number.isNaN(ts)) return '—';
    const diff = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (diff < 60) return `${diff}s`;
    if (diff < 3600) return `${Math.floor(diff / 60)}m ${diff % 60}s`;
    if (diff < 86400) return `${Math.floor(diff / 3600)}h ${Math.floor((diff % 3600) / 60)}m`;
    return `${Math.floor(diff / 86400)}d ${Math.floor((diff % 86400) / 3600)}h`;
  }

  function formatTimestamp(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString(undefined, {
      month: 'short',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit'
    });
  }

  function vmMode(vm) {
    if (!vm) return 'tiny';
    if (vm.mode === 'full') return 'full';
    if (vm.mode === 'tiny') return 'tiny';
    return vm.tiny_mode === false ? 'full' : 'tiny';
  }

  function vmPrimaryAddr(vm) {
    if (vm.guest_ips && vm.guest_ips.length > 0) return vm.guest_ips[0];
    if (vm.ssh_port) return `127.0.0.1:${vm.ssh_port}`;
    return 'user-net';
  }

  function vmTailscaleTarget(vm) {
    if (!vm) return '';
    return (vm.tailscale_dns || vm.tailscale_ip || '').trim();
  }

  function vmTailscaleGliffCmd(vm, gInfo) {
    if (gInfo && gInfo.tailscale_command) return gInfo.tailscale_command;
    const target = vmTailscaleTarget(vm);
    if (!target) return '';
    return `gliff ${(vm && vm.username) || 'omarchy'}@${target}`;
  }

  function formatVMCompute(vm) {
    if (!vm) return '—';
    const isRunning = vm.state === 'running';
    const hasRSS = typeof vm.mem_rss_bytes === 'number' && vm.mem_rss_bytes > 0;
    const hasCPU = typeof vm.cpu_percent === 'number' && vm.cpu_percent > 0;
    if (isRunning && (hasRSS || hasCPU)) {
      const memStr = hasRSS
        ? `${formatBytes(vm.mem_rss_bytes)} / ${formatMemoryMB(vm.memory_mb)}`
        : formatMemoryMB(vm.memory_mb);
      const cpuStr = `${(vm.cpu_percent || 0).toFixed(1)}% CPU`;
      return `${memStr} · ${cpuStr}`;
    }
    return `${vm.vcpus} vCPU · ${formatMemoryMB(vm.memory_mb)}`;
  }

  function vmSubnavMetaText(vm) {
    if (!vm) return '';
    return `${formatVMCompute(vm)} · ${vm.disk_gb} GB · ${vmPrimaryAddr(vm)}`;
  }

  // ---- Omarchy Live Theme Sync ----
  function getSavedTheme() {
    try {
      const saved = localStorage.getItem('omamox_theme');
      if (saved === 'default' || saved === 'omarchy') return saved;
    } catch (_) {}
    return 'omarchy';
  }

  function applyTheme(theme, persist = false) {
    const next = theme === 'default' ? 'default' : 'omarchy';
    document.documentElement.dataset.theme = next;
    if (persist) {
      try { localStorage.setItem('omamox_theme', next); } catch (_) {}
    }
    const btn = document.getElementById('sidebar-theme-btn');
    const lbl = document.getElementById('sidebar-theme-label');
    if (lbl) lbl.textContent = next === 'omarchy' ? 'Theme: Omarchy' : 'Theme: Tokyo Night';
    if (btn) btn.classList.toggle('theme-omarchy', next === 'omarchy');
  }

  function initThemeUI() {
    applyTheme(getSavedTheme(), false);
    const btn = document.getElementById('sidebar-theme-btn');
    if (btn) {
      btn.addEventListener('click', () => {
        const cur = document.documentElement.dataset.theme === 'default' ? 'default' : 'omarchy';
        const next = cur === 'omarchy' ? 'default' : 'omarchy';
        applyTheme(next, true);
        toast(next === 'omarchy' ? 'Theme synced to host Omarchy theme' : 'Switched to Tokyo Night theme', 'info', 2000);
      });
    }
    const qrBtn = document.getElementById('sidebar-qr-btn');
    if (qrBtn) {
      qrBtn.addEventListener('click', () => {
        setSidebarOpen(false);
        openPhoneQRModal();
      });
    }
  }

  function renderSafeQRSVG(svgStr) {
    if (!svgStr || typeof svgStr !== 'string') return '';
    try {
      const doc = new DOMParser().parseFromString(svgStr, 'image/svg+xml');
      const root = doc.documentElement;
      if (!root || root.nodeName.toLowerCase() !== 'svg' || doc.querySelector('parsererror')) {
        return '';
      }
      root.querySelectorAll('script, foreignObject, iframe, object, embed').forEach((n) => n.remove());
      root.querySelectorAll('*').forEach((el) => {
        for (const attr of Array.from(el.attributes)) {
          if (/^on/i.test(attr.name) || /javascript:/i.test(attr.value)) {
            el.removeAttribute(attr.name);
          }
        }
      });
      return new XMLSerializer().serializeToString(root);
    } catch (_) {
      return '';
    }
  }

  function extractHashUnlockToken() {
    const h = location.hash || '';
    const m = h.match(/^#unlock=([^&]+)/);
    if (!m || !m[1]) return '';
    try {
      return decodeURIComponent(m[1]).trim();
    } catch (_) {
      return m[1].trim();
    }
  }

  function defaultSnapshotName(date = new Date()) {
    const pad = (n) => String(n).padStart(2, '0');
    return `snap-${date.getFullYear()}${pad(date.getMonth() + 1)}${pad(date.getDate())}-${pad(date.getHours())}${pad(date.getMinutes())}${pad(date.getSeconds())}`;
  }

  function wsURL(path) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${proto}//${location.host}${path}`;
  }

  async function api(method, path, body, reqOpts = {}) {
    const opts = {
      method,
      credentials: 'same-origin',
      headers: { Accept: 'application/json' }
    };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    } else if (method === 'POST' || method === 'PATCH' || method === 'PUT') {
      opts.headers['Content-Type'] = 'application/json';
    }
    const res = await fetch(path, opts);
    const text = await res.text();
    let json = null;
    try {
      json = text ? JSON.parse(text) : null;
    } catch (_) {
      json = null;
    }
    if (res.status === 401 && !reqOpts.skipAuthLock) {
      enterLockedState('Session expired or authentication required.');
    }
    if (!res.ok) {
      const msg = (json && (json.error || json.message)) || text || `HTTP ${res.status}`;
      const err = new Error(msg);
      err.status = res.status;
      throw err;
    }
    return json;
  }

  function copyToClipboard(text, label = 'Copied to clipboard') {
    if (!text) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(
        () => toast(label, 'success'),
        () => fallbackCopy(text, label)
      );
    } else {
      fallbackCopy(text, label);
    }
  }

  function fallbackCopy(text, label) {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try {
      document.execCommand('copy');
      toast(label, 'success');
    } catch (_) {
      toast('Copy failed — select and copy manually', 'warn');
    }
    ta.remove();
  }

  // ---- Toasts ----
  function toast(message, kind = 'info', duration = 3600) {
    const root = document.getElementById('toast-root');
    if (!root) return;
    const el = document.createElement('div');
    el.className = `toast ${kind}`;
    el.innerHTML = `<span>${esc(message)}</span>`;
    root.appendChild(el);
    setTimeout(() => {
      el.style.opacity = '0';
      el.style.transition = 'opacity 0.2s';
      setTimeout(() => el.remove(), 220);
    }, duration);
  }

  // ---- Dropdowns ----
  function closeDropdown() {
    const root = document.getElementById('dropdown-root');
    if (root) root.innerHTML = '';
    state.dropdownOpen = null;
  }

  function openGliffDropdown(anchorEl, vmName) {
    if (state.dropdownOpen === anchorEl) {
      closeDropdown();
      return;
    }
    closeDropdown();
    state.dropdownOpen = anchorEl;

    const root = document.getElementById('dropdown-root');
    const rect = anchorEl.getBoundingClientRect();
    const menu = document.createElement('div');
    menu.className = 'dropdown-menu';
    const vm = getVM(vmName);
    const tsGliffCmd = vmTailscaleGliffCmd(vm, state.gliffCache[vmName]);

    menu.innerHTML = `
      <button class="dropdown-item" data-act="gliff-normal">
        <div>
          <strong>Launch Gliff</strong>
          <span class="sub">Native Hyprland session via SSH</span>
        </div>
        <span class="badge badge-cyan">1-click</span>
      </button>
      <button class="dropdown-item" data-act="gliff-headless">
        <div>
          <strong>Launch Gliff Headless</strong>
          <span class="sub">Private dynamic virtual display</span>
        </div>
      </button>
      <div class="dropdown-sep"></div>
      <button class="dropdown-item" data-act="copy-gliff">
        <div>
          <strong>Copy Gliff Command</strong>
          <span class="sub mono">gliff omamox-${esc(vmName)}</span>
        </div>
      </button>
      ${tsGliffCmd ? `
        <button class="dropdown-item" data-act="copy-ts-gliff">
          <div>
            <strong>Copy Tailnet Gliff</strong>
            <span class="sub mono">${esc(tsGliffCmd)}</span>
          </div>
          <span class="badge badge-tailnet">Tailnet</span>
        </button>
      ` : ''}
      <button class="dropdown-item" data-act="copy-ssh">
        <div>
          <strong>Copy SSH Command</strong>
          <span class="sub mono">ssh omamox-${esc(vmName)}</span>
        </div>
      </button>
    `;

    root.appendChild(menu);
    const mw = menu.offsetWidth;
    const mh = menu.offsetHeight;
    let left = Math.min(window.innerWidth - mw - 12, Math.max(12, rect.right - mw));
    let top = rect.bottom + 6;
    if (top + mh > window.innerHeight - 12) {
      top = Math.max(12, rect.top - mh - 6);
    }
    menu.style.left = `${left}px`;
    menu.style.top = `${top}px`;

    menu.addEventListener('click', async (e) => {
      const btn = e.target.closest('[data-act]');
      if (!btn) return;
      const act = btn.dataset.act;
      closeDropdown();
      if (act === 'gliff-normal') {
        await launchGliff(vmName, false);
      } else if (act === 'gliff-headless') {
        await launchGliff(vmName, true);
      } else if (act === 'copy-gliff') {
        const info = await fetchGliffInfo(vmName);
        copyToClipboard((info && info.command) || `gliff omamox-${vmName}`, 'Gliff command copied');
      } else if (act === 'copy-ts-gliff') {
        const info = await fetchGliffInfo(vmName);
        const cmd = vmTailscaleGliffCmd(getVM(vmName), info);
        if (cmd) copyToClipboard(cmd, 'Tailnet Gliff command copied');
      } else if (act === 'copy-ssh') {
        const info = await fetchGliffInfo(vmName);
        copyToClipboard((info && info.ssh_command) || `ssh omamox-${vmName}`, 'SSH command copied');
      }
    });
  }

  function toggleRow({ name, id, title, desc, checked = false, disabled = false }) {
    return `
      <label class="toggle-row">
        <span class="toggle-text">
          <span class="toggle-title">${esc(title)}</span>
          <span class="toggle-desc">${esc(desc)}</span>
        </span>
        <span class="switch">
          <input type="checkbox"${id ? ` id="${esc(id)}"` : ''} name="${esc(name)}"${checked ? ' checked' : ''}${disabled ? ' disabled' : ''}>
          <span class="switch-slider"></span>
        </span>
      </label>
    `;
  }

  async function withBusyButton(btn, busyLabel, fn, errPrefix = '') {
    const restoreLabel = typeof btn._idleLabel === 'function' ? btn._idleLabel : () => btn.dataset.idleLabel || btn.textContent;
    btn.dataset.idleLabel = btn.textContent;
    btn.disabled = true;
    btn.textContent = busyLabel;
    try {
      await fn();
    } catch (err) {
      toast(errPrefix ? `${errPrefix}: ${err.message}` : err.message, 'error');
      btn.disabled = false;
      btn.textContent = restoreLabel();
    }
  }

  function upsertVM(vm) {
    if (!vm || !vm.name) return;
    const idx = state.vms.findIndex((v) => v.name === vm.name);
    if (idx >= 0) state.vms[idx] = vm;
    else state.vms.push(vm);
  }

  function renderIfActiveTab(vmName, tab) {
    if (state.view === 'vm' && state.selectedVM === vmName && state.vmTab === tab) {
      renderVMTabBody();
    }
  }

  function syncAfterVMChange(vm) {
    renderSidebar();
    renderTopbar();
    if (state.view === 'instances') {
      if (document.getElementById('vm-grid-wrap') && state.vms.length > 0) patchInstancesGrid();
      else renderWorkspace();
    } else if (vm && state.view === 'vm' && state.selectedVM === vm.name) {
      const subMeta = document.getElementById('vm-subnav-meta');
      if (subMeta) subMeta.textContent = vmSubnavMetaText(vm);
      if (state.vmTab === 'config') {
        const form = document.getElementById('cfg-edit-form');
        const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
        if (!busy) renderWorkspace();
      } else if (state.vmTab === 'desktop') {
        patchDesktopOverlay(vm);
      }
    }
  }

  // ---- Data Loading ----
  async function loadAll() {
    const results = await Promise.allSettled([
      api('GET', '/api/v1/host'),
      api('GET', '/api/v1/vms'),
      api('GET', '/api/v1/images'),
      api('GET', '/api/v1/presets'),
      api('GET', '/api/v1/ssh-key'),
      api('GET', '/api/v1/doctor'),
      api('GET', '/api/v1/tailscale'),
      api('GET', '/api/v1/pool'),
      api('GET', '/api/v1/images/pulls')
    ]);
    if (state.auth.locked) return;
    if (results[0].status === 'fulfilled' && results[0].value) state.host = results[0].value;
    if (results[1].status === 'fulfilled' && Array.isArray(results[1].value)) state.vms = results[1].value;
    if (results[2].status === 'fulfilled' && Array.isArray(results[2].value)) state.images = results[2].value;
    if (results[3].status === 'fulfilled' && Array.isArray(results[3].value) && results[3].value.length) {
      state.presets = results[3].value;
    }
    if (results[4].status === 'fulfilled' && results[4].value) state.sshKey = results[4].value;
    if (results[5].status === 'fulfilled' && Array.isArray(results[5].value)) state.doctor = results[5].value;
    if (results[6].status === 'fulfilled' && results[6].value) state.tailscale = results[6].value;
    if (results[7].status === 'fulfilled' && results[7].value) state.pool = results[7].value;
    if (results[8].status === 'fulfilled' && Array.isArray(results[8].value)) state.pullJobs = results[8].value;

    renderSidebar();
    renderTopbar();
    renderWorkspace();
  }

  async function refreshVMs(rerender = true) {
    try {
      const vms = await api('GET', '/api/v1/vms');
      if (Array.isArray(vms)) state.vms = vms;
    } catch (_) {}
    if (rerender) {
      renderSidebar();
      renderTopbar();
      if (state.view === 'instances') renderWorkspace();
      else if (state.view === 'vm' && (state.vmTab === 'config' || state.vmTab === 'snapshots')) renderWorkspace();
    }
  }

  async function refreshImages() {
    const results = await Promise.allSettled([
      api('GET', '/api/v1/images'),
      api('GET', '/api/v1/images/pulls')
    ]);
    if (results[0].status === 'fulfilled' && Array.isArray(results[0].value)) state.images = results[0].value;
    if (results[1].status === 'fulfilled' && Array.isArray(results[1].value)) state.pullJobs = results[1].value;
    renderSidebar();
    if (state.view === 'images') renderWorkspace();
    else if (state.view === 'instances' && state.vms.length === 0) renderWorkspace();
  }

  function upsertPullJob(job) {
    if (!job) return;
    const key = job.id || job.name;
    if (!key) return;
    state.dismissedPullIds.delete(key);
    const idx = state.pullJobs.findIndex((j) => (j.id || j.name) === key);
    const prevStatus = idx >= 0 ? state.pullJobs[idx].status : null;
    if (idx >= 0) state.pullJobs[idx] = job;
    else state.pullJobs.unshift(job);

    if (prevStatus !== 'done' && job.status === 'done') {
      toast(`Downloaded image "${job.name}"`, 'success');
      refreshImages();
    } else if (prevStatus !== 'canceled' && job.status === 'canceled') {
      toast(`Canceled download "${job.name}"`, 'info');
    } else if (prevStatus !== 'error' && job.status === 'error') {
      toast(`Image pull "${job.name}" failed: ${job.error || 'unknown error'}`, 'error', 5000);
    }
    patchPullJobsUI();
  }

  async function fetchAuthQR() {
    const data = await api('GET', '/api/v1/auth/qr');
    state.authQR = data;
    return data;
  }

  async function refreshDoctor() {
    try {
      const checks = await api('GET', '/api/v1/doctor');
      if (Array.isArray(checks)) state.doctor = checks;
    } catch (_) {}
    renderSidebar();
    if (state.view === 'doctor') renderWorkspace();
  }

  async function refreshTailscale() {
    try {
      const ts = await api('GET', '/api/v1/tailscale');
      if (ts) state.tailscale = ts;
    } catch (_) {}
    try {
      const qr = await api('GET', '/api/v1/auth/qr');
      if (qr) state.authQR = qr;
    } catch (_) {}
    renderSidebar();
    if (state.view === 'tailnet') renderWorkspace();
  }

  async function refreshSSHKeys() {
    try {
      const info = await api('GET', '/api/v1/ssh-key');
      if (info) state.sshKey = info;
    } catch (_) {}
    renderSidebar();
    if (state.view === 'ssh-key') renderWorkspace();
  }

  async function refreshPool() {
    try {
      const p = await api('GET', '/api/v1/pool');
      if (p) {
        state.pool = p;
        patchPoolPill();
        patchPoolModalLive();
      }
    } catch (_) {}
    return state.pool;
  }

  async function fetchGliffInfo(vmName) {
    try {
      const info = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/gliff`);
      state.gliffCache[vmName] = info;
      return info;
    } catch (_) {
      return state.gliffCache[vmName] || null;
    }
  }

  async function fetchSnapshots(vmName) {
    try {
      const snaps = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/snapshots`);
      state.snapshotsCache[vmName] = Array.isArray(snaps) ? snaps : [];
      return state.snapshotsCache[vmName];
    } catch (err) {
      toast(`Failed to list snapshots: ${err.message}`, 'error');
      return state.snapshotsCache[vmName] || [];
    }
  }

  async function fetchLogs(vmName) {
    try {
      const res = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/logs`);
      state.logsCache[vmName] = (res && res.logs) || '';
      return state.logsCache[vmName];
    } catch (err) {
      state.logsCache[vmName] = `Error loading logs: ${err.message}`;
      return state.logsCache[vmName];
    }
  }

  function getVM(name) {
    return state.vms.find((v) => v.name === name) || null;
  }

  // ---- Auth / Unlock Overlay ----
  function syncLockButton() {
    const btn = document.getElementById('sidebar-lock-btn');
    if (btn) {
      btn.classList.toggle('hidden', !(state.auth.required && state.auth.authenticated));
    }
  }

  function showAuthOverlay(errMsg = '') {
    state.auth.locked = true;
    const overlay = document.getElementById('auth-overlay');
    const errEl = document.getElementById('auth-error');
    const input = document.getElementById('auth-token-input');
    if (errEl) {
      errEl.textContent = errMsg;
      errEl.classList.toggle('hidden', !errMsg);
    }
    if (overlay) overlay.classList.remove('hidden');
    if (input) {
      input.focus();
      input.select();
    }
  }

  function hideAuthOverlay() {
    state.auth.locked = false;
    const overlay = document.getElementById('auth-overlay');
    const errEl = document.getElementById('auth-error');
    const input = document.getElementById('auth-token-input');
    if (overlay) overlay.classList.add('hidden');
    if (errEl) {
      errEl.textContent = '';
      errEl.classList.add('hidden');
    }
    if (input) {
      input.value = '';
      input.type = 'password';
    }
    const eye = document.getElementById('auth-token-eye');
    if (eye) eye.textContent = 'Show';
  }

  function closeAllTermSockets() {
    for (const vmName of Object.keys(state.termStore)) {
      const store = state.termStore[vmName];
      if (!store || !Array.isArray(store.tabs)) continue;
      for (const tab of store.tabs) {
        if (tab.ws) {
          const ws = tab.ws;
          tab.ws = null;
          tab.status = 'disconnected';
          tab.statusDetail = 'Session locked';
          try { ws.close(); } catch (_) {}
        }
      }
    }
  }

  function enterLockedState(errMsg = '') {
    state.auth.required = true;
    state.auth.authenticated = false;
    state.auth.locked = true;
    state.eventsConnectedOnce = false;
    disconnectEventsWS();
    teardownVNC();
    closeAllTermSockets();
    closeModal();
    closeDropdown();
    setSidebarOpen(false);
    syncLockButton();
    showAuthOverlay(errMsg);
  }

  async function logoutSession() {
    try {
      await api('POST', '/api/v1/auth/logout', undefined, { skipAuthLock: true });
    } catch (_) {}
    enterLockedState();
  }

  function bindPasswordToggle(inputEl, btnEl) {
    if (!inputEl || !btnEl) return;
    btnEl.addEventListener('click', () => {
      const showing = inputEl.type === 'text';
      inputEl.type = showing ? 'password' : 'text';
      btnEl.textContent = showing ? 'Show' : 'Hide';
    });
  }

  function bindAuthUI() {
    const form = document.getElementById('auth-unlock-form');
    const input = document.getElementById('auth-token-input');
    const eyeBtn = document.getElementById('auth-token-eye');
    const errEl = document.getElementById('auth-error');
    const unlockBtn = document.getElementById('auth-unlock-btn');
    const lockBtn = document.getElementById('sidebar-lock-btn');

    bindPasswordToggle(input, eyeBtn);

    if (form && input && unlockBtn) {
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const token = input.value.trim();
        if (!token) return;
        if (errEl) {
          errEl.textContent = '';
          errEl.classList.add('hidden');
        }
        unlockBtn.disabled = true;
        unlockBtn.textContent = 'Unlocking...';
        try {
          await api('POST', '/api/v1/auth/login', { token }, { skipAuthLock: true });
          state.auth.authenticated = true;
          state.auth.locked = false;
          hideAuthOverlay();
          syncLockButton();
          startApp();
        } catch (err) {
          const msg = err.status === 401
            ? 'Invalid API token. Run "omamox token" on the host and try again.'
            : (err.message || 'Unlock failed');
          if (errEl) {
            errEl.textContent = msg;
            errEl.classList.remove('hidden');
          }
          input.focus();
          input.select();
        } finally {
          unlockBtn.disabled = false;
          unlockBtn.textContent = 'Unlock';
        }
      });
    }

    if (lockBtn) {
      lockBtn.addEventListener('click', () => logoutSession());
    }
  }

  function startApp() {
    loadAll().then(() => {
      if (state.auth.locked) return;
      loadViewData();
      connectEventsWS();
    });
  }

  // ---- Live Event WebSocket ----
  function disconnectEventsWS() {
    if (state.eventsRetryTimer !== null) {
      clearTimeout(state.eventsRetryTimer);
      state.eventsRetryTimer = null;
    }
    if (state.eventsWS) {
      const ws = state.eventsWS;
      state.eventsWS = null;
      try { ws.close(); } catch (_) {}
    }
    const dot = document.getElementById('events-ws-dot');
    if (dot) {
      dot.className = 'ws-dot';
      dot.title = state.auth.locked ? 'Locked' : 'Event stream disconnected';
    }
  }

  function connectEventsWS() {
    if (state.auth.locked) return;
    disconnectEventsWS();

    const dot = document.getElementById('events-ws-dot');
    if (dot) dot.className = 'ws-dot reconnecting';

    const ws = new WebSocket(wsURL('/api/v1/ws/events'));
    state.eventsWS = ws;

    ws.onopen = () => {
      if (state.eventsWS !== ws || state.auth.locked) return;
      state.eventsRetryMs = 1000;
      if (dot) {
        dot.className = 'ws-dot online';
        dot.title = 'Live event stream connected';
      }
      if (state.eventsConnectedOnce) {
        refreshVMs(true);
        refreshImages();
        refreshPool();
        loadViewData();
      }
      state.eventsConnectedOnce = true;
    };

    ws.onmessage = (ev) => {
      if (state.eventsWS !== ws || state.auth.locked) return;
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch (_) {
        return;
      }
      if (!msg || !msg.type) return;

      if (msg.type === 'host.stats' && msg.payload) {
        state.host = msg.payload;
        renderSidebarHostCard();
        if (state.view === 'instances') patchInstancesStatsStrip();
        return;
      }

      if (msg.type === 'vm.updated' && msg.payload && msg.payload.name) {
        if (msg.payload.pool_standby) return;
        upsertVM(msg.payload);
        syncAfterVMChange(msg.payload);
        return;
      }

      if (msg.type === 'vm.deleted') {
        const deletedName = msg.vm || (msg.payload && msg.payload.name);
        if (deletedName) {
          destroyAllTermSessions(deletedName);
          state.vms = state.vms.filter((v) => v.name !== deletedName);
          if (state.view === 'vm' && state.selectedVM === deletedName) {
            navigate('instances');
          } else {
            renderSidebar();
            if (state.view === 'instances') renderWorkspace();
          }
        }
        return;
      }

      if (msg.type === 'image.updated' || msg.type === 'image.deleted') {
        refreshImages();
        return;
      }

      if (msg.type === 'image.pull' && msg.payload) {
        upsertPullJob(msg.payload);
        return;
      }

      if (msg.type === 'tailscale.updated' && msg.payload) {
        state.tailscale = msg.payload;
        state.authQR = null;
        renderSidebar();
        if (state.view === 'tailnet') {
          const form = document.getElementById('ts-config-form');
          const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
          if (!busy) refreshTailscale();
        }
        return;
      }

      if (msg.type === 'sshkeys.updated' && msg.payload) {
        state.sshKey = msg.payload;
        renderSidebar();
        if (state.view === 'ssh-key') {
          const form = document.getElementById('ssh-key-add-form');
          const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
          if (!busy) renderWorkspace();
        }
        return;
      }

      if (msg.type === 'pool.updated' && msg.payload) {
        state.pool = msg.payload;
        patchPoolPill();
        patchPoolModalLive();
      }
    };

    ws.onclose = () => {
      if (state.eventsWS !== ws || state.auth.locked) return;
      state.eventsWS = null;
      if (dot) {
        dot.className = 'ws-dot reconnecting';
        dot.title = 'Reconnecting to event stream...';
      }
      state.eventsRetryTimer = setTimeout(() => {
        state.eventsRetryTimer = null;
        connectEventsWS();
      }, state.eventsRetryMs);
      state.eventsRetryMs = Math.min(8000, Math.floor(state.eventsRetryMs * 1.5));
    };
  }

  // ---- Mobile Sidebar Drawer & Dynamic Viewport ----
  function setSidebarOpen(open) {
    const app = document.getElementById('app');
    if (!app) return;
    const next = !!open;
    app.classList.toggle('sidebar-open', next);
    const btn = document.getElementById('mobile-menu-btn');
    if (btn) btn.setAttribute('aria-expanded', next ? 'true' : 'false');
  }

  function toggleSidebar() {
    const app = document.getElementById('app');
    setSidebarOpen(!(app && app.classList.contains('sidebar-open')));
  }

  function mobileMenuButtonHTML() {
    const open = document.getElementById('app')?.classList.contains('sidebar-open');
    return `
      <button class="mobile-menu-btn" id="mobile-menu-btn" aria-label="Open navigation" aria-expanded="${open ? 'true' : 'false'}" title="Menu">
        <svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round">
          <path d="M3 5.5h14M3 10h14M3 14.5h14"/>
        </svg>
      </button>
    `;
  }

  function setupDynamicViewport() {
    if (!window.visualViewport) return;
    let rafId = null;
    const syncViewportHeight = () => {
      rafId = null;
      const vv = window.visualViewport;
      if (!vv) return;
      document.documentElement.style.setProperty('--app-height', `${Math.round(vv.height)}px`);
      if (state.view === 'vm' && state.selectedVM && state.vmTab === 'terminal') {
        const active = getActiveTermTab(state.selectedVM);
        if (active && active.term) active.term.fit();
      }
    };
    const schedule = () => {
      if (rafId === null) rafId = requestAnimationFrame(syncViewportHeight);
    };
    window.visualViewport.addEventListener('resize', schedule);
    window.addEventListener('orientationchange', schedule);
    syncViewportHeight();
  }

  // ---- Navigation & Routing ----
  function navigate(view, vmName = null, vmTab = null, pushHash = true) {
    setSidebarOpen(false);
    closeDropdown();
    if (state.view === 'vm' && (view !== 'vm' || vmName !== state.selectedVM || (vmTab && vmTab !== state.vmTab))) {
      teardownVNC();
    }

    state.view = view;
    if (view === 'vm' && vmName) {
      state.selectedVM = vmName;
      const vm = getVM(vmName);
      state.vmTab = vmTab || (vm && vm.state === 'running' ? 'terminal' : 'config');
    } else {
      state.selectedVM = null;
    }

    if (pushHash) {
      const hash =
        view === 'vm' && state.selectedVM
          ? `#vm/${encodeURIComponent(state.selectedVM)}/${state.vmTab}`
          : `#${view}`;
      if (location.hash !== hash) history.replaceState(null, '', hash);
    }

    renderSidebar();
    renderTopbar();
    renderWorkspace();
    loadViewData();
  }

  function loadViewData() {
    if (state.view === 'vm' && state.selectedVM) {
      const targetVM = state.selectedVM;
      if (state.vmTab === 'snapshots') {
        fetchSnapshots(targetVM).then(() => renderIfActiveTab(targetVM, 'snapshots'));
      } else if (state.vmTab === 'logs') {
        fetchLogs(targetVM).then(() => renderIfActiveTab(targetVM, 'logs'));
      } else if (state.vmTab === 'desktop' || state.vmTab === 'config') {
        fetchGliffInfo(targetVM).then(() => {
          if (state.view === 'vm' && state.selectedVM === targetVM) {
            if (state.vmTab === 'desktop') patchGliffBanner(targetVM);
            else if (state.vmTab === 'config') renderVMTabBody();
          }
        });
      }
    } else if (state.view === 'doctor') {
      refreshDoctor();
    } else if (state.view === 'images') {
      refreshImages();
    } else if (state.view === 'ssh-key') {
      refreshSSHKeys();
    } else if (state.view === 'tailnet') {
      refreshTailscale();
    }
  }

  function applyInitialRoute() {
    const raw = (location.hash.replace(/^#/, '') || location.pathname.replace(/^\//, '')).trim();
    if (!raw) {
      state.view = 'instances';
      state.selectedVM = null;
      return;
    }
    if (raw.startsWith('vm=')) {
      const qs = new URLSearchParams(raw);
      const name = qs.get('vm');
      const tab = qs.get('tab') || 'terminal';
      if (name) {
        state.view = 'vm';
        state.selectedVM = name;
        state.vmTab = ['terminal', 'desktop', 'snapshots', 'config', 'logs'].includes(tab) ? tab : 'terminal';
        return;
      }
    }
    const parts = raw.split('/').filter(Boolean);
    if (parts[0] === 'vm' && parts[1]) {
      const name = decodeURIComponent(parts[1]);
      const tab = parts[2] || 'terminal';
      state.view = 'vm';
      state.selectedVM = name;
      state.vmTab = ['terminal', 'desktop', 'snapshots', 'config', 'logs'].includes(tab) ? tab : 'terminal';
    } else if (parts[0] === 'ssh-keys') {
      state.view = 'ssh-key';
      state.selectedVM = null;
    } else if (['instances', 'images', 'ssh-key', 'tailnet', 'doctor'].includes(parts[0])) {
      state.view = parts[0];
      state.selectedVM = null;
    }
  }

  async function quickLaunchTiny(triggerBtn) {
    const warmTinyPool =
      state.pool &&
      state.pool.ready > 0 &&
      state.pool.mode === 'tiny' &&
      state.pool.image &&
      state.images.find((i) => i.kind !== 'iso' && i.name === state.pool.image);
    const baseImg =
      warmTinyPool ||
      state.images.find((i) => i.kind !== 'iso' && i.tiny_ready) ||
      state.images.find((i) => i.kind !== 'iso');
    if (!baseImg) {
      toast('Import a base image first, or configure a custom instance below', 'info', 4000);
      openNewVMModal();
      return;
    }

    const bytes = new Uint8Array(2);
    crypto.getRandomValues(bytes);
    const suffix = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
    const name = `tiny-${suffix}`;
    const preset = warmTinyPool && state.pool.preset ? state.pool.preset : 'small';

    const run = async () => {
      const t0 = performance.now();
      const created = await api('POST', '/api/v1/vms', {
        name,
        mode: 'tiny',
        tiny_mode: true,
        preset,
        image: baseImg.name,
        username: 'omarchy',
        passwordless_login: true,
        start_now: true
      });
      const ms = Math.max(1, Math.round(performance.now() - t0));
      upsertVM(created);
      const started = created.state === 'running' || created.state === 'starting';
      if (created.claimed_from_pool) {
        toast(`⚡ Claimed ${created.name} from warm pool in ${ms}ms`, 'success');
      } else {
        toast(`${started ? 'Launched' : 'Created'} ${created.name} in ${ms}ms`, 'success');
      }
      navigate('vm', created.name, started ? 'terminal' : 'config');
      refreshVMs(false);
    };

    if (triggerBtn) await withBusyButton(triggerBtn, '⚡ Launching...', run, 'Quick Tiny failed');
    else {
      try { await run(); } catch (err) { toast(`Quick Tiny failed: ${err.message}`, 'error'); }
    }
  }

  // ---- Actions ----
  async function vmPowerAction(vmName, action, query = '') {
    try {
      const res = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/${action}${query}`);
      upsertVM(res);
      const verb = {
        start: 'Started',
        stop: query.includes('force=true') ? 'Force stopped' : 'Stopping',
        restart: 'Restarted',
        pause: 'Paused',
        resume: 'Resumed'
      }[action] || 'Updated';
      toast(`${verb} ${vmName}`, 'success');
      syncAfterVMChange(getVM(vmName));
    } catch (err) {
      toast(`${action} failed: ${err.message}`, 'error');
    }
  }

  async function launchGliff(vmName, headless = false) {
    try {
      const info = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/gliff`, { headless });
      state.gliffCache[vmName] = info;
      if (info && info.launched) {
        toast(`Launched Gliff${headless ? ' (Headless)' : ''} for ${vmName}`, 'success');
      } else {
        const cmd = headless ? info?.headless_command : info?.command;
        toast(`Gliff binary not detected locally — command copied: ${cmd || `gliff omamox-${vmName}`}`, 'warn', 5000);
        if (cmd) copyToClipboard(cmd, 'Gliff command copied');
      }
    } catch (err) {
      toast(`Gliff launch failed: ${err.message}`, 'error');
    }
  }

  // ---- Sidebar & Topbar Rendering ----
  function renderSidebar() {
    document.querySelectorAll('.nav-item').forEach((btn) => {
      const active =
        (btn.dataset.view === state.view) ||
        (btn.dataset.view === 'instances' && state.view === 'vm');
      btn.classList.toggle('active', active);
    });

    const running = state.vms.filter((v) => v.state === 'running').length;
    const vmCountEl = document.getElementById('nav-count-vms');
    if (vmCountEl) vmCountEl.textContent = `${running}/${state.vms.length}`;

    const imgCountEl = document.getElementById('nav-count-images');
    if (imgCountEl) imgCountEl.textContent = String(state.images.length);

    const authKeys = (state.sshKey && Array.isArray(state.sshKey.authorized_keys)) ? state.sshKey.authorized_keys : [];
    const keyCountEl = document.getElementById('nav-count-keys');
    if (keyCountEl) {
      keyCountEl.textContent = String(authKeys.length);
      keyCountEl.classList.toggle('hidden', authKeys.length === 0);
    }

    const docDot = document.getElementById('nav-doctor-dot');
    if (docDot && state.doctor.length > 0) {
      const allOk = state.doctor.every((c) => c.ok);
      docDot.className = `status-dot ${allOk ? 'ok' : 'warn'}`;
    }

    const tsDot = document.getElementById('nav-tailnet-dot');
    if (tsDot && state.tailscale) {
      const tsReady = Boolean(state.tailscale.oauth_configured || state.tailscale.configured);
      tsDot.className = `status-dot ${tsReady ? 'ok' : 'muted'}`;
      tsDot.title = state.tailscale.oauth_configured
        ? `Tailnet OAuth active (${state.tailscale.oauth_client_id_hint || 'configured'})`
        : state.tailscale.configured
          ? `Tailnet auto-enroll configured (${state.tailscale.key_hint || 'saved'})`
          : 'Tailnet enrollment not configured';
    }

    const listEl = document.getElementById('sidebar-vm-list');
    if (listEl) {
      if (state.vms.length === 0) {
        listEl.innerHTML = `<div class="sidebar-empty">No instances yet</div>`;
      } else {
        const sorted = [...state.vms].sort((a, b) => {
          const ar = a.state === 'running' ? 0 : 1;
          const br = b.state === 'running' ? 0 : 1;
          if (ar !== br) return ar - br;
          return a.name.localeCompare(b.name);
        });
        listEl.innerHTML = sorted
          .map((vm) => {
            const m = vmMode(vm);
            const active = state.view === 'vm' && state.selectedVM === vm.name;
            return `
              <button class="sidebar-vm-item ${active ? 'active' : ''}" data-open-vm="${esc(vm.name)}">
                <span class="status-dot ${esc(vm.state || 'stopped')}"></span>
                <span class="sidebar-vm-name">${esc(vm.name)}</span>
                ${vm.ephemeral ? '<span class="micro-tag scratch" title="Disposable scratch VM">S</span>' : ''}
                <span class="micro-tag ${m}">${m === 'tiny' ? 'T' : 'F'}</span>
              </button>
            `;
          })
          .join('');
      }
    }

    renderSidebarHostCard();
  }

  function renderSidebarHostCard() {
    const h = state.host;
    if (!h) return;
    const subBadge = document.getElementById('sidebar-host-badge');
    if (subBadge) subBadge.textContent = h.omarchy_tiny_host ? 'TINY HOST' : 'OMARCHY HOST';

    const hostEl = document.getElementById('host-hostname');
    if (hostEl) hostEl.textContent = h.hostname || 'localhost';

    const kvmEl = document.getElementById('host-kvm-badge');
    if (kvmEl) {
      kvmEl.textContent = h.kvm ? 'KVM' : 'TCG';
      kvmEl.className = `badge ${h.kvm ? 'badge-green' : 'badge-amber'}`;
      kvmEl.title = h.kvm ? 'Hardware KVM acceleration active' : (h.kvm_error || 'Software emulation');
    }

    const memPct = h.mem_total_bytes ? Math.min(100, Math.round((h.mem_used_bytes / h.mem_total_bytes) * 100)) : 0;
    const memText = document.getElementById('host-mem-text');
    const memBar = document.getElementById('host-mem-bar');
    if (memText) memText.textContent = `${formatBytes(h.mem_used_bytes)} / ${formatBytes(h.mem_total_bytes)}`;
    if (memBar) {
      memBar.style.width = `${memPct}%`;
      memBar.className = `progress-fill ${memPct > 85 ? 'danger' : memPct > 70 ? 'warn' : ''}`;
    }

    const diskUsed = Math.max(0, (h.disk_total_bytes || 0) - (h.disk_free_bytes || 0));
    const diskPct = h.disk_total_bytes ? Math.min(100, Math.round((diskUsed / h.disk_total_bytes) * 100)) : 0;
    const diskText = document.getElementById('host-disk-text');
    const diskBar = document.getElementById('host-disk-bar');
    if (diskText) diskText.textContent = `${formatBytes(h.disk_free_bytes)} free`;
    if (diskBar) {
      diskBar.style.width = `${diskPct}%`;
      diskBar.className = `progress-fill ${diskPct > 90 ? 'danger' : 'cyan'}`;
    }

    const cpuText = document.getElementById('host-cpu-text');
    const loadText = document.getElementById('host-load-text');
    if (cpuText) cpuText.textContent = `${h.cpu_cores || '—'} cores`;
    if (loadText) loadText.textContent = `load ${typeof h.load_avg_1 === 'number' ? h.load_avg_1.toFixed(2) : '—'}`;
  }

  function poolPillMeta() {
    const p = state.pool;
    if (!p || !p.target) {
      return {
        label: 'Pool: Off',
        cls: 'btn btn-pool btn-sm',
        title: 'Warm standby pool is off — click to configure pre-warmed VMs'
      };
    }
    const ready = p.ready || 0;
    const warming = p.warming || 0;
    const profile = `${p.mode || 'tiny'} · ${p.preset || 'small'} · ${p.image || 'base'}`;
    if (ready >= p.target) {
      return {
        label: `⚡ ${ready} Warm`,
        cls: 'btn btn-pool warm btn-sm',
        title: `Warm standby pool: ${ready}/${p.target} ready (${profile})`
      };
    }
    return {
      label: `⚡ Warming ${ready}/${p.target}`,
      cls: 'btn btn-pool warming btn-sm',
      title: `Warm standby pool: ${ready} ready, ${warming} warming (${profile})${p.last_error ? ' — ' + p.last_error : ''}`
    };
  }

  function poolPillHTML() {
    const meta = poolPillMeta();
    return `<button class="${meta.cls}" id="btn-pool-status" data-action="open-pool" title="${esc(meta.title)}">${esc(meta.label)}</button>`;
  }

  function patchPoolPill() {
    const btn = document.getElementById('btn-pool-status');
    if (!btn) return;
    const meta = poolPillMeta();
    btn.className = meta.cls;
    btn.textContent = meta.label;
    btn.title = meta.title;
  }

  function renderTopbar() {
    const left = document.getElementById('topbar-left');
    const right = document.getElementById('topbar-right');
    if (!left || !right) return;
    const menuBtn = mobileMenuButtonHTML();

    if (state.view === 'vm' && state.selectedVM) {
      const vm = getVM(state.selectedVM);
      if (!vm) {
        left.innerHTML = `${menuBtn}<button class="btn btn-ghost btn-sm topbar-back-btn" id="btn-back-instances" aria-label="Back to Instances">←<span class="hide-mobile"> Instances</span></button><h1 class="page-title mono">${esc(state.selectedVM)}</h1>`;
        right.innerHTML = '';
        return;
      }
      const m = vmMode(vm);
      const isRunning = vm.state === 'running';
      const isPaused = vm.state === 'paused';
      const isStopped = vm.state === 'stopped' || vm.state === 'error';

      left.innerHTML = `
        ${menuBtn}
        <button class="btn btn-ghost btn-sm topbar-back-btn" id="btn-back-instances" title="Back to Instances" aria-label="Back to Instances">←<span class="hide-mobile"> Instances</span></button>
        <span class="topbar-sep hide-mobile" style="color:var(--border-strong)">/</span>
        <span class="status-dot ${esc(vm.state)}"></span>
        <h1 class="page-title mono">${esc(vm.name)}</h1>
        <span class="badge badge-${esc(vm.state)}">${esc(vm.state)}</span>
        <span class="badge ${m === 'tiny' ? 'badge-tiny' : 'badge-full'}">${m === 'tiny' ? 'TINY' : 'FULL'}</span>
        ${vm.ephemeral ? '<span class="badge badge-scratch" title="Disposable scratch VM — auto-deletes when stopped">SCRATCH</span>' : ''}
        ${vm.gpu_accel ? '<span class="badge badge-gpu" title="3D GPU acceleration (virtio-gpu-gl)">3D</span>' : ''}
        ${vm.tailscale_ip ? `<button class="badge badge-tailnet hide-mobile" id="btn-copy-tailnet" style="cursor:pointer" title="Copy Tailnet address (${esc(vm.tailscale_dns || vm.tailscale_ip)})">Tailnet · ${esc(vm.tailscale_ip)}</button>` : (vm.tailscale ? '<span class="badge badge-purple hide-mobile" title="Auto-enrolling into Tailnet on boot">Tailnet</span>' : '')}
        <button class="btn btn-ghost btn-xs mono hide-mobile" id="btn-copy-alias" title="Copy SSH alias">omamox-${esc(vm.name)}</button>
      `;

      right.innerHTML = `
        ${isRunning ? `
          <div class="split-btn">
            <button class="btn btn-gliff btn-sm" data-gliff-launch="${esc(vm.name)}" title="Launch native Hyprland desktop via Gliff">
              <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8">
                <rect x="1.5" y="2.5" width="13" height="9" rx="1.5"/>
                <path d="M5.5 14h5M8 11.5V14"/>
              </svg>
              Gliff
            </button>
            <button class="btn btn-gliff btn-sm" data-gliff-menu="${esc(vm.name)}" aria-label="Gliff options">▾</button>
          </div>
          <button class="btn btn-sm" data-vm-act="pause" data-vm="${esc(vm.name)}">Pause</button>
          <button class="btn btn-sm" data-vm-act="restart" data-vm="${esc(vm.name)}" title="Reboot guest via guest agent (falls back to hard reset if unavailable)">Restart</button>
          <button class="btn btn-warn btn-sm" data-vm-act="stop" data-vm="${esc(vm.name)}" title="Graceful guest shutdown">Stop</button>
          <button class="btn btn-danger btn-sm" data-vm-act="force-stop" data-vm="${esc(vm.name)}" title="Immediate power off">Force</button>
        ` : ''}
        ${isPaused ? `
          <button class="btn btn-success btn-sm" data-vm-act="resume" data-vm="${esc(vm.name)}">Resume</button>
          <button class="btn btn-danger btn-sm" data-vm-act="force-stop" data-vm="${esc(vm.name)}">Force Stop</button>
        ` : ''}
        ${isStopped ? `
          <button class="btn btn-success btn-sm" data-vm-act="start" data-vm="${esc(vm.name)}">▶ Start Instance</button>
        ` : ''}
      `;
      return;
    }

    const titles = {
      instances: 'Instances',
      images: 'Images & ISOs',
      'ssh-key': 'SSH Keys',
      tailnet: 'Tailnet Auto-Enrollment',
      doctor: 'Host Doctor'
    };
    left.innerHTML = `${menuBtn}<h1 class="page-title">${titles[state.view] || 'Omamox'}</h1>`;

    if (state.view === 'images') {
      right.innerHTML = `
        <button class="btn btn-quick btn-sm" data-action="pull-omarchy-iso" title="Download official Omarchy 4.6.3 installer ISO">⬇ Pull Omarchy 4.6.3 ISO</button>
        <button class="btn btn-sm" data-action="pull-image-url">Pull URL</button>
        <button class="btn btn-sm" data-action="prep-script">Prep Script</button>
        <button class="btn btn-primary btn-sm" data-action="import-image">+ Import Image</button>
      `;
    } else if (state.view === 'tailnet') {
      right.innerHTML = `
        <button class="btn btn-sm" data-action="refresh-tailscale">↻ Refresh Status</button>
        <button class="btn btn-primary btn-sm" id="btn-new-instance" data-action="new-vm">+ New Instance <kbd class="kbd">n</kbd></button>
      `;
    } else if (state.view === 'doctor') {
      right.innerHTML = `
        <button class="btn btn-sm" data-action="rerun-doctor">↻ Re-run Checks</button>
        ${poolPillHTML()}
        <button class="btn btn-quick btn-sm" id="btn-quick-tiny" data-action="quick-tiny" title="Create and start an Omarchy Tiny instance in one click">⚡ Quick Tiny</button>
        <button class="btn btn-primary btn-sm" id="btn-new-instance" data-action="new-vm">+ New Instance <kbd class="kbd">n</kbd></button>
      `;
    } else {
      right.innerHTML = `
        ${poolPillHTML()}
        <button class="btn btn-quick btn-sm" id="btn-quick-tiny" data-action="quick-tiny" title="Create and start an Omarchy Tiny instance in one click">⚡ Quick Tiny</button>
        <button class="btn btn-primary btn-sm" id="btn-new-instance" data-action="new-vm">+ New Instance <kbd class="kbd">n</kbd></button>
      `;
    }
  }

  // ---- Workspace Router ----
  function renderWorkspace() {
    const ws = document.getElementById('workspace');
    if (!ws) return;

    const fixed = state.view === 'vm' && (state.vmTab === 'terminal' || state.vmTab === 'desktop');
    ws.classList.toggle('workspace-fixed', fixed);

    if (state.view === 'instances') renderInstancesView(ws);
    else if (state.view === 'vm') renderVMWorkspace(ws);
    else if (state.view === 'images') renderImagesView(ws);
    else if (state.view === 'ssh-key') renderSSHKeyView(ws);
    else if (state.view === 'tailnet') renderTailnetView(ws);
    else if (state.view === 'doctor') renderDoctorView(ws);
  }

  // ---- View 1: Instances Dashboard ----
  function renderInstancesView(ws) {
    const h = state.host || {};
    const running = state.vms.filter((v) => v.state === 'running').length;
    const tinyCount = state.vms.filter((v) => vmMode(v) === 'tiny').length;
    const fullCount = state.vms.length - tinyCount;

    const statsHTML = `
      <section class="stats-grid" id="instances-stats-strip">
        <div class="stat-card">
          <span class="stat-label">Running Instances</span>
          <span class="stat-value" id="stat-running">${running} <span style="color:var(--text-muted);font-size:14px">/ ${state.vms.length}</span></span>
          <span class="stat-sub">${tinyCount} Tiny · ${fullCount} Full</span>
        </div>
        <div class="stat-card">
          <span class="stat-label">Host Memory</span>
          <span class="stat-value" id="stat-mem">${formatBytes(h.mem_used_bytes)}</span>
          <span class="stat-sub" id="stat-mem-sub">of ${formatBytes(h.mem_total_bytes)} (${formatBytes(h.mem_avail_bytes)} avail)</span>
        </div>
        <div class="stat-card">
          <span class="stat-label">Storage Pool</span>
          <span class="stat-value" id="stat-disk">${formatBytes(h.disk_free_bytes)}</span>
          <span class="stat-sub" id="stat-disk-sub">free · ${state.images.length} image${state.images.length === 1 ? '' : 's'}</span>
        </div>
        <div class="stat-card">
          <span class="stat-label">Hypervisor Engine</span>
          <span class="stat-value" style="color:${h.kvm ? 'var(--green)' : 'var(--amber)'}">${h.kvm ? 'KVM Ready' : 'TCG Mode'}</span>
          <span class="stat-sub">${esc([h.arch, h.qemu_version ? h.qemu_version.split('\n')[0].slice(0, 26) : (h.kernel || 'QEMU')].filter(Boolean).join(' · '))}</span>
        </div>
      </section>
    `;

    if (state.vms.length === 0) {
      const hasBaseImage = state.images.some((i) => i.kind !== 'iso');
      ws.innerHTML = `
        ${statsHTML}
        <div id="pull-jobs-wrap">${renderPullJobsPanelHTML()}</div>
        <section class="empty-onboarding">
          <div class="onboarding-hero">
            <h2>Ready to launch your first Omarchy instance</h2>
            <p>Spin up ultra-lightweight <strong>Omarchy Tiny</strong> (~350 MB idle) or <strong>Full Omarchy</strong> desktop VMs with automatic managed Ed25519 SSH keys, passwordless login, live snapshots, and 1-click Gliff.</p>
          </div>
          <div class="onboarding-steps">
            <div class="onboarding-step">
              <span class="step-num">Step 01 · Base Image</span>
              <h3>Pull or Import an Omarchy Image / ISO</h3>
              <p>Download the official Omarchy ISO in 1 click, pull any <code class="mono">.qcow2</code>/<code class="mono">.iso</code> URL, or import a local file.</p>
              <div style="display:flex;gap:8px;flex-wrap:wrap">
                <button class="btn btn-quick btn-sm" data-action="pull-omarchy-iso">⬇ Pull Omarchy 4.6.3 ISO</button>
                <button class="btn btn-sm" data-action="pull-image-url">Pull URL</button>
                <button class="btn btn-sm" data-action="import-image">Import File</button>
                <button class="btn btn-ghost btn-sm" data-action="prep-script">Prep Script</button>
              </div>
            </div>
            <div class="onboarding-step">
              <span class="step-num">Step 02 · Launch</span>
              <h3>Create Tiny or Full Instance</h3>
              <p>Pick a preset, choose Tiny or Full mode, set a username &amp; password (passwordless login ON by default), and jump straight into the Web Terminal or Gliff.</p>
              <div style="display:flex;gap:8px;flex-wrap:wrap">
                ${hasBaseImage ? '<button class="btn btn-quick btn-sm" data-action="quick-tiny">⚡ Quick Tiny</button>' : ''}
                <button class="btn btn-primary btn-sm" data-action="new-vm">+ New Instance</button>
                <button class="btn btn-sm" data-action="import-vm">Import VM</button>
              </div>
            </div>
          </div>
        </section>
      `;
      bindPullJobsEvents(ws);
      return;
    }

    const filtered = filteredVMs();

    ws.innerHTML = `
      ${statsHTML}
      <div class="toolbar-row">
        <div class="search-wrap">
          <svg class="search-icon" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8">
            <circle cx="7" cy="7" r="4.8"/><path d="M10.8 10.8L14 14"/>
          </svg>
          <input class="search-input" id="vm-filter-input" type="text" placeholder="Filter instances..." value="${esc(state.filterQuery)}">
          <kbd class="kbd search-kbd">/</kbd>
        </div>
        <div class="toolbar-actions-right">
          <div class="pill-group" id="vm-filter-pills">
            ${['all', 'running', 'stopped', 'tiny', 'full']
              .map((f) => `<button class="pill-btn ${state.filterMode === f ? 'active' : ''}" data-filter="${f}">${f[0].toUpperCase() + f.slice(1)}</button>`)
              .join('')}
          </div>
          <button class="btn btn-sm" data-action="import-vm" title="Import a portable .tar.gz VM archive">Import VM</button>
        </div>
      </div>

      <div id="vm-grid-wrap">
        ${renderInstancesGridInner(filtered)}
      </div>
    `;

    const input = ws.querySelector('#vm-filter-input');
    if (input) {
      input.addEventListener('input', (e) => {
        state.filterQuery = e.target.value;
        patchInstancesGrid();
      });
    }
    ws.querySelectorAll('[data-filter]').forEach((btn) => {
      btn.addEventListener('click', () => {
        state.filterMode = btn.dataset.filter;
        ws.querySelectorAll('[data-filter]').forEach((b) => b.classList.toggle('active', b === btn));
        patchInstancesGrid();
      });
    });
  }

  function filteredVMs() {
    const q = state.filterQuery.trim().toLowerCase();
    return state.vms.filter((vm) => {
      if (q && !vm.name.toLowerCase().includes(q) && !(vm.notes || '').toLowerCase().includes(q)) return false;
      if (state.filterMode === 'running' && vm.state !== 'running') return false;
      if (state.filterMode === 'stopped' && vm.state !== 'stopped') return false;
      if (state.filterMode === 'tiny' && vmMode(vm) !== 'tiny') return false;
      if (state.filterMode === 'full' && vmMode(vm) !== 'full') return false;
      return true;
    });
  }

  function renderInstancesGridInner(filtered) {
    if (filtered.length === 0) {
      return `<div class="panel" style="align-items:center;padding:34px;color:var(--text-secondary)">No instances match your filter.</div>`;
    }
    return `<section class="vm-grid">${filtered.map(renderVMCard).join('')}</section>`;
  }

  function patchInstancesGrid() {
    const wrap = document.getElementById('vm-grid-wrap');
    if (!wrap) return;
    wrap.innerHTML = renderInstancesGridInner(filteredVMs());
    const running = state.vms.filter((v) => v.state === 'running').length;
    const statRun = document.getElementById('stat-running');
    if (statRun) statRun.innerHTML = `${running} <span style="color:var(--text-muted);font-size:14px">/ ${state.vms.length}</span>`;
    patchInstancesStatsStrip();
  }

  function patchInstancesStatsStrip() {
    const h = state.host;
    if (!h) return;
    const memEl = document.getElementById('stat-mem');
    const memSub = document.getElementById('stat-mem-sub');
    const diskEl = document.getElementById('stat-disk');
    if (memEl) memEl.textContent = formatBytes(h.mem_used_bytes);
    if (memSub) memSub.textContent = `of ${formatBytes(h.mem_total_bytes)} (${formatBytes(h.mem_avail_bytes)} avail)`;
    if (diskEl) diskEl.textContent = formatBytes(h.disk_free_bytes);
  }

  function renderVMCard(vm) {
    const m = vmMode(vm);
    const isRunning = vm.state === 'running';
    const isPaused = vm.state === 'paused';
    const diskStr = vm.disk_actual_bytes
      ? `${formatBytes(vm.disk_actual_bytes)} / ${vm.disk_gb}G`
      : `${vm.disk_gb} GB`;

    return `
      <article class="vm-card">
        <div class="vm-card-head">
          <div class="vm-title-wrap" data-open-vm="${esc(vm.name)}">
            <span class="status-dot ${esc(vm.state || 'stopped')}"></span>
            <span class="vm-name">${esc(vm.name)}</span>
          </div>
          <div class="vm-badges">
            ${vm.ephemeral ? '<span class="badge badge-scratch" title="Disposable scratch VM — auto-deletes when stopped">SCRATCH</span>' : ''}
            ${vm.gpu_accel ? '<span class="badge badge-gpu" title="3D GPU acceleration (virtio-gpu-gl)">3D</span>' : ''}
            ${vm.tailscale_ip
              ? `<span class="badge badge-tailnet" title="${esc(vm.tailscale_dns || vm.tailscale_ip)}">Tailnet · ${esc(vm.tailscale_ip)}</span>`
              : (vm.tailscale ? '<span class="badge badge-purple" title="Auto-enrolling into Tailnet">Tailnet</span>' : '')}
            <span class="badge ${m === 'tiny' ? 'badge-tiny' : 'badge-full'}">${m === 'tiny' ? 'TINY' : 'FULL'}</span>
            <span class="badge badge-${esc(vm.state || 'stopped')}">${esc(vm.state || 'stopped')}</span>
          </div>
        </div>

        <div class="vm-specs">
          <div class="spec-cell spec-cell-compute">
            <span class="spec-k">${isRunning && (vm.mem_rss_bytes > 0 || vm.cpu_percent > 0) ? 'Live Usage' : 'Compute'}</span>
            <span class="spec-v" title="${vm.vcpus} vCPU · ${formatMemoryMB(vm.memory_mb)} configured">${esc(formatVMCompute(vm))}</span>
          </div>
          <div class="spec-cell">
            <span class="spec-k">Disk</span>
            <span class="spec-v">${diskStr}</span>
          </div>
          <div class="spec-cell">
            <span class="spec-k">Address</span>
            <span class="spec-v">${esc(vmPrimaryAddr(vm))}</span>
          </div>
        </div>

        <div class="vm-meta-row">
          <span class="mono" style="color:var(--text-secondary)">
            ${esc(vm.username || 'omarchy')}@omamox-${esc(vm.name)}
            ${vm.passwordless_login ? ' · <span style="color:var(--green)">autologin</span>' : ''}
          </span>
          <span class="mono" style="color:var(--text-muted)">
            ${isRunning && vm.started_at ? `up ${formatRelativeTime(vm.started_at)}` : (vm.preset || 'custom')}
          </span>
        </div>

        ${vm.last_error ? `<div class="vm-error-banner">${esc(vm.last_error)}</div>` : ''}

        <div class="vm-card-actions">
          <div class="vm-card-actions-left">
            ${isRunning ? `
              <button class="btn btn-primary btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="terminal">
                &gt;_ Terminal
              </button>
              <div class="split-btn">
                <button class="btn btn-gliff btn-sm" data-gliff-launch="${esc(vm.name)}" title="Launch Gliff native Hyprland desktop">Gliff</button>
                <button class="btn btn-gliff btn-sm" data-gliff-menu="${esc(vm.name)}" aria-label="Gliff options">▾</button>
              </div>
            ` : isPaused ? `
              <button class="btn btn-success btn-sm" data-vm-act="resume" data-vm="${esc(vm.name)}">▶ Resume</button>
              <button class="btn btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="config">Inspect</button>
            ` : `
              <button class="btn btn-success btn-sm" data-vm-act="start" data-vm="${esc(vm.name)}">▶ Start</button>
              <button class="btn btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="snapshots">Snapshots</button>
              <button class="btn btn-ghost btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="config">Config</button>
            `}
          </div>
          <div class="vm-card-actions-right">
            ${isRunning ? `
              <button class="btn btn-ghost btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="desktop" title="Embedded VNC &amp; Desktop">Screen</button>
              <button class="btn btn-ghost btn-sm" data-vm-act="stop" data-vm="${esc(vm.name)}" title="Graceful shutdown">Stop</button>
            ` : ''}
          </div>
        </div>
      </article>
    `;
  }

  // ---- View 2: VM Workspace ----
  function renderVMWorkspace(ws) {
    const vm = getVM(state.selectedVM);
    if (!vm) {
      ws.innerHTML = `<div class="panel">Instance <code class="mono">${esc(state.selectedVM)}</code> not found.</div>`;
      return;
    }

    const tabs = [
      { id: 'terminal', label: 'Terminal' },
      { id: 'desktop', label: 'Desktop & Gliff' },
      { id: 'snapshots', label: 'Snapshots' },
      { id: 'config', label: 'Overview & Config' },
      { id: 'logs', label: 'Logs' }
    ];

    ws.innerHTML = `
      <div class="vm-workspace">
        <div class="vm-subnav">
          <div class="tab-bar">
            ${tabs
              .map((t) => `<button class="tab-btn ${state.vmTab === t.id ? 'active' : ''}" data-vm-tab="${t.id}">${t.label}</button>`)
              .join('')}
          </div>
          <div class="vm-subnav-meta mono" id="vm-subnav-meta">
            ${esc(vmSubnavMetaText(vm))}
          </div>
        </div>
        <div class="vm-tab-body ${state.vmTab === 'terminal' || state.vmTab === 'desktop' ? 'no-scroll' : ''}" id="vm-tab-body"></div>
      </div>
    `;

    ws.querySelectorAll('[data-vm-tab]').forEach((btn) => {
      btn.addEventListener('click', () => navigate('vm', vm.name, btn.dataset.vmTab));
    });

    renderVMTabBody();
  }

  function renderVMTabBody() {
    const body = document.getElementById('vm-tab-body');
    const vm = getVM(state.selectedVM);
    if (!body || !vm) return;

    if (state.vmTab === 'terminal') renderTerminalTab(body, vm);
    else if (state.vmTab === 'desktop') renderDesktopTab(body, vm);
    else if (state.vmTab === 'snapshots') renderSnapshotsTab(body, vm);
    else if (state.vmTab === 'config') renderConfigTab(body, vm);
    else if (state.vmTab === 'logs') renderLogsTab(body, vm);
  }

  // ---- Crown Jewel Multi-Tab Terminal ----
  function getTermStore(vmName) {
    if (!state.termStore[vmName]) {
      state.termStore[vmName] = {
        initialized: false,
        activeId: null,
        seq: 0,
        fontSize: window.innerWidth <= 768 ? 12 : 13.5,
        zenMode: false,
        allowClipboard: false,
        tabs: []
      };
    }
    return state.termStore[vmName];
  }

  function createTermTab(vmName, mode = 'ssh') {
    const store = getTermStore(vmName);
    store.initialized = true;
    store.seq++;
    const id = `t-${vmName}-${store.seq}`;
    const hostEl = document.createElement('div');
    hostEl.className = 'term-canvas-host';

    const tab = {
      id,
      vmName,
      mode,
      title: mode === 'ssh' ? `SSH #${store.seq}` : `Serial #${store.seq}`,
      status: 'disconnected',
      statusDetail: 'Connecting...',
      cols: 100,
      rows: 30,
      ws: null,
      term: null,
      hostEl
    };

    const term = new window.OmamoxTerminal(hostEl, {
      fontSize: store.fontSize,
      allowOsc52: !!store.allowClipboard,
      onData: (data) => {
        if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
          tab.ws.send(ENC.encode(data));
        }
      },
      onResize: (cols, rows) => {
        tab.cols = cols;
        tab.rows = rows;
        if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
          tab.ws.send(JSON.stringify({ type: 'resize', cols, rows }));
        }
        updateTermStatusBar(vmName);
      },
      onTitle: (title) => {
        if (title && title.trim()) {
          tab.dynamicTitle = title.trim().slice(0, 28);
          renderTermTabsBar(vmName);
        }
      },
      onCopy: () => {
        toast('Copied terminal selection', 'success', 1600);
      },
      onModifierChange: ({ ctrl }) => {
        const ctrlBtn = document.getElementById('term-softkey-ctrl');
        if (ctrlBtn) {
          ctrlBtn.classList.toggle('active', !!ctrl);
          ctrlBtn.setAttribute('aria-pressed', ctrl ? 'true' : 'false');
        }
      }
    });

    tab.term = term;
    store.tabs.push(tab);
    store.activeId = id;
    connectTermTab(tab);
    return tab;
  }

  function connectTermTab(tab, opts = {}) {
    if (tab.ws) {
      const oldWs = tab.ws;
      tab.ws = null;
      try { oldWs.close(); } catch (_) {}
    }

    if (tab.term) {
      tab.term.reset();
      if (opts.reconnect) {
        tab.term.writeln('\x1b[38;2;122;162;247m● Reconnecting...\x1b[0m');
      }
    }

    const vm = getVM(tab.vmName);
    tab.status = 'connecting';
    tab.statusDetail = tab.mode === 'ssh' ? `Connecting SSH · omamox-${tab.vmName}...` : 'Connecting Serial · ttyS0...';
    updateTermStatusBar(tab.vmName);
    renderTermTabsBar(tab.vmName);

    if (vm && vm.state !== 'running' && vm.state !== 'starting') {
      tab.status = 'disconnected';
      tab.statusDetail = 'Instance is stopped';
      tab.term.writeln(`\x1b[38;2;224;175;104m● Instance "${tab.vmName}" is currently ${vm.state}.\x1b[0m`);
      tab.term.writeln('\x1b[38;2;137;147;184m  Start the instance, then click Reconnect.\x1b[0m');
      updateTermStatusBar(tab.vmName);
      renderTermTabsBar(tab.vmName);
      return;
    }

    const url = wsURL(
      `/api/v1/vms/${encodeURIComponent(tab.vmName)}/ws/terminal?mode=${encodeURIComponent(tab.mode)}&cols=${tab.cols}&rows=${tab.rows}`
    );
    const ws = new WebSocket(url);
    ws.binaryType = 'arraybuffer';
    tab.ws = ws;

    const markReady = () => {
      tab.status = 'connected';
      tab.statusDetail = tab.mode === 'ssh' ? `SSH · omamox-${tab.vmName}` : 'Serial · ttyS0';
      updateTermStatusBar(tab.vmName);
      renderTermTabsBar(tab.vmName);
      if (window.innerWidth > 768 && state.selectedVM === tab.vmName && state.vmTab === 'terminal') {
        tab.term.focus();
      }
    };

    ws.onopen = () => {
      if (tab.ws !== ws) return;
      ws.send(JSON.stringify({ type: 'resize', cols: tab.cols, rows: tab.rows }));
      if (tab.mode === 'serial') {
        markReady();
      } else {
        tab.status = 'connecting';
        tab.statusDetail = `Waiting for SSH · omamox-${tab.vmName}...`;
        updateTermStatusBar(tab.vmName);
        renderTermTabsBar(tab.vmName);
      }
    };

    ws.onmessage = (ev) => {
      if (tab.ws !== ws) return;
      if (ev.data instanceof ArrayBuffer) {
        tab.term.write(new Uint8Array(ev.data));
      } else if (typeof ev.data === 'string') {
        if (ev.data.startsWith('{')) {
          try {
            const ctrl = JSON.parse(ev.data);
            if (ctrl && ctrl.type === 'ready') {
              markReady();
              return;
            }
          } catch (_) {}
        }
        tab.term.write(ev.data);
      }
    };

    ws.onerror = () => {
      if (tab.ws !== ws) return;
      tab.status = 'error';
      tab.statusDetail = 'Connection error';
      updateTermStatusBar(tab.vmName);
    };

    ws.onclose = () => {
      if (tab.ws !== ws) return;
      tab.ws = null;
      tab.status = 'disconnected';
      tab.statusDetail = 'Session closed';
      tab.term.writeln('\r\n\x1b[38;2;247;118;142m● Connection closed.\x1b[0m \x1b[38;2;137;147;184mClick Reconnect or switch to Serial Console.\x1b[0m');
      updateTermStatusBar(tab.vmName);
      renderTermTabsBar(tab.vmName);
    };
  }

  function closeTermTab(vmName, tabId) {
    const store = getTermStore(vmName);
    const idx = store.tabs.findIndex((t) => t.id === tabId);
    if (idx < 0) return;
    const [tab] = store.tabs.splice(idx, 1);
    if (tab.ws) {
      const ws = tab.ws;
      tab.ws = null;
      try { ws.close(); } catch (_) {}
    }
    if (tab.term) tab.term.destroy();
    if (store.activeId === tabId) {
      store.activeId = store.tabs.length > 0 ? store.tabs[Math.max(0, idx - 1)].id : null;
    }
    if (state.view === 'vm' && state.selectedVM === vmName && state.vmTab === 'terminal') {
      mountActiveTermTab(vmName);
    }
  }

  function destroyAllTermSessions(vmName) {
    const store = state.termStore[vmName];
    if (store) {
      for (const tab of store.tabs) {
        if (tab.ws) {
          const ws = tab.ws;
          tab.ws = null;
          try { ws.close(); } catch (_) {}
        }
        if (tab.term) tab.term.destroy();
      }
      delete state.termStore[vmName];
    }
    delete state.gliffCache[vmName];
    delete state.snapshotsCache[vmName];
    delete state.logsCache[vmName];
  }

  function getActiveTermTab(vmName) {
    const store = getTermStore(vmName);
    return store.tabs.find((t) => t.id === store.activeId) || store.tabs[0] || null;
  }

  function renderTerminalTab(body, vm) {
    const store = getTermStore(vm.name);
    if (!store.initialized) {
      store.initialized = true;
      if (store.tabs.length === 0) {
        createTermTab(vm.name, 'ssh');
      }
    }

    body.innerHTML = `
      <div class="term-shell ${store.zenMode ? 'zen-mode' : ''}" id="term-shell">
        <div class="term-tabs-bar">
          <div class="term-tabs-list" id="term-tabs-list"></div>
          <div class="term-tabs-actions">
            <button class="btn btn-xs" id="term-add-ssh">+ New SSH</button>
            <button class="btn btn-ghost btn-xs" id="term-add-serial">+ Serial</button>
          </div>
        </div>

        <div class="term-toolbar">
          <div class="term-toolbar-group">
            <div class="pill-group" id="term-mode-switch">
              <button class="pill-btn" data-tmode="ssh">SSH<span class="hide-mobile"> (Managed Key)</span></button>
              <button class="pill-btn" data-tmode="serial">Serial<span class="hide-mobile"> Console</span></button>
            </div>
            <button class="btn btn-xs" id="term-reconnect-btn">↻<span class="hide-mobile"> Reconnect</span></button>
            <button class="btn btn-xs" id="term-snap-btn" title="Take a live timestamped snapshot of this VM now">Snapshot</button>
            <button class="btn btn-ghost btn-xs" id="term-clear-btn">Clear</button>
            <button class="btn btn-ghost btn-xs" id="term-copy-btn">Copy</button>
            <button class="btn btn-ghost btn-xs ${store.allowClipboard ? 'btn-clip-on' : ''}" id="term-clip-btn" aria-pressed="${store.allowClipboard ? 'true' : 'false'}" title="Allow guest apps to write host clipboard via OSC 52 (off by default)">Clipboard: ${store.allowClipboard ? 'ON' : 'OFF'}</button>
          </div>
          <div class="term-toolbar-group">
            <button class="btn btn-ghost btn-xs mono" id="term-font-dec" title="Decrease font size">A-</button>
            <span class="mono" style="font-size:11.5px;color:var(--text-muted);min-width:34px;text-align:center" id="term-font-label">${store.fontSize}px</span>
            <button class="btn btn-ghost btn-xs mono" id="term-font-inc" title="Increase font size">A+</button>
            <button class="btn btn-xs" id="term-zen-btn">${store.zenMode ? 'Exit Zen' : 'Zen'}</button>
          </div>
        </div>

        <div class="term-chips-bar">
          <span class="chips-label">Quick Cmds</span>
          ${QUICK_COMMANDS.map((q) => `<button class="cmd-chip" data-quick-cmd="${esc(q.cmd)}">${esc(q.label)}</button>`).join('')}
        </div>

        <div class="term-viewport" id="term-viewport"></div>

        <div class="term-softkeys" id="term-softkeys" aria-label="Terminal touch keys">
          <button type="button" class="softkey-btn softkey-kbd" id="term-softkey-kbd" title="Show virtual keyboard" aria-label="Show keyboard">⌨</button>
          <button type="button" class="softkey-btn" data-softkey="Escape">ESC</button>
          <button type="button" class="softkey-btn" data-softkey="Tab">TAB</button>
          <button type="button" class="softkey-btn" id="term-softkey-ctrl" data-softmod="ctrl" aria-pressed="false">CTRL</button>
          <button type="button" class="softkey-btn" data-softkey="ArrowUp" aria-label="Up arrow">↑</button>
          <button type="button" class="softkey-btn" data-softkey="ArrowDown" aria-label="Down arrow">↓</button>
          <button type="button" class="softkey-btn" data-softkey="ArrowLeft" aria-label="Left arrow">←</button>
          <button type="button" class="softkey-btn" data-softkey="ArrowRight" aria-label="Right arrow">→</button>
          <button type="button" class="softkey-btn" data-softkey="|">|</button>
          <button type="button" class="softkey-btn" data-softkey="/">/</button>
          <button type="button" class="softkey-btn" data-softkey="~">~</button>
          <button type="button" class="softkey-btn softkey-danger" data-softkey="Ctrl+C">^C</button>
          <button type="button" class="softkey-btn" data-softkey="Ctrl+D">^D</button>
        </div>

        <div class="term-statusbar">
          <div class="term-status-left">
            <span id="term-status-badge" class="badge badge-muted">Connecting</span>
            <span id="term-status-detail"></span>
          </div>
          <div class="term-status-right">
            <span id="term-dims">100×30</span>
            <span class="term-desktop-hint" style="color:var(--text-muted)">Ctrl+Shift+C/V · Wheel scroll</span>
          </div>
        </div>
      </div>
    `;

    body.querySelector('#term-add-ssh').addEventListener('click', () => {
      createTermTab(vm.name, 'ssh');
      mountActiveTermTab(vm.name);
    });
    body.querySelector('#term-add-serial').addEventListener('click', () => {
      createTermTab(vm.name, 'serial');
      mountActiveTermTab(vm.name);
    });
    body.querySelectorAll('[data-tmode]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const active = getActiveTermTab(vm.name);
        if (!active || active.mode === btn.dataset.tmode) return;
        active.mode = btn.dataset.tmode;
        active.dynamicTitle = null;
        active.title = active.mode === 'ssh' ? `SSH #${active.id.split('-').pop()}` : `Serial #${active.id.split('-').pop()}`;
        connectTermTab(active);
        renderTermTabsBar(vm.name);
        updateTermModePills(vm.name);
      });
    });
    body.querySelector('#term-reconnect-btn').addEventListener('click', () => {
      const active = getActiveTermTab(vm.name);
      if (active) {
        connectTermTab(active, { reconnect: true });
      }
    });
    body.querySelector('#term-snap-btn').addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const snapName = defaultSnapshotName();
      btn.disabled = true;
      btn.textContent = 'Saving...';
      try {
        await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots`, { name: snapName });
        toast(`Snapshot "${snapName}" saved`, 'success');
        fetchSnapshots(vm.name);
      } catch (err) {
        toast(`Snapshot failed: ${err.message}`, 'error');
      } finally {
        btn.disabled = false;
        btn.textContent = 'Snapshot';
      }
    });
    body.querySelector('#term-clear-btn').addEventListener('click', () => {
      const active = getActiveTermTab(vm.name);
      if (active) {
        active.term.clear();
        active.term.focus();
      }
    });
    body.querySelector('#term-copy-btn').addEventListener('click', () => {
      const active = getActiveTermTab(vm.name);
      if (active) {
        if (!active.term.copySelection()) toast('Select text in the terminal first', 'info', 2000);
      }
    });
    body.querySelector('#term-clip-btn').addEventListener('click', (e) => {
      store.allowClipboard = !store.allowClipboard;
      for (const tab of store.tabs) {
        if (tab.term) tab.term.setAllowOsc52(store.allowClipboard);
      }
      e.target.textContent = `Clipboard: ${store.allowClipboard ? 'ON' : 'OFF'}`;
      e.target.classList.toggle('btn-clip-on', store.allowClipboard);
      e.target.setAttribute('aria-pressed', store.allowClipboard ? 'true' : 'false');
      toast(
        store.allowClipboard
          ? 'Guest terminal clipboard sync (OSC 52) enabled'
          : 'Guest terminal clipboard sync (OSC 52) disabled',
        'info',
        2200
      );
    });
    body.querySelector('#term-font-dec').addEventListener('click', () => adjustTermFont(vm.name, -1));
    body.querySelector('#term-font-inc').addEventListener('click', () => adjustTermFont(vm.name, 1));
    body.querySelector('#term-zen-btn').addEventListener('click', () => toggleTermZen(vm.name));

    body.querySelectorAll('[data-quick-cmd]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const active = getActiveTermTab(vm.name);
        if (!active || !active.ws || active.ws.readyState !== WebSocket.OPEN || active.status !== 'connected') {
          toast(
            active && active.status === 'connecting' ? 'Waiting for terminal session to become ready...' : 'Terminal not connected',
            'warn'
          );
          return;
        }
        active.ws.send(ENC.encode(btn.dataset.quickCmd + '\r'));
        active.term.focus();
      });
    });

    // Mobile touch soft-key bar handlers
    const softkeysBar = body.querySelector('#term-softkeys');
    if (softkeysBar) {
      softkeysBar.addEventListener('mousedown', (e) => {
        // Prevent losing focus on hidden textarea so the phone keyboard stays open
        if (!e.target.closest('#term-softkey-kbd')) e.preventDefault();
      });
      softkeysBar.querySelector('#term-softkey-kbd')?.addEventListener('click', () => {
        const active = getActiveTermTab(vm.name);
        if (active && active.term) active.term.focusKeyboard();
      });
      softkeysBar.querySelector('#term-softkey-ctrl')?.addEventListener('click', () => {
        const active = getActiveTermTab(vm.name);
        if (active && active.term) {
          active.term.toggleCtrlModifier();
          active.term.focus();
        }
      });
      softkeysBar.querySelectorAll('[data-softkey]').forEach((btn) => {
        btn.addEventListener('click', () => {
          const active = getActiveTermTab(vm.name);
          if (active && active.term) {
            active.term.sendKey(btn.dataset.softkey);
            active.term.focus();
          }
        });
      });
    }

    mountActiveTermTab(vm.name);
  }

  function renderTermTabsBar(vmName) {
    const list = document.getElementById('term-tabs-list');
    if (!list || state.selectedVM !== vmName) return;
    const store = getTermStore(vmName);
    list.innerHTML = store.tabs
      .map((t) => {
        const dotClass = t.status === 'connected' ? 'running' : t.status === 'connecting' ? 'starting' : 'stopped';
        return `
          <div class="term-tab ${t.id === store.activeId ? 'active' : ''}" data-select-ttab="${esc(t.id)}">
            <span class="status-dot ${dotClass}"></span>
            <span>${esc(t.dynamicTitle || t.title)}</span>
            <button class="term-tab-close" data-close-ttab="${esc(t.id)}" title="Close tab">×</button>
          </div>
        `;
      })
      .join('');

    list.querySelectorAll('[data-select-ttab]').forEach((el) => {
      el.addEventListener('click', (e) => {
        if (e.target.closest('[data-close-ttab]')) return;
        store.activeId = el.dataset.selectTtab;
        mountActiveTermTab(vmName);
      });
    });
    list.querySelectorAll('[data-close-ttab]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        closeTermTab(vmName, btn.dataset.closeTtab);
      });
    });
  }

  function updateTermModePills(vmName) {
    const active = getActiveTermTab(vmName);
    document.querySelectorAll('#term-mode-switch [data-tmode]').forEach((btn) => {
      btn.classList.toggle('active', !!active && btn.dataset.tmode === active.mode);
      btn.disabled = !active;
    });
    ['term-reconnect-btn', 'term-clear-btn', 'term-copy-btn'].forEach((id) => {
      const el = document.getElementById(id);
      if (el) el.disabled = !active;
    });
  }

  function updateTermStatusBar(vmName) {
    if (state.view !== 'vm' || state.selectedVM !== vmName || state.vmTab !== 'terminal') return;
    const active = getActiveTermTab(vmName);
    const badge = document.getElementById('term-status-badge');
    const detail = document.getElementById('term-status-detail');
    const dims = document.getElementById('term-dims');
    if (!active) {
      if (badge) {
        badge.className = 'badge badge-muted';
        badge.textContent = 'IDLE';
      }
      if (detail) detail.textContent = 'No open terminal tabs';
      if (dims) dims.textContent = '—';
      return;
    }
    if (badge) {
      const cls =
        active.status === 'connected'
          ? 'badge-green'
          : active.status === 'connecting'
            ? 'badge-amber'
            : active.status === 'error'
              ? 'badge-rose'
              : 'badge-muted';
      badge.className = `badge ${cls}`;
      badge.textContent = active.status.toUpperCase();
    }
    if (detail) detail.textContent = active.statusDetail || '';
    if (dims) dims.textContent = `${active.cols}×${active.rows}`;
  }

  function mountActiveTermTab(vmName) {
    const viewport = document.getElementById('term-viewport');
    if (!viewport) return;
    const active = getActiveTermTab(vmName);
    viewport.innerHTML = '';
    renderTermTabsBar(vmName);
    updateTermModePills(vmName);
    updateTermStatusBar(vmName);
    if (!active) {
      viewport.innerHTML = `
        <div class="term-empty-state">
          <div class="term-empty-icon">&gt;_</div>
          <div class="term-empty-title">No active terminal sessions</div>
          <div class="term-empty-sub">Open a managed SSH session or attach directly to the serial console for <code class="mono">${esc(vmName)}</code>.</div>
          <div class="term-empty-actions">
            <button type="button" class="btn btn-primary btn-sm" id="term-empty-ssh">+ New SSH</button>
            <button type="button" class="btn btn-sm" id="term-empty-serial">+ Serial Console</button>
          </div>
        </div>
      `;
      viewport.querySelector('#term-empty-ssh')?.addEventListener('click', () => {
        createTermTab(vmName, 'ssh');
        mountActiveTermTab(vmName);
      });
      viewport.querySelector('#term-empty-serial')?.addEventListener('click', () => {
        createTermTab(vmName, 'serial');
        mountActiveTermTab(vmName);
      });
      return;
    }
    viewport.appendChild(active.hostEl);
    const ctrlBtn = document.getElementById('term-softkey-ctrl');
    if (ctrlBtn) {
      const ctrlOn = !!(active.term && active.term.ctrlModifier);
      ctrlBtn.classList.toggle('active', ctrlOn);
      ctrlBtn.setAttribute('aria-pressed', ctrlOn ? 'true' : 'false');
    }
    requestAnimationFrame(() => {
      active.term.fit();
      if (window.innerWidth > 768) active.term.focus();
    });
  }

  function adjustTermFont(vmName, delta) {
    const store = getTermStore(vmName);
    store.fontSize = Math.max(10, Math.min(22, Math.round((store.fontSize + delta) * 2) / 2));
    for (const tab of store.tabs) tab.term.setFontSize(store.fontSize);
    const lbl = document.getElementById('term-font-label');
    if (lbl) lbl.textContent = `${store.fontSize}px`;
  }

  function toggleTermZen(vmName, forceVal = null) {
    const store = getTermStore(vmName);
    store.zenMode = forceVal !== null ? forceVal : !store.zenMode;
    const shell = document.getElementById('term-shell');
    const btn = document.getElementById('term-zen-btn');
    if (shell) shell.classList.toggle('zen-mode', store.zenMode);
    if (btn) btn.textContent = store.zenMode ? 'Exit Zen' : 'Zen';
    const active = getActiveTermTab(vmName);
    if (active) requestAnimationFrame(() => { active.term.fit(); active.term.focus(); });
  }

  // ---- Desktop & Gliff + Embedded VNC Tab ----
  function renderDesktopTab(body, vm) {
    const gInfo = state.gliffCache[vm.name];
    const isRunning = vm.state === 'running';
    const tsGliffCmd = vmTailscaleGliffCmd(vm, gInfo);
    const tsTarget = vmTailscaleTarget(vm);

    body.innerHTML = `
      <div class="desktop-layout">
        <div class="gliff-banner" id="gliff-banner">
          <div class="gliff-banner-info">
            <h3>
              One-Click Gliff Remote Desktop
              <span class="badge ${gInfo && gInfo.gliff_available ? 'badge-green' : 'badge-cyan'}" id="gliff-avail-pill">
                ${gInfo ? (gInfo.gliff_available ? 'Gliff Installed' : 'Remote SSH Ready') : 'Checking Gliff...'}
              </span>
              <span class="badge badge-tailnet ${tsTarget ? '' : 'hidden'}" id="gliff-tailnet-pill" title="${esc(vm.tailscale_dns || vm.tailscale_ip || '')}">
                Tailnet · ${esc(tsTarget)}
              </span>
            </h3>
            <p id="gliff-banner-desc">
              Streams native Hyprland over SSH using Omamox's managed key (<code class="mono">omamox-${esc(vm.name)}</code>). Zero passwords required.
            </p>
          </div>
          <div class="gliff-banner-actions">
            <button class="btn btn-gliff btn-sm" id="desk-gliff-btn" ${!isRunning ? 'disabled' : ''}>Launch Gliff</button>
            <button class="btn btn-sm" id="desk-gliff-headless-btn" ${!isRunning ? 'disabled' : ''}>Gliff Headless</button>
            <button class="btn btn-sm ${tsGliffCmd ? '' : 'hidden'}" id="desk-copy-ts-gliff-btn" title="${esc(tsGliffCmd)}">Copy Tailnet Gliff</button>
            <button class="btn btn-ghost btn-sm" id="desk-copy-gliff-btn">Copy Cmd</button>
          </div>
        </div>

        <div class="vnc-card" id="vnc-card">
          <div class="vnc-toolbar">
            <div class="term-toolbar-group">
              <span class="status-dot muted" id="vnc-status-dot"></span>
              <span class="mono" style="font-size:12px;color:var(--text-secondary)" id="vnc-status-text">Live VNC Screen</span>
              <span class="mono" style="font-size:11.5px;color:var(--text-muted)" id="vnc-res-text"></span>
            </div>
            <div class="term-toolbar-group">
              <button class="btn btn-ghost btn-xs mono" data-vnc-combo="super-space" title="Omarchy App Launcher">Super+Space</button>
              <button class="btn btn-ghost btn-xs mono" data-vnc-combo="super-ret" title="Open Terminal">Super+Return</button>
              <button class="btn btn-ghost btn-xs mono" data-vnc-combo="super-w" title="Close Window">Super+W</button>
              <button class="btn btn-ghost btn-xs mono" data-vnc-combo="cad" title="Send Ctrl+Alt+Del">Ctrl+Alt+Del</button>
              <span style="color:var(--border-strong)">|</span>
              <button class="btn btn-ghost btn-xs ${state.vnc.allowClipboard ? 'btn-clip-on' : ''}" id="vnc-clip-btn" aria-pressed="${state.vnc.allowClipboard ? 'true' : 'false'}" title="Allow guest desktop to write host clipboard via VNC (off by default)">Clipboard: ${state.vnc.allowClipboard ? 'ON' : 'OFF'}</button>
              <button class="btn btn-xs" id="vnc-fit-btn">${state.vnc.fit ? 'Fit: ON' : 'Fit: 1:1'}</button>
              <button class="btn btn-xs" id="vnc-fs-btn">Fullscreen</button>
              <button class="btn btn-primary btn-xs" id="vnc-connect-btn" ${!isRunning ? 'disabled' : ''}>Connect</button>
            </div>
          </div>

          <div class="vnc-stage ${state.vnc.fit ? 'fit' : ''}" id="vnc-stage">
            <canvas id="vnc-canvas"></canvas>
            <div class="vnc-overlay" id="vnc-overlay">
              <div style="font-size:14px;color:var(--text-strong)" id="vnc-overlay-title">
                ${isRunning ? 'Connecting to QEMU VNC...' : 'Instance is stopped'}
              </div>
              <div style="font-size:12.5px" id="vnc-overlay-sub">
                ${isRunning ? 'Use Embedded VNC for ISO installation, early boot, or zero-install browser viewing.' : 'Start the instance to view its live screen or launch Gliff.'}
              </div>
            </div>
          </div>
        </div>
      </div>
    `;

    body.querySelector('#desk-gliff-btn').addEventListener('click', () => launchGliff(vm.name, false));
    body.querySelector('#desk-gliff-headless-btn').addEventListener('click', () => launchGliff(vm.name, true));
    body.querySelector('#desk-copy-ts-gliff-btn').addEventListener('click', async () => {
      const info = await fetchGliffInfo(vm.name);
      const cmd = vmTailscaleGliffCmd(getVM(vm.name), info);
      if (cmd) copyToClipboard(cmd, 'Tailnet Gliff command copied');
    });
    body.querySelector('#desk-copy-gliff-btn').addEventListener('click', async () => {
      const info = await fetchGliffInfo(vm.name);
      copyToClipboard((info && info.command) || `gliff omamox-${vm.name}`, 'Gliff command copied');
    });

    const combos = {
      'super-space': [0xffeb, 0x0020],
      'super-ret': [0xffeb, 0xff0d],
      'super-w': [0xffeb, 0x0077],
      cad: [0xffe3, 0xffe9, 0xffff]
    };
    body.querySelectorAll('[data-vnc-combo]').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (state.vnc.client && state.vnc.state === 'connected') {
          state.vnc.client.sendCombo(combos[btn.dataset.vncCombo]);
          document.getElementById('vnc-canvas')?.focus();
        } else {
          toast('VNC is not connected', 'warn');
        }
      });
    });

    body.querySelector('#vnc-clip-btn').addEventListener('click', (e) => {
      state.vnc.allowClipboard = !state.vnc.allowClipboard;
      e.target.textContent = `Clipboard: ${state.vnc.allowClipboard ? 'ON' : 'OFF'}`;
      e.target.classList.toggle('btn-clip-on', state.vnc.allowClipboard);
      e.target.setAttribute('aria-pressed', state.vnc.allowClipboard ? 'true' : 'false');
      toast(
        state.vnc.allowClipboard
          ? 'Guest VNC clipboard sync enabled'
          : 'Guest VNC clipboard sync disabled',
        'info',
        2200
      );
    });

    body.querySelector('#vnc-fit-btn').addEventListener('click', (e) => {
      state.vnc.fit = !state.vnc.fit;
      e.target.textContent = state.vnc.fit ? 'Fit: ON' : 'Fit: 1:1';
      document.getElementById('vnc-stage')?.classList.toggle('fit', state.vnc.fit);
    });

    body.querySelector('#vnc-fs-btn').addEventListener('click', () => {
      const card = document.getElementById('vnc-card');
      if (!card) return;
      if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
      else card.requestFullscreen?.().catch(() => {});
    });

    body.querySelector('#vnc-connect-btn').addEventListener('click', () => {
      if (state.vnc.state === 'connected' || state.vnc.state === 'connecting') {
        teardownVNC();
      } else {
        connectVNC(vm.name);
      }
    });

    if (isRunning) {
      connectVNC(vm.name);
    }
  }

  function patchGliffBanner(vmName) {
    const info = state.gliffCache[vmName];
    const vm = getVM(vmName);
    const pill = document.getElementById('gliff-avail-pill');
    if (pill && info) {
      pill.textContent = info.gliff_available ? 'Gliff Installed' : 'Remote SSH Ready';
      pill.className = `badge ${info.gliff_available ? 'badge-green' : 'badge-cyan'}`;
    }
    const tsPill = document.getElementById('gliff-tailnet-pill');
    const tsBtn = document.getElementById('desk-copy-ts-gliff-btn');
    const tsTarget = vmTailscaleTarget(vm);
    const tsCmd = vmTailscaleGliffCmd(vm, info);
    if (tsPill) {
      tsPill.classList.toggle('hidden', !tsTarget);
      if (tsTarget) {
        tsPill.textContent = `Tailnet · ${tsTarget}`;
        tsPill.title = (vm && (vm.tailscale_dns || vm.tailscale_ip)) || '';
      }
    }
    if (tsBtn) {
      tsBtn.classList.toggle('hidden', !tsCmd);
      tsBtn.title = tsCmd || '';
    }
  }

  function patchDesktopOverlay(vm) {
    if (!vm) return;
    patchGliffBanner(vm.name);
    const isRunning = vm.state === 'running';
    ['desk-gliff-btn', 'desk-gliff-headless-btn', 'vnc-connect-btn'].forEach((id) => {
      const el = document.getElementById(id);
      if (el) el.disabled = !isRunning;
    });
    if (!isRunning && state.vnc.client) {
      teardownVNC();
    }
    const ovTitle = document.getElementById('vnc-overlay-title');
    const ovSub = document.getElementById('vnc-overlay-sub');
    if (ovTitle && state.vnc.state === 'disconnected') {
      ovTitle.textContent = isRunning ? 'Ready to connect' : 'Instance is stopped';
    }
    if (ovSub && state.vnc.state === 'disconnected') {
      ovSub.textContent = isRunning
        ? 'Click Connect to view the live QEMU VNC screen, or launch Gliff above.'
        : 'Start the instance to view its live screen or launch Gliff.';
    }
  }

  function connectVNC(vmName) {
    teardownVNC();
    const canvas = document.getElementById('vnc-canvas');
    if (!canvas) return;
    state.vnc.vmName = vmName;

    const client = new window.OmamoxRFB(canvas, {
      onState: (st, msg) => {
        state.vnc.state = st;
        state.vnc.detail = msg;
        const dot = document.getElementById('vnc-status-dot');
        const txt = document.getElementById('vnc-status-text');
        const ov = document.getElementById('vnc-overlay');
        const ovTitle = document.getElementById('vnc-overlay-title');
        const btn = document.getElementById('vnc-connect-btn');

        if (dot) dot.className = `status-dot ${st === 'connected' ? 'running' : st === 'error' ? 'error' : st === 'disconnected' ? 'stopped' : 'starting'}`;
        if (txt) txt.textContent = msg || st;
        if (btn) btn.textContent = st === 'connected' || st === 'connecting' ? 'Disconnect' : 'Connect';
        if (ov) ov.classList.toggle('hidden', st === 'connected');
        if (ovTitle && st !== 'connected') ovTitle.textContent = msg || 'VNC Disconnected';
      },
      onResize: (w, h) => {
        state.vnc.width = w;
        state.vnc.height = h;
        const res = document.getElementById('vnc-res-text');
        if (res) res.textContent = `${w}×${h}`;
      },
      onClipboard: (text) => {
        if (!state.vnc.allowClipboard) return;
        if (text && navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).catch(() => {});
        }
      }
    });

    state.vnc.client = client;
    client.connect(wsURL(`/api/v1/vms/${encodeURIComponent(vmName)}/ws/vnc`));
  }

  function teardownVNC() {
    if (state.vnc.client) {
      state.vnc.client.destroy();
      state.vnc.client = null;
    }
    state.vnc.state = 'disconnected';
  }

  // ---- Snapshots Tab ----
  function renderSnapshotsTab(body, vm) {
    const snaps = state.snapshotsCache[vm.name] || [];
    const isLive = vm.state === 'running' || vm.state === 'paused';
    const defaultName = defaultSnapshotName();

    body.innerHTML = `
      <div class="form-stack" style="gap:16px">
        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Create Snapshot</h3>
              <p class="panel-sub">
                ${isLive
                  ? `Instance is ${esc(vm.state)} — captures live <strong style="color:var(--cyan)">RAM + Disk</strong> state via QMP for instant rollback.`
                  : 'Instance is stopped — captures a fast offline <strong style="color:var(--text-strong)">Disk only</strong> qcow2 snapshot.'}
              </p>
            </div>
            <span class="badge ${isLive ? 'badge-cyan' : 'badge-muted'}">${isLive ? 'Live RAM + Disk' : 'Offline Disk'}</span>
          </div>
          <form id="snap-create-form" class="input-row">
            <input class="input mono" id="snap-name-input" type="text" placeholder="${esc(defaultName)}" value="">
            <button class="btn btn-primary" type="submit" id="snap-create-btn">Create Snapshot</button>
          </form>
        </div>

        <div class="panel">
          <div class="panel-head">
            <h3 class="panel-title">Snapshots (${snaps.length})</h3>
            <button class="btn btn-ghost btn-xs" id="snap-refresh-btn">↻ Refresh</button>
          </div>
          ${snaps.length === 0
            ? `<div style="padding:20px 0;color:var(--text-muted);text-align:center">No snapshots yet. Create one before upgrades or experiments for 1-click rollback.</div>`
            : `
              <div class="table-scroll"><table class="data-table">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Type</th>
                    <th>VM State Size</th>
                    <th>Created</th>
                    <th style="text-align:right">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  ${snaps
                    .map((s) => {
                      const canBranch = vm.state === 'stopped' || vm.state === 'error';
                      return `
                        <tr>
                          <td class="mono" style="font-weight:600;color:var(--text-strong)">${esc(s.name)}</td>
                          <td>
                            <span class="badge ${s.has_ram ? 'badge-cyan' : 'badge-muted'}">
                              ${s.has_ram ? 'RAM + Disk' : 'Disk only'}
                            </span>
                          </td>
                          <td class="mono">${esc(s.vm_size || '0 B')}</td>
                          <td class="mono" style="color:var(--text-secondary)">${formatTimestamp(s.created_at)}</td>
                          <td style="text-align:right">
                            <div style="display:inline-flex;gap:6px">
                              <button class="btn btn-sm" data-snap-clone="${esc(s.name)}" ${canBranch ? '' : 'disabled'} title="${canBranch ? 'Branch a new VM from this snapshot' : 'Stop instance before branching from a snapshot'}">Clone</button>
                              <button class="btn btn-sm" data-snap-restore="${esc(s.name)}">Restore</button>
                              <button class="btn btn-danger btn-sm" data-snap-delete="${esc(s.name)}">Delete</button>
                            </div>
                          </td>
                        </tr>
                      `;
                    })
                    .join('')}
                </tbody>
              </table></div>
            `
          }
        </div>
      </div>
    `;

    body.querySelector('#snap-create-form').addEventListener('submit', (e) => {
      e.preventDefault();
      const name = body.querySelector('#snap-name-input').value.trim() || defaultSnapshotName();
      withBusyButton(body.querySelector('#snap-create-btn'), 'Saving...', async () => {
        await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots`, { name });
        toast(`Snapshot "${name}" created`, 'success');
        await fetchSnapshots(vm.name);
        renderIfActiveTab(vm.name, 'snapshots');
      }, 'Snapshot failed');
    });

    body.querySelector('#snap-refresh-btn').addEventListener('click', async () => {
      await fetchSnapshots(vm.name);
      renderIfActiveTab(vm.name, 'snapshots');
    });

    body.querySelectorAll('[data-snap-clone]').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (btn.disabled) return;
        openCloneModal(vm.name, btn.dataset.snapClone);
      });
    });

    body.querySelectorAll('[data-snap-restore]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const snapName = btn.dataset.snapRestore;
        openConfirmModal({
          title: `Restore snapshot "${snapName}"?`,
          message: `Current disk (and live RAM if running or paused) state of "${vm.name}" will revert to snapshot "${snapName}". Unsaved changes will be lost.`,
          confirmText: 'Restore Snapshot',
          onConfirm: async () => {
            await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots/${encodeURIComponent(snapName)}/restore`);
            toast(`Restored snapshot "${snapName}"`, 'success');
            await fetchSnapshots(vm.name);
            renderIfActiveTab(vm.name, 'snapshots');
          }
        });
      });
    });

    body.querySelectorAll('[data-snap-delete]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const snapName = btn.dataset.snapDelete;
        openConfirmModal({
          title: `Delete snapshot "${snapName}"?`,
          message: `This permanently deletes snapshot "${snapName}" from "${vm.name}".`,
          confirmText: 'Delete',
          danger: true,
          onConfirm: async () => {
            await api('DELETE', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots/${encodeURIComponent(snapName)}`);
            toast(`Deleted snapshot "${snapName}"`, 'success');
            await fetchSnapshots(vm.name);
            renderIfActiveTab(vm.name, 'snapshots');
          }
        });
      });
    });
  }

  // ---- Overview & Config Tab ----
  function renderConfigTab(body, vm) {
    const m = vmMode(vm);
    const isStopped = vm.state === 'stopped' || vm.state === 'error';
    const gInfo = state.gliffCache[vm.name];
    const sshCmd = (gInfo && gInfo.ssh_command) || `ssh omamox-${vm.name}`;
    const gliffCmd = (gInfo && gInfo.command) || `gliff omamox-${vm.name}`;
    const tsGliffCmd = vmTailscaleGliffCmd(vm, gInfo);
    const tsSummary = vm.tailscale_ip
      ? `${vm.tailscale_ip}${vm.tailscale_dns ? ` (${vm.tailscale_dns})` : ''}`
      : (vm.tailscale ? 'Enabled (enrolling on boot)' : 'Disabled');

    body.innerHTML = `
      <div class="form-stack" style="gap:16px">
        <div class="two-col">
          <div class="panel">
            <div class="panel-head">
              <h3 class="panel-title">Instance Specification</h3>
              <span class="badge ${m === 'tiny' ? 'badge-tiny' : 'badge-full'}">${m === 'tiny' ? 'Omarchy Tiny' : 'Full Omarchy'}</span>
            </div>
            <div class="kv-list">
              <span class="kv-k">Preset</span><span class="kv-v mono">${esc(vm.preset || 'custom')}</span>
              <span class="kv-k">Compute</span><span class="kv-v mono">${vm.vcpus} vCPUs · ${formatMemoryMB(vm.memory_mb)}</span>
              ${vm.state === 'running' && (vm.mem_rss_bytes > 0 || vm.cpu_percent > 0)
                ? `<span class="kv-k">Live Usage</span><span class="kv-v mono" style="color:var(--cyan)">${esc(formatVMCompute(vm))}</span>`
                : ''}
              <span class="kv-k">Disk</span><span class="kv-v mono">${vm.disk_gb} GB (${formatBytes(vm.disk_actual_bytes)} allocated)</span>
              <span class="kv-k">Architecture</span><span class="kv-v mono">${esc(vm.arch || state.host?.arch || 'x86_64')} · ${vm.uefi ? 'OVMF UEFI' : 'Legacy BIOS'}</span>
              <span class="kv-k">Graphics</span><span class="kv-v mono">${vm.gpu_accel ? '3D GPU (virtio-gpu-gl)' : 'Standard VirtIO GPU'}</span>
              ${vm.ephemeral ? '<span class="kv-k">Lifecycle</span><span class="kv-v"><span class="badge badge-scratch">Disposable Scratch — auto-deletes on stop</span></span>' : ''}
              <span class="kv-k">Base Image</span><span class="kv-v mono">${esc(vm.image || 'Blank disk')}</span>
              <span class="kv-k">Installer ISO</span><span class="kv-v mono">${esc(vm.iso || 'None')}</span>
              <span class="kv-k">Account</span>
              <span class="kv-v mono">
                ${esc(vm.username || 'omarchy')}
                ${vm.passwordless_login ? '<span class="badge badge-green" style="margin-left:6px">Passwordless Auto-Login</span>' : ''}
                ${vm.password_set ? '<span class="badge badge-muted" style="margin-left:4px">Password Set</span>' : ''}
              </span>
              <span class="kv-k">Network</span><span class="kv-v mono">${esc(vm.network_mode || 'user')}${vm.bridge_name ? ` (${esc(vm.bridge_name)})` : ''} · ${esc(vmPrimaryAddr(vm))}</span>
              <span class="kv-k">Tailnet</span><span class="kv-v mono">${esc(tsSummary)}${vm.tailscale && vm.tailscale_tags ? ` · ${esc(vm.tailscale_tags)}` : ''}</span>
              <span class="kv-k">Created</span><span class="kv-v mono">${formatTimestamp(vm.created_at)}</span>
            </div>
          </div>

          <div class="panel">
            <div class="panel-head">
              <h3 class="panel-title">Quick Connect &amp; Lifecycle</h3>
            </div>
            <div class="field">
              <label>Gliff Native Hyprland Desktop</label>
              <div class="input-row">
                <input class="input mono" readonly value="${esc(gliffCmd)}">
                <button class="btn btn-sm" id="cfg-copy-gliff">Copy</button>
              </div>
            </div>
            ${tsGliffCmd ? `
              <div class="field">
                <label>Tailnet Gliff (from any Tailnet device)</label>
                <div class="input-row">
                  <input class="input mono" readonly value="${esc(tsGliffCmd)}">
                  <button class="btn btn-sm" id="cfg-copy-ts-gliff">Copy</button>
                </div>
              </div>
            ` : ''}
            <div class="field">
              <label>Managed SSH Session</label>
              <div class="input-row">
                <input class="input mono" readonly value="${esc(sshCmd)}">
                <button class="btn btn-sm" id="cfg-copy-ssh">Copy</button>
              </div>
            </div>
            <div style="display:flex;gap:8px;flex-wrap:wrap;padding-top:6px;border-top:1px solid var(--border)">
              <button class="btn btn-sm" id="cfg-clone-btn" ${!isStopped ? 'disabled title="Stop instance first to clone"' : ''}>Clone Instance</button>
              <button class="btn btn-sm" id="cfg-seal-btn" ${!isStopped ? 'disabled title="Stop instance first to seal"' : ''}>Seal as Base Image</button>
              <button class="btn btn-sm" id="cfg-export-btn" ${!isStopped ? 'disabled title="Stop instance first to export"' : 'title="Download portable .tar.gz VM archive"'}>Export (.tar.gz)</button>
              <button class="btn btn-danger btn-sm" id="cfg-delete-btn" style="margin-left:auto">Delete Instance</button>
            </div>
          </div>
        </div>

        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Edit Configuration</h3>
              <p class="panel-sub">${isStopped ? 'Adjust hardware, mode, autologin, or notes for this stopped instance.' : 'Stop the instance to modify vCPUs, memory, mode, or ISO.'}</p>
            </div>
          </div>
          <form id="cfg-edit-form" class="form-stack">
            <div class="form-grid-3">
              <div class="field">
                <label>Mode</label>
                <select class="select" name="mode" ${!isStopped ? 'disabled' : ''}>
                  <option value="tiny" ${m === 'tiny' ? 'selected' : ''}>Omarchy Tiny</option>
                  <option value="full" ${m === 'full' ? 'selected' : ''}>Full Omarchy</option>
                </select>
              </div>
              <div class="field">
                <label>vCPUs</label>
                <input class="input mono" type="number" name="vcpus" min="1" max="64" value="${vm.vcpus}" ${!isStopped ? 'disabled' : ''}>
              </div>
              <div class="field">
                <label>Memory (MB)</label>
                <input class="input mono" type="number" name="memory_mb" min="512" step="256" value="${vm.memory_mb}" ${!isStopped ? 'disabled' : ''}>
              </div>
            </div>
            <div class="form-grid-2">
              ${toggleRow({ name: 'passwordless_login', title: 'Passwordless Auto-Login', desc: `Automatically log in ${vm.username || 'omarchy'} on boot`, checked: !!vm.passwordless_login, disabled: !isStopped })}
              ${toggleRow({ name: 'auto_start', title: 'Auto-Start with Daemon', desc: 'Boot this instance when Omamox starts', checked: !!vm.auto_start })}
            </div>
            <div class="form-grid-2">
              ${toggleRow({ name: 'ephemeral', title: 'Disposable Scratch VM', desc: 'Auto-delete disk and config when stopped', checked: !!vm.ephemeral, disabled: !isStopped })}
              ${toggleRow({ name: 'gpu_accel', title: '3D GPU Acceleration (virtio-gpu-gl)', desc: state.host && state.host.gpu_accel_available === false ? 'Host QEMU lacks virtio-gpu-gl / egl-headless support' : 'Enable OpenGL/VirGL 3D acceleration via egl-headless', checked: !!vm.gpu_accel, disabled: !isStopped })}
            </div>
            <div class="field">
              <label>Notes</label>
              <textarea class="textarea" name="notes" placeholder="Optional notes...">${esc(vm.notes || '')}</textarea>
            </div>
            <div style="display:flex;justify-content:flex-end">
              <button class="btn btn-primary btn-sm" type="submit">Save Changes</button>
            </div>
          </form>
        </div>

        ${(vm.shares && vm.shares.length) || (vm.port_forwards && vm.port_forwards.length) ? `
          <div class="two-col">
            <div class="panel">
              <h3 class="panel-title">Host Shares (9p)</h3>
              ${vm.shares && vm.shares.length
                ? vm.shares.map((s) => `<div class="mono" style="font-size:12.5px">${esc(s.tag)} → ${esc(s.host_path)} ${s.read_only ? '(ro)' : '(rw)'}</div>`).join('')
                : `<span style="color:var(--text-muted)">None configured</span>`}
            </div>
            <div class="panel">
              <h3 class="panel-title">Port Forwards</h3>
              ${vm.port_forwards && vm.port_forwards.length
                ? vm.port_forwards.map((p) => `<div class="mono" style="font-size:12.5px">${esc(p.protocol || 'tcp')} ${esc(p.host_ip || '127.0.0.1')}:${p.host_port} → :${p.guest_port}</div>`).join('')
                : `<span style="color:var(--text-muted)">None configured</span>`}
            </div>
          </div>
        ` : ''}
      </div>
    `;

    body.querySelector('#cfg-copy-gliff').addEventListener('click', () => copyToClipboard(gliffCmd, 'Gliff command copied'));
    body.querySelector('#cfg-copy-ts-gliff')?.addEventListener('click', () => copyToClipboard(tsGliffCmd, 'Tailnet Gliff command copied'));
    body.querySelector('#cfg-copy-ssh').addEventListener('click', () => copyToClipboard(sshCmd, 'SSH command copied'));
    body.querySelector('#cfg-clone-btn').addEventListener('click', () => openCloneModal(vm.name));
    body.querySelector('#cfg-seal-btn').addEventListener('click', () => openSealModal(vm.name));
    body.querySelector('#cfg-export-btn').addEventListener('click', () => {
      if (!isStopped) return;
      const link = document.createElement('a');
      link.href = `/api/v1/vms/${encodeURIComponent(vm.name)}/export`;
      link.download = `${vm.name}.omamox.tar.gz`;
      document.body.appendChild(link);
      link.click();
      link.remove();
      toast(`Downloading ${vm.name}.omamox.tar.gz...`, 'info');
    });
    body.querySelector('#cfg-delete-btn').addEventListener('click', () => {
      openConfirmModal({
        title: `Delete instance "${vm.name}"?`,
        message: 'This stops the VM if running and permanently deletes its overlay disk, seed ISO, and snapshots.',
        confirmText: 'Delete Instance',
        danger: true,
        onConfirm: async () => {
          await api('DELETE', `/api/v1/vms/${encodeURIComponent(vm.name)}?force=true`);
          destroyAllTermSessions(vm.name);
          toast(`Deleted ${vm.name}`, 'success');
          await refreshVMs(false);
          navigate('instances');
        }
      });
    });

    const editForm = body.querySelector('#cfg-edit-form');
    editForm.addEventListener('input', () => { editForm.dataset.dirty = 'true'; });
    editForm.addEventListener('change', () => { editForm.dataset.dirty = 'true'; });
    editForm.addEventListener('submit', async (e) => {
      e.preventDefault();
      const fd = new FormData(e.target);
      const payload = {};
      const nextAutoStart = e.target.elements.auto_start.checked;
      if (nextAutoStart !== !!vm.auto_start) {
        payload.auto_start = nextAutoStart;
      }
      const nextNotes = String(fd.get('notes') || '');
      if (nextNotes !== String(vm.notes || '')) {
        payload.notes = nextNotes;
      }
      if (isStopped) {
        const modeVal = fd.get('mode');
        if (modeVal && modeVal !== m) {
          payload.mode = modeVal;
          payload.tiny_mode = modeVal === 'tiny';
        }
        const vcpusVal = parseInt(fd.get('vcpus'), 10);
        if (!Number.isNaN(vcpusVal) && vcpusVal !== vm.vcpus) {
          payload.vcpus = vcpusVal;
        }
        const memVal = parseInt(fd.get('memory_mb'), 10);
        if (!Number.isNaN(memVal) && memVal !== vm.memory_mb) {
          payload.memory_mb = memVal;
        }
        const nextPwless = e.target.elements.passwordless_login.checked;
        if (nextPwless !== !!vm.passwordless_login) {
          payload.passwordless_login = nextPwless;
        }
        const nextEphemeral = e.target.elements.ephemeral.checked;
        if (nextEphemeral !== !!vm.ephemeral) {
          payload.ephemeral = nextEphemeral;
        }
        const nextGPU = e.target.elements.gpu_accel.checked;
        if (nextGPU !== !!vm.gpu_accel) {
          payload.gpu_accel = nextGPU;
        }
      }
      if (Object.keys(payload).length === 0) {
        editForm.dataset.dirty = 'false';
        toast('No configuration changes to save', 'info', 2000);
        return;
      }
      try {
        const updated = await api('PATCH', `/api/v1/vms/${encodeURIComponent(vm.name)}`, payload);
        upsertVM(updated);
        editForm.dataset.dirty = 'false';
        toast('Configuration saved', 'success');
        renderSidebar();
        renderTopbar();
        renderIfActiveTab(vm.name, 'config');
      } catch (err) {
        toast(`Update failed: ${err.message}`, 'error');
      }
    });
  }

  // ---- Logs Tab ----
  function renderLogsTab(body, vm) {
    const logs = state.logsCache[vm.name] ?? 'Loading logs...';
    body.innerHTML = `
      <div class="form-stack" style="flex:1;min-height:0">
        <div class="toolbar-row">
          <span style="font-size:13px;color:var(--text-secondary)">QEMU &amp; Console Logs for <code class="mono">${esc(vm.name)}</code></span>
          <div style="display:flex;gap:8px">
            <button class="btn btn-sm" id="logs-copy-btn">Copy Logs</button>
            <button class="btn btn-sm" id="logs-refresh-btn">↻ Refresh</button>
          </div>
        </div>
        <pre class="log-viewer" id="logs-pre">${esc(logs || '(no log output yet)')}</pre>
      </div>
    `;
    const pre = body.querySelector('#logs-pre');
    if (pre) pre.scrollTop = pre.scrollHeight;
    body.querySelector('#logs-copy-btn').addEventListener('click', () => copyToClipboard(state.logsCache[vm.name] || '', 'Logs copied'));
    body.querySelector('#logs-refresh-btn').addEventListener('click', async () => {
      await fetchLogs(vm.name);
      renderIfActiveTab(vm.name, 'logs');
    });
  }

  // ---- View 3: Images & ISOs ----
  function renderPullJobsPanelHTML() {
    const visible = (state.pullJobs || []).filter((j) => {
      const key = j.id || j.name;
      return key && !state.dismissedPullIds.has(key);
    });
    if (visible.length === 0) return '';

    return `
      <div class="panel">
        <div class="panel-head">
          <div>
            <h3 class="panel-title">Active &amp; Recent Downloads (${visible.length})</h3>
            <p class="panel-sub">Live image downloads streaming into the Omamox storage pool.</p>
          </div>
        </div>
        <div class="pull-jobs-list">
          ${visible
            .map((job) => {
              const key = job.id || job.name;
              const status = job.status || 'running';
              const pct = status === 'done'
                ? 100
                : Math.min(100, Math.max(0, typeof job.percent === 'number' ? job.percent : 0));
              const badgeCls = status === 'done'
                ? 'badge-green'
                : status === 'canceled'
                  ? 'badge-amber'
                  : status === 'error'
                    ? 'badge-rose'
                    : 'badge-cyan';
              const badgeTxt = status === 'done'
                ? 'Complete'
                : status === 'canceled'
                  ? 'Canceled'
                  : status === 'error'
                    ? 'Failed'
                    : 'Downloading';
              const fillCls = status === 'done'
                ? 'green'
                : status === 'canceled'
                  ? 'warn'
                  : status === 'error'
                    ? 'danger'
                    : 'cyan';
              const bytesText = job.bytes_total > 0
                ? `${formatBytes(job.bytes_done || 0)} / ${formatBytes(job.bytes_total)}`
                : `${formatBytes(job.bytes_done || 0)}`;
              return `
                <div class="pull-job-item">
                  <div class="pull-job-head">
                    <div class="pull-job-title">
                      <span>${esc(job.name || 'image')}</span>
                      <span class="badge ${badgeCls}">${badgeTxt}</span>
                    </div>
                    <div style="display:flex;align-items:center;gap:8px">
                      <span class="mono" style="font-size:12px;color:var(--text-strong)">${pct.toFixed(1)}%</span>
                      ${status === 'running' && job.id
                        ? `<button type="button" class="btn btn-danger btn-xs" data-cancel-pull="${esc(job.id)}" title="Cancel download">Cancel</button>`
                        : `<button type="button" class="btn btn-ghost btn-xs" data-dismiss-pull="${esc(key)}" title="Dismiss">✕</button>`}
                    </div>
                  </div>
                  <div class="progress-track"><div class="progress-fill ${fillCls}" style="width:${pct.toFixed(1)}%"></div></div>
                  <div class="pull-job-meta">
                    <span>${esc(bytesText)}</span>
                    ${job.url ? `<span class="pull-job-url" title="${esc(job.url)}">${esc(job.url)}</span>` : ''}
                  </div>
                  ${job.error && status !== 'canceled' ? `<div class="vm-error-banner">${esc(job.error)}</div>` : ''}
                </div>
              `;
            })
            .join('')}
        </div>
      </div>
    `;
  }

  function bindPullJobsEvents(root) {
    if (!root) return;
    root.querySelectorAll('[data-cancel-pull]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.dataset.cancelPull;
        if (!id) return;
        withBusyButton(btn, 'Canceling...', async () => {
          await api('DELETE', `/api/v1/images/pulls/${encodeURIComponent(id)}`);
          await refreshImages();
        }, 'Cancel failed');
      });
    });
    root.querySelectorAll('[data-dismiss-pull]').forEach((btn) => {
      btn.addEventListener('click', () => {
        state.dismissedPullIds.add(btn.dataset.dismissPull);
        patchPullJobsUI();
      });
    });
  }

  function patchPullJobsUI() {
    const wrap = document.getElementById('pull-jobs-wrap');
    if (!wrap) return;
    wrap.innerHTML = renderPullJobsPanelHTML();
    bindPullJobsEvents(wrap);
  }

  async function startOmarchyISOPull(triggerBtn) {
    const run = async () => {
      const job = await api('POST', '/api/v1/images/pull', { url: 'omarchy-iso' });
      upsertPullJob(job);
      toast(`Started downloading ${job.name || 'Omarchy 4.6.3 ISO'}`, 'success');
      if (state.view !== 'images' && !(state.view === 'instances' && state.vms.length === 0)) {
        navigate('images');
      } else {
        patchPullJobsUI();
      }
    };
    if (triggerBtn) {
      const idle = triggerBtn.textContent;
      triggerBtn.disabled = true;
      triggerBtn.textContent = 'Starting...';
      try {
        await run();
      } catch (err) {
        toast(`Pull failed: ${err.message}`, 'error');
      } finally {
        triggerBtn.disabled = false;
        triggerBtn.textContent = idle;
      }
    } else {
      try { await run(); } catch (err) { toast(`Pull failed: ${err.message}`, 'error'); }
    }
  }

  function openPullImageModal() {
    showFormModal({
      title: 'Pull Image or ISO from URL',
      formId: 'pull-img-form',
      submitText: 'Start Download',
      busyText: 'Starting...',
      errPrefix: 'Pull failed',
      bodyHTML: `
        <div class="field">
          <label for="pull-url">Image URL (HTTPS)</label>
          <input class="input mono" id="pull-url" name="url" required placeholder="https://iso.omarchy.org/omarchy-4.6.3-x86.iso">
          <span class="hint-text">Supports <code class="mono">.iso</code>, <code class="mono">.qcow2</code>, <code class="mono">.qcow2.gz</code>, and <code class="mono">.qcow2.zst</code>.</span>
        </div>
        <div class="form-grid-2">
          <div class="field">
            <label for="pull-name">Image Name (optional)</label>
            <input class="input mono" id="pull-name" name="name" placeholder="Auto-derived from URL">
          </div>
          <div class="field">
            <label for="pull-kind">Kind</label>
            <select class="select" id="pull-kind" name="kind">
              <option value="base">Base Disk Template (qcow2/raw)</option>
              <option value="iso">Installer ISO</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="pull-sha256">SHA256 Checksum (optional)</label>
          <input class="input mono" id="pull-sha256" name="sha256" placeholder="64-char hex digest to verify download integrity">
        </div>
        <div class="field">
          <label for="pull-desc">Description (optional)</label>
          <input class="input" id="pull-desc" name="description" placeholder="e.g. Golden Omarchy Tiny image">
        </div>
        ${toggleRow({ name: 'tiny_ready', title: 'Omarchy Tiny Ready', desc: 'Mark base disk image as prepped for Omarchy Tiny seed provisioning', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const job = await api('POST', '/api/v1/images/pull', {
          url: String(fd.get('url') || '').trim(),
          name: String(fd.get('name') || '').trim(),
          kind: fd.get('kind') || 'base',
          sha256: String(fd.get('sha256') || '').trim(),
          description: String(fd.get('description') || '').trim(),
          tiny_ready: form.elements.tiny_ready.checked
        });
        closeModal();
        upsertPullJob(job);
        toast(`Downloading "${job.name || 'image'}"...`, 'success');
        if (state.view !== 'images' && !(state.view === 'instances' && state.vms.length === 0)) {
          navigate('images');
        } else {
          patchPullJobsUI();
        }
      }
    });
  }

  function renderImagesView(ws) {
    const bases = state.images.filter((i) => i.kind !== 'iso');
    const isos = state.images.filter((i) => i.kind === 'iso');

    const renderTable = (items, emptyText) => {
      if (items.length === 0) {
        return `<div style="padding:18px 0;color:var(--text-muted);text-align:center">${emptyText}</div>`;
      }
      return `
        <div class="table-scroll"><table class="data-table">
          <thead>
            <tr>
              <th>Name</th>
              <th>Format</th>
              <th>Size</th>
              <th>Flags</th>
              <th>Path / Description</th>
              <th style="text-align:right">Actions</th>
            </tr>
          </thead>
          <tbody>
            ${items
              .map(
                (img) => `
                  <tr>
                    <td class="mono" style="font-weight:600;color:var(--text-strong)">${esc(img.name)}</td>
                    <td class="mono">${esc(img.format || img.kind)}</td>
                    <td class="mono">${formatBytes(img.size_bytes)}${img.virtual_size ? ` <span style="color:var(--text-muted)">/ ${formatBytes(img.virtual_size)}</span>` : ''}</td>
                    <td>
                      <div style="display:inline-flex;gap:5px;flex-wrap:wrap">
                        ${img.tiny_ready ? '<span class="badge badge-tiny">Tiny Ready</span>' : '<span class="badge badge-muted">Standard</span>'}
                        ${img.kernel_path ? '<span class="badge badge-cyan" title="Direct-kernel fast boot enabled">⚡ Fast Boot</span>' : ''}
                      </div>
                    </td>
                    <td>
                      <div class="mono" style="font-size:12px;color:var(--text-secondary)">${esc(img.path)}</div>
                      ${img.description ? `<div style="font-size:12px;color:var(--text-muted)">${esc(img.description)}</div>` : ''}
                    </td>
                    <td style="text-align:right">
                      <div style="display:inline-flex;gap:6px">
                        <button class="btn btn-primary btn-xs" data-launch-from-img="${esc(img.name)}" data-img-kind="${esc(img.kind)}">Launch VM</button>
                        <button class="btn btn-danger btn-xs" data-del-img="${esc(img.name)}">Delete</button>
                      </div>
                    </td>
                  </tr>
                `
              )
              .join('')}
          </tbody>
        </table></div>
      `;
    };

    ws.innerHTML = `
      <div id="pull-jobs-wrap">${renderPullJobsPanelHTML()}</div>

      <div class="panel">
        <div class="panel-head">
          <div>
            <h3 class="panel-title">Base Templates (${bases.length})</h3>
            <p class="panel-sub">Copy-on-write qcow2 backing images for instant Omarchy Tiny &amp; Full VM cloning.</p>
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap">
            <button class="btn btn-sm" data-action="pull-image-url">Pull URL</button>
            <button class="btn btn-sm" data-action="prep-script">Golden Image Prep Script</button>
            <button class="btn btn-primary btn-sm" data-action="import-image">+ Import Image</button>
          </div>
        </div>
        ${renderTable(bases, 'No base templates imported yet. Pull a qcow2 URL, import a file, or seal a configured VM.')}
      </div>

      <div class="panel">
        <div class="panel-head">
          <div>
            <h3 class="panel-title">Installer ISOs (${isos.length})</h3>
            <p class="panel-sub">Bootable installation media attached to blank instances.</p>
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap">
            <button class="btn btn-quick btn-sm" data-action="pull-omarchy-iso">⬇ Pull Omarchy 4.6.3 ISO</button>
          </div>
        </div>
        ${renderTable(isos, 'No installer ISOs imported yet. Click "⬇ Pull Omarchy 4.6.3 ISO" above to download the official ISO.')}
      </div>
    `;

    bindPullJobsEvents(ws);

    ws.querySelectorAll('[data-launch-from-img]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const name = btn.dataset.launchFromImg;
        const kind = btn.dataset.imgKind;
        openNewVMModal(kind === 'iso' ? { iso: name, image: '' } : { image: name });
      });
    });
    ws.querySelectorAll('[data-del-img]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const name = btn.dataset.delImg;
        openConfirmModal({
          title: `Delete image "${name}"?`,
          message: 'Make sure no running or stopped instances still depend on this backing image.',
          confirmText: 'Delete Image',
          danger: true,
          onConfirm: async () => {
            await api('DELETE', `/api/v1/images/${encodeURIComponent(name)}`);
            toast(`Deleted image "${name}"`, 'success');
            await refreshImages();
          }
        });
      });
    });
  }

  // ---- View 4: SSH Keys ----
  function sshKeyIdentity(line) {
    const parts = String(line || '').trim().split(/\s+/);
    return parts.length >= 2 ? `${parts[0]} ${parts[1]}` : String(line || '').trim();
  }

  function renderSSHKeyView(ws) {
    const k = state.sshKey || {};
    const authKeys = Array.isArray(k.authorized_keys) ? k.authorized_keys : [];
    const hostKey = (k.host_ssh_key || '').trim();
    const hostKeyId = hostKey ? sshKeyIdentity(hostKey) : '';
    const hostKeyAlreadyAdded = hostKeyId && authKeys.some((ak) => sshKeyIdentity(ak.public_key) === hostKeyId);
    const canImportHostKey = Boolean(hostKey && !hostKeyAlreadyAdded);

    ws.innerHTML = `
      <div class="form-stack" style="max-width:920px;gap:16px">
        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Authorized Public Keys for New VMs</h3>
              <p class="panel-sub">All saved SSH public keys are automatically injected into every newly created VM (including warm standby pool claims).</p>
            </div>
            <span class="badge ${authKeys.length > 0 ? 'badge-green' : 'badge-muted'}">${authKeys.length} ${authKeys.length === 1 ? 'Key' : 'Keys'}</span>
          </div>

          <form id="ssh-key-add-form" class="form-stack">
            <div class="field">
              <label for="ssh-key-label">Label (optional)</label>
              <input class="input" id="ssh-key-label" name="label" maxlength="128" autocomplete="off"
                placeholder="e.g. MacBook Pro — auto-fills from key comment if blank">
            </div>
            <div class="field">
              <label for="ssh-key-input">SSH Public Key(s)</label>
              <textarea class="textarea mono" id="ssh-key-input" name="public_key" rows="3" required
                placeholder="Paste one or more ssh-ed25519 / ssh-rsa / ecdsa public keys (one per line)..."></textarea>
            </div>
            <div class="ssh-key-form-actions">
              <button type="submit" class="btn btn-primary btn-sm" id="ssh-key-add-btn">Add Key(s)</button>
              ${canImportHostKey ? `
                <button type="button" class="btn btn-sm" id="ssh-key-import-host-btn" title="Import this host's detected ~/.ssh public key">
                  + Import Host Key
                </button>
              ` : ''}
            </div>
          </form>

          <div class="ssh-keys-divider"></div>

          ${authKeys.length === 0
            ? `
              <div class="ssh-keys-empty">
                No extra authorized SSH public keys saved yet. Paste a key above${canImportHostKey ? ' or click <strong>+ Import Host Key</strong>' : ''} so you can SSH from your laptop or other machines into every new VM.
              </div>
            `
            : `
              <div class="table-scroll">
                <table class="data-table ssh-keys-table">
                  <thead>
                    <tr>
                      <th>Label</th>
                      <th>Type</th>
                      <th>Fingerprint</th>
                      <th>Added</th>
                      <th style="text-align:right">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    ${authKeys
                      .map(
                        (item) => `
                          <tr>
                            <td class="ssh-key-label-cell" data-label="Label">
                              <span class="ssh-key-label-text">${esc(item.label || item.id)}</span>
                            </td>
                            <td data-label="Type">
                              <span class="badge badge-cyan">${esc(item.key_type)}</span>
                            </td>
                            <td class="mono ssh-key-fp-cell" data-label="Fingerprint" title="${esc(item.fingerprint)}">
                              ${esc(item.fingerprint)}
                            </td>
                            <td class="mono ssh-key-date-cell" data-label="Added">
                              ${formatTimestamp(item.added_at)}
                            </td>
                            <td class="ssh-key-actions-cell" data-label="Actions">
                              <div class="ssh-key-row-actions">
                                <button type="button" class="btn btn-ghost btn-xs" data-copy-auth-key="${esc(item.id)}">Copy</button>
                                <button type="button" class="btn btn-danger btn-xs" data-del-auth-key="${esc(item.id)}" data-del-auth-label="${esc(item.label || item.id)}">Remove</button>
                              </div>
                            </td>
                          </tr>
                        `
                      )
                      .join('')}
                  </tbody>
                </table>
              </div>
            `
          }
        </div>

        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Omamox Managed Key (Built-in)</h3>
              <p class="panel-sub">Auto-generated Ed25519 identity always injected automatically into every VM for Web Terminal, <code class="mono">omamox ssh</code>, and 1-click Gliff.</p>
            </div>
            <span class="badge badge-green">Always Injected</span>
          </div>

          <div class="field">
            <label>Public Key (authorized_keys format)</label>
            <pre class="code-block" id="ssh-pubkey-pre">${esc(k.public_key || 'Not loaded')}</pre>
            <div style="display:flex;gap:8px;margin-top:6px">
              <button class="btn btn-sm" id="btn-copy-pubkey">Copy Public Key</button>
            </div>
          </div>

          <div class="kv-list" style="padding-top:8px;border-top:1px solid var(--border)">
            <span class="kv-k">Fingerprint</span><span class="kv-v mono">${esc(k.fingerprint || '—')}</span>
            <span class="kv-k">Private Key Path</span><span class="kv-v mono">${esc(k.private_key_path || '—')}</span>
            <span class="kv-k">SSH Config Path</span><span class="kv-v mono">${esc(k.ssh_config_path || '—')}</span>
          </div>

          <div class="field" style="padding-top:8px;border-top:1px solid var(--border)">
            <label>Using from your host shell</label>
            <pre class="code-block">ssh omamox-&lt;instance&gt;
gliff omamox-&lt;instance&gt;
omamox keys add --label laptop @~/.ssh/id_ed25519.pub</pre>
          </div>
        </div>
      </div>
    `;

    const addForm = ws.querySelector('#ssh-key-add-form');
    if (addForm) {
      addForm.addEventListener('input', () => { addForm.dataset.dirty = 'true'; });
      addForm.addEventListener('submit', (e) => {
        e.preventDefault();
        const fd = new FormData(addForm);
        const label = String(fd.get('label') || '').trim();
        const publicKey = String(fd.get('public_key') || '').trim();
        if (!publicKey) return;
        const addBtn = ws.querySelector('#ssh-key-add-btn');
        withBusyButton(addBtn, 'Adding...', async () => {
          const added = await api('POST', '/api/v1/ssh-keys', { label, public_key: publicKey });
          addForm.dataset.dirty = 'false';
          if (Array.isArray(added) && added.length > 0) {
            toast(`Added ${added.length} authorized SSH key${added.length === 1 ? '' : 's'}`, 'success');
          } else {
            toast('Key is already authorized (duplicate skipped)', 'info');
          }
          await refreshSSHKeys();
        }, 'Add key failed');
      });
    }

    const importHostBtn = ws.querySelector('#ssh-key-import-host-btn');
    if (importHostBtn && hostKey) {
      importHostBtn.addEventListener('click', () => {
        withBusyButton(importHostBtn, 'Importing...', async () => {
          const defaultLabel = state.host?.hostname ? `${state.host.hostname} (Host)` : '';
          const added = await api('POST', '/api/v1/ssh-keys', { label: defaultLabel, public_key: hostKey });
          if (Array.isArray(added) && added.length > 0) {
            toast('Imported host SSH key', 'success');
          } else {
            toast('Host SSH key is already authorized', 'info');
          }
          await refreshSSHKeys();
        }, 'Import host key failed');
      });
    }

    ws.querySelectorAll('[data-copy-auth-key]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const match = authKeys.find((ak) => ak.id === btn.dataset.copyAuthKey);
        if (match && match.public_key) {
          copyToClipboard(match.public_key, `Copied "${match.label || match.id}" public key`);
        }
      });
    });

    ws.querySelectorAll('[data-del-auth-key]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const keyId = btn.dataset.delAuthKey;
        const keyLabel = btn.dataset.delAuthLabel || keyId;
        openConfirmModal({
          title: `Remove SSH key "${keyLabel}"?`,
          message: 'New VMs will no longer receive this key automatically. Existing VMs are not modified.',
          confirmText: 'Remove Key',
          danger: true,
          onConfirm: async () => {
            await api('DELETE', `/api/v1/ssh-keys/${encodeURIComponent(keyId)}`);
            toast(`Removed SSH key "${keyLabel}"`, 'success');
            await refreshSSHKeys();
          }
        });
      });
    });

    ws.querySelector('#btn-copy-pubkey')?.addEventListener('click', () => {
      copyToClipboard(k.public_key || '', 'Managed SSH public key copied');
    });
  }

  // ---- Phone QR Modal ----
  async function openPhoneQRModal() {
    const card = showModal(
      `
        <div class="modal-head">
          <h2>Phone QR Unlock</h2>
          <button class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <div class="modal-body form-stack" id="qr-modal-body" style="align-items:center;text-align:center">
          <div style="padding:26px 0;color:var(--text-secondary)">Generating unlock QR code...</div>
        </div>
        <div class="modal-foot" style="justify-content:space-between">
          <button type="button" class="btn btn-ghost btn-sm" id="qr-modal-tailnet-btn">Tailnet Serve Settings</button>
          <button type="button" class="btn btn-sm" data-modal-close>Close</button>
        </div>
      `,
      'modal-sm'
    );

    card.querySelector('#qr-modal-tailnet-btn')?.addEventListener('click', () => {
      closeModal();
      navigate('tailnet');
    });

    const body = card.querySelector('#qr-modal-body');
    try {
      const qr = await fetchAuthQR();
      const safeSVG = renderSafeQRSVG(qr && qr.svg);
      body.innerHTML = `
        <div style="display:flex;gap:6px;flex-wrap:wrap;justify-content:center">
          <span class="badge ${qr.serve_enabled ? 'badge-green' : 'badge-amber'}">
            ${qr.serve_enabled ? 'Tailscale Serve HTTPS Active' : 'Local HTTP URL'}
          </span>
        </div>
        ${qr.serve_enabled && qr.serve_url
          ? `<a class="serve-url-link" href="${esc(qr.serve_url)}" target="_blank" rel="noopener noreferrer">${esc(qr.serve_url)}</a>`
          : `<p class="qr-sub">Enable <strong>Tailscale Serve</strong> on the Tailnet tab to access Omamox over private HTTPS from anywhere.</p>`}
        <div class="qr-box qr-box-lg">${safeSVG || '<span style="color:#0b0d14;font-size:12px">QR unavailable</span>'}</div>
        <p class="qr-caption">Scan with your phone to open &amp; unlock Omamox</p>
        <p class="qr-sub">The unlock token is stripped from the browser URL immediately on load.</p>
        <div class="qr-actions" style="justify-content:center">
          <button type="button" class="btn btn-primary btn-sm" id="qr-modal-copy-btn">Copy Unlock Link</button>
        </div>
      `;
      body.querySelector('#qr-modal-copy-btn')?.addEventListener('click', () => {
        if (qr && qr.url) copyToClipboard(qr.url, 'Phone unlock link copied');
      });
    } catch (err) {
      body.innerHTML = `<div class="vm-error-banner" style="width:100%">Failed to load QR code: ${esc(err.message)}</div>`;
    }
  }

  // ---- View 4b: Tailnet Auto-Enrollment ----
  function renderTailnetView(ws) {
    const ts = state.tailscale || { tailscale_ssh: true };
    const hostTailnet = ts.host_tailnet || '';
    const sshEnabled = ts.tailscale_ssh !== false;
    const prefix = (ts.hostname_prefix || '').trim();
    const magicDNSSample = `${prefix ? `${prefix}-` : ''}<vm-name>.${hostTailnet || '<tailnet>'}`;
    const hasAnyCred = Boolean(ts.oauth_configured || ts.configured);
    const qr = state.authQR;
    const safeSVG = qr ? renderSafeQRSVG(qr.svg) : '';

    ws.innerHTML = `
      <div class="form-stack" style="max-width:880px;gap:16px">
        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Remote Access &amp; Phone QR</h3>
              <p class="panel-sub">Expose the Omamox dashboard over private Tailnet HTTPS and scan from your phone for instant 1-tap unlock.</p>
            </div>
            <span class="badge ${ts.serve_enabled ? 'badge-green' : 'badge-muted'}">${ts.serve_enabled ? 'HTTPS Serve Active' : 'Local Only'}</span>
          </div>

          ${toggleRow({
            id: 'ts-serve-toggle',
            name: 'serve_enabled',
            title: 'Expose Management UI on Tailnet HTTPS',
            desc: ts.serve_enabled
              ? 'Tailscale Serve is publishing this Omamox UI with automatic TLS on your Tailnet'
              : 'Run tailscale serve --bg to reach Omamox securely from your phone or laptop over HTTPS',
            checked: !!ts.serve_enabled
          })}

          ${ts.serve_enabled && ts.serve_url ? `
            <div class="serve-url-row">
              <a class="serve-url-link" href="${esc(ts.serve_url)}" target="_blank" rel="noopener noreferrer">${esc(ts.serve_url)}</a>
              <button type="button" class="btn btn-xs" id="ts-copy-serve-url">Copy HTTPS URL</button>
            </div>
          ` : ''}

          <div class="qr-card-layout" id="ts-qr-card">
            <div class="qr-box" id="ts-qr-box">
              ${safeSVG || '<span style="color:#0b0d14;font-size:11px;font-family:var(--font-mono)">Loading QR...</span>'}
            </div>
            <div class="qr-meta">
              <p class="qr-caption">Scan with your phone to open &amp; unlock Omamox</p>
              <p class="qr-sub" id="ts-qr-sub">
                ${qr && qr.serve_enabled
                  ? 'Points directly to your Tailscale Serve HTTPS endpoint and auto-authenticates on first open.'
                  : 'Uses the current host URL with an auto-stripped #unlock= hash. Turn on Tailscale Serve above for off-LAN HTTPS access.'}
              </p>
              <div class="qr-actions">
                <button type="button" class="btn btn-primary btn-sm" id="ts-copy-unlock-btn" ${!(qr && qr.url) ? 'disabled' : ''}>Copy Unlock Link</button>
                <button type="button" class="btn btn-sm" id="ts-open-qr-modal-btn">Enlarge QR</button>
                <button type="button" class="btn btn-ghost btn-sm" id="ts-refresh-qr-btn">↻ Refresh</button>
              </div>
            </div>
          </div>
        </div>

        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Host Tailnet Status</h3>
              <p class="panel-sub">Detected automatically from this host's local Tailscale daemon for MagicDNS naming and Tailnet Gliff commands.</p>
            </div>
            <span class="badge ${ts.host_connected ? 'badge-green' : 'badge-muted'}">${ts.host_connected ? 'Connected' : 'Not Connected'}</span>
          </div>
          <div class="kv-list">
            <span class="kv-k">Host Tailnet</span><span class="kv-v mono">${esc(hostTailnet || 'Not detected')}</span>
            <span class="kv-k">Host Tailscale IP</span><span class="kv-v mono">${esc(ts.host_tailscale_ip || '—')}</span>
            <span class="kv-k">Guest MagicDNS</span><span class="kv-v mono" id="ts-magicdns-preview">${esc(magicDNSSample)}</span>
          </div>
        </div>

        <div class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Automatic VM Enrollment</h3>
              <p class="panel-sub">Enroll every new VM into your Tailnet on first boot. Credentials are stored <code class="mono">0600</code> under <code class="mono">keys/</code> and never written to <code class="mono">state.json</code>.</p>
            </div>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${ts.env_override ? '<span class="badge badge-cyan" title="Overridden via OMAMOX_TAILSCALE_AUTHKEY environment variable">ENV OVERRIDE</span>' : ''}
              ${ts.oauth_configured ? `<span class="badge badge-green">OAuth Active${ts.oauth_client_id_hint ? ` · ${esc(ts.oauth_client_id_hint)}` : ''}</span>` : ''}
              ${ts.configured ? `<span class="badge badge-cyan">Reusable Key${ts.key_hint ? ` · ${esc(ts.key_hint)}` : ''}</span>` : ''}
              ${!hasAnyCred ? '<span class="badge badge-muted">Not Configured</span>' : ''}
            </div>
          </div>

          <form id="ts-config-form" class="form-stack">
            <div class="ts-method-card">
              <div class="ts-method-head">
                <span class="ts-method-title">OAuth Client (Recommended)</span>
                <span class="badge ${ts.oauth_configured ? 'badge-green' : 'badge-cyan'}">${ts.oauth_configured ? 'OAuth Active' : 'Never Expires'}</span>
              </div>
              <p class="ts-method-desc">Mints a fresh single-use ephemeral key for every VM on boot — never expires like 90-day auth keys. Requires at least one ACL tag below (e.g. <code class="mono">tag:omamox</code>).</p>
              <div class="form-grid-2">
                <div class="field">
                  <label for="ts-oauth-id">OAuth Client ID</label>
                  <input class="input mono" id="ts-oauth-id" name="oauth_client_id" autocomplete="off"
                    placeholder="${ts.oauth_configured ? `Leave blank to keep (${esc(ts.oauth_client_id_hint || 'saved')})` : 'k123456CNTRL'}">
                </div>
                <div class="field">
                  <label for="ts-oauth-secret">OAuth Client Secret</label>
                  <div class="input-row">
                    <input class="input mono" id="ts-oauth-secret" name="oauth_client_secret" type="password" autocomplete="off"
                      placeholder="${ts.oauth_configured ? 'Leave blank to keep current secret' : 'tskey-client-...'}">
                    <button type="button" class="btn btn-xs" id="ts-oauth-eye">Show</button>
                  </div>
                </div>
              </div>
            </div>

            <div class="ts-method-card">
              <div class="ts-method-head">
                <span class="ts-method-title">Reusable Auth Key</span>
                <span class="badge ${ts.configured ? 'badge-cyan' : 'badge-muted'}">${ts.configured ? `Saved · ${esc(ts.key_hint || 'saved')}` : 'Optional Fallback'}</span>
              </div>
              <div class="field">
                <label for="ts-auth-key">Auth Key</label>
                <div class="input-row">
                  <input class="input mono" id="ts-auth-key" name="auth_key" type="password" autocomplete="off"
                    placeholder="${ts.configured ? `Leave blank to keep current key (${esc(ts.key_hint || 'saved')})` : 'tskey-auth-...'}">
                  <button type="button" class="btn btn-xs" id="ts-key-eye">Show</button>
                </div>
              </div>
            </div>

            <div class="form-grid-2">
              <div class="field">
                <label for="ts-hostname-prefix">Hostname Prefix (optional)</label>
                <input class="input mono" id="ts-hostname-prefix" name="hostname_prefix" value="${esc(prefix)}" placeholder="e.g. mbu-a2">
                <span class="hint-text" id="ts-prefix-hint">VMs join as <code class="mono">${esc(prefix ? `${prefix}-<vm>` : '<vm>')}</code></span>
              </div>
              <div class="field">
                <label for="ts-default-tags">Default ACL Tags (comma-separated)</label>
                <input class="input mono" id="ts-default-tags" name="default_tags" value="${esc(ts.default_tags || '')}" placeholder="e.g. tag:omamox,tag:dev">
              </div>
            </div>

            ${toggleRow({
              id: 'ts-ssh-toggle',
              name: 'tailscale_ssh',
              title: 'Enable Tailscale SSH (--ssh)',
              desc: 'Allow passwordless SSH and Gliff access over your Tailnet without managing SSH keys per device',
              checked: sshEnabled
            })}

            <div style="display:flex;gap:10px;align-items:center;justify-content:space-between;flex-wrap:wrap;padding-top:6px;border-top:1px solid var(--border)">
              <button type="button" class="btn btn-danger btn-sm" id="ts-clear-key-btn" ${!hasAnyCred ? 'disabled' : ''}>Clear Saved Credentials</button>
              <button type="submit" class="btn btn-primary btn-sm" id="ts-save-btn">Save Tailnet Settings</button>
            </div>
          </form>
        </div>

        <div class="panel">
          <div class="panel-head">
            <h3 class="panel-title">CLI &amp; Remote Gliff Usage</h3>
          </div>
          <pre class="code-block">omamox tailscale set-oauth &lt;client-id&gt; --tags tag:omamox${prefix ? ` --prefix ${esc(prefix)}` : ''}
omamox tailscale serve on
omamox new dev1 --image base
gliff omarchy@${prefix ? `${esc(prefix)}-` : ''}dev1${hostTailnet ? `.${esc(hostTailnet)}` : '.&lt;tailnet&gt;'}</pre>
        </div>
      </div>
    `;

    const patchTailnetQR = (qrData) => {
      const box = ws.querySelector('#ts-qr-box');
      const sub = ws.querySelector('#ts-qr-sub');
      const copyBtn = ws.querySelector('#ts-copy-unlock-btn');
      const svgHTML = qrData ? renderSafeQRSVG(qrData.svg) : '';
      if (box) box.innerHTML = svgHTML || '<span style="color:#0b0d14;font-size:11px">QR unavailable</span>';
      if (sub && qrData) {
        sub.textContent = qrData.serve_enabled
          ? 'Points directly to your Tailscale Serve HTTPS endpoint and auto-authenticates on first open.'
          : 'Uses the current host URL with an auto-stripped #unlock= hash. Turn on Tailscale Serve above for off-LAN HTTPS access.';
      }
      if (copyBtn) copyBtn.disabled = !(qrData && qrData.url);
    };

    // Lazy-load QR if not yet fetched (without disturbing any active form input)
    if (!state.authQR) {
      fetchAuthQR()
        .then((qrData) => {
          if (state.view === 'tailnet') patchTailnetQR(qrData);
        })
        .catch((err) => {
          const box = ws.querySelector('#ts-qr-box');
          if (box) box.innerHTML = `<span style="color:#0b0d14;font-size:11px;padding:6px;text-align:center">${esc(err.message || 'QR unavailable')}</span>`;
        });
    }

    const serveToggle = ws.querySelector('#ts-serve-toggle');
    if (serveToggle) {
      serveToggle.addEventListener('change', async () => {
        const enable = serveToggle.checked;
        serveToggle.disabled = true;
        try {
          const updated = await api('POST', '/api/v1/tailscale/serve', { enable });
          state.tailscale = updated;
          state.authQR = null;
          toast(enable ? 'Tailscale Serve HTTPS enabled' : 'Tailscale Serve disabled', 'success');
          await refreshTailscale();
        } catch (err) {
          serveToggle.checked = !enable;
          serveToggle.disabled = false;
          toast(`Tailscale Serve failed: ${err.message}`, 'error');
        }
      });
    }

    ws.querySelector('#ts-copy-serve-url')?.addEventListener('click', () => {
      if (ts.serve_url) copyToClipboard(ts.serve_url, 'Tailscale Serve URL copied');
    });
    ws.querySelector('#ts-copy-unlock-btn')?.addEventListener('click', () => {
      if (state.authQR && state.authQR.url) copyToClipboard(state.authQR.url, 'Phone unlock link copied');
    });
    ws.querySelector('#ts-open-qr-modal-btn')?.addEventListener('click', () => openPhoneQRModal());
    ws.querySelector('#ts-refresh-qr-btn')?.addEventListener('click', async () => {
      try {
        const qrData = await fetchAuthQR();
        if (state.view === 'tailnet') patchTailnetQR(qrData);
      } catch (err) {
        toast(`Failed to refresh QR: ${err.message}`, 'error');
      }
    });

    const tsForm = ws.querySelector('#ts-config-form');
    if (tsForm) {
      tsForm.addEventListener('input', () => { tsForm.dataset.dirty = 'true'; });
      tsForm.addEventListener('change', () => { tsForm.dataset.dirty = 'true'; });
    }

    const prefixInput = ws.querySelector('#ts-hostname-prefix');
    const prefixHint = ws.querySelector('#ts-prefix-hint');
    const magicPreview = ws.querySelector('#ts-magicdns-preview');
    if (prefixInput) {
      prefixInput.addEventListener('input', () => {
        const p = prefixInput.value.trim();
        if (prefixHint) prefixHint.innerHTML = `VMs join as <code class="mono">${esc(p ? `${p}-<vm>` : '<vm>')}</code>`;
        if (magicPreview) magicPreview.textContent = `${p ? `${p}-` : ''}<vm-name>.${hostTailnet || '<tailnet>'}`;
      });
    }

    const oauthSecretInput = ws.querySelector('#ts-oauth-secret');
    bindPasswordToggle(oauthSecretInput, ws.querySelector('#ts-oauth-eye'));

    const keyInput = ws.querySelector('#ts-auth-key');
    bindPasswordToggle(keyInput, ws.querySelector('#ts-key-eye'));

    ws.querySelector('#ts-config-form')?.addEventListener('submit', (e) => {
      e.preventDefault();
      const form = e.target;
      const saveBtn = ws.querySelector('#ts-save-btn');
      withBusyButton(saveBtn, 'Saving...', async () => {
        const payload = {
          auth_key: keyInput.value.trim(),
          oauth_client_id: form.elements.oauth_client_id.value.trim(),
          oauth_client_secret: oauthSecretInput.value.trim(),
          hostname_prefix: form.elements.hostname_prefix.value.trim(),
          default_tags: form.elements.default_tags.value.trim(),
          tailscale_ssh: form.elements.tailscale_ssh.checked
        };
        const updated = await api('PUT', '/api/v1/tailscale', payload);
        state.tailscale = updated;
        toast('Tailnet settings saved', 'success');
        renderSidebar();
        renderWorkspace();
      }, 'Save failed');
    });

    ws.querySelector('#ts-clear-key-btn')?.addEventListener('click', () => {
      openConfirmModal({
        title: 'Clear saved Tailscale credentials?',
        message: 'Deletes saved Tailscale OAuth client and reusable auth key. Existing VMs remain on your Tailnet; new VMs will no longer auto-enroll unless credentials are provided.',
        confirmText: 'Clear Credentials',
        danger: true,
        onConfirm: async () => {
          const updated = await api('DELETE', '/api/v1/tailscale');
          state.tailscale = updated;
          toast('Cleared saved Tailscale credentials', 'success');
          renderSidebar();
          renderWorkspace();
        }
      });
    });
  }

  // ---- View 5: Host Doctor ----
  function renderDoctorView(ws) {
    const checks = state.doctor || [];
    const passed = checks.filter((c) => c.ok).length;

    ws.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div>
            <h3 class="panel-title">Host Readiness Checks</h3>
            <p class="panel-sub">${passed} of ${checks.length} checks passing on <code class="mono">${esc(state.host?.hostname || 'localhost')}</code></p>
          </div>
          <button class="btn btn-sm" data-action="rerun-doctor">↻ Re-run Checks</button>
        </div>
        <div class="doctor-list">
          ${checks
            .map(
              (c) => `
                <div class="doctor-item ${c.ok ? '' : 'fail'}">
                  <div class="doctor-info">
                    <div class="doctor-name">
                      <span class="status-dot ${c.ok ? 'ok' : 'warn'}"></span>
                      <span>${esc(c.name)}</span>
                      <span class="badge ${c.ok ? 'badge-green' : 'badge-amber'}">${c.ok ? 'OK' : 'ACTION NEEDED'}</span>
                    </div>
                    <div class="doctor-detail">${esc(c.detail)}</div>
                    ${!c.ok && c.fix_hint
                      ? `<div class="doctor-hint"><span>${esc(c.fix_hint)}</span><button class="btn btn-ghost btn-xs" data-copy-hint="${esc(c.fix_hint)}">Copy</button></div>`
                      : ''}
                  </div>
                </div>
              `
            )
            .join('')}
        </div>
      </div>
    `;

    ws.querySelectorAll('[data-copy-hint]').forEach((btn) => {
      btn.addEventListener('click', () => copyToClipboard(btn.dataset.copyHint, 'Fix command copied'));
    });
  }

  // ---- Modals ----
  function closeModal() {
    const root = document.getElementById('modal-root');
    if (root) {
      root.classList.add('hidden');
      root.innerHTML = '';
    }
  }

  function showModal(html, sizeClass = '') {
    const root = document.getElementById('modal-root');
    if (!root) return null;
    root.innerHTML = `<div class="modal-card ${sizeClass}">${html}</div>`;
    root.classList.remove('hidden');
    root.querySelectorAll('[data-modal-close]').forEach((btn) => btn.addEventListener('click', closeModal));
    return root.querySelector('.modal-card');
  }

  function showFormModal({ title, formId, bodyHTML, submitText, busyText = 'Working...', errPrefix = '', sizeClass = '', onSubmit }) {
    const card = showModal(
      `
        <div class="modal-head">
          <h2>${esc(title)}</h2>
          <button class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <form id="${esc(formId)}" class="modal-body form-stack">${bodyHTML}</form>
        <div class="modal-foot">
          <button class="btn btn-sm" data-modal-close>Cancel</button>
          <button class="btn btn-primary btn-sm" type="submit" form="${esc(formId)}" data-modal-submit>${esc(submitText)}</button>
        </div>
      `,
      sizeClass
    );
    const form = card.querySelector(`#${formId}`);
    const submitBtn = card.querySelector('[data-modal-submit]');
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      withBusyButton(submitBtn, busyText, () => onSubmit(form, new FormData(form)), errPrefix);
    });
    return { card, form, submitBtn };
  }

  function openConfirmModal({ title, message, confirmText = 'Confirm', danger = false, onConfirm }) {
    const card = showModal(
      `
        <div class="modal-head">
          <h2>${esc(title)}</h2>
          <button class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <div class="modal-body"><p style="margin:0;color:var(--text-secondary)">${esc(message)}</p></div>
        <div class="modal-foot">
          <button class="btn btn-sm" data-modal-close>Cancel</button>
          <button class="btn ${danger ? 'btn-danger' : 'btn-primary'} btn-sm" id="confirm-ok-btn">${esc(confirmText)}</button>
        </div>
      `,
      'modal-sm'
    );
    const okBtn = card.querySelector('#confirm-ok-btn');
    okBtn.addEventListener('click', () => withBusyButton(okBtn, 'Working...', async () => {
      await onConfirm();
      closeModal();
    }));
  }

  // ---- + New Instance Modal ----
  function openNewVMModal(prefill = {}) {
    const presets = state.presets.length ? state.presets : DEFAULT_PRESETS;
    const baseImages = state.images.filter((i) => i.kind !== 'iso');
    const isos = state.images.filter((i) => i.kind === 'iso');

    let selectedMode = 'tiny';
    let selectedPreset = presets.find((p) => p.name === 'small') ? 'small' : presets[0].name;
    const defaultIso = prefill.iso || '';
    const defaultImg = Object.prototype.hasOwnProperty.call(prefill, 'image')
      ? prefill.image
      : (defaultIso ? '' : (baseImages[0] ? baseImages[0].name : ''));
    const keyFp = state.sshKey?.fingerprint ? state.sshKey.fingerprint.slice(0, 22) + '…' : 'Ed25519';
    const authKeyCount = (state.sshKey && Array.isArray(state.sshKey.authorized_keys)) ? state.sshKey.authorized_keys.length : 0;
    const sshBadgeText = authKeyCount > 0 ? `Managed Key + ${authKeyCount} Authorized` : 'Managed Key';
    const tsCfg = state.tailscale || { configured: false, oauth_configured: false, tailscale_ssh: true };
    const tsReady = Boolean(tsCfg.oauth_configured || tsCfg.configured);
    const tsAutoChecked = tsReady;
    const tsDefaultSSH = tsCfg.tailscale_ssh !== false;
    const hostHasGPU = state.host ? state.host.gpu_accel_available !== false : true;

    let startNowEl, sharesList, pfList;
    const { card, submitBtn } = showFormModal({
      title: 'New Omarchy Instance',
      formId: 'new-vm-form',
      submitText: 'Create & Launch',
      busyText: 'Provisioning...',
      errPrefix: 'Create failed',
      bodyHTML: `
        <div class="field">
          <label for="nv-name">Instance Name</label>
          <input class="input mono" id="nv-name" name="name" required pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" placeholder="e.g. omarchy-dev, worker-1" autocomplete="off">
        </div>

        <div class="field">
          <label>Omarchy Mode</label>
          <div class="mode-picker" id="nv-mode-picker">
            <button type="button" class="mode-option tiny selected" data-mode="tiny">
              <span class="mode-option-head"><span>Omarchy Tiny</span><span class="badge badge-tiny">DEFAULT</span></span>
              <span class="mode-option-desc">~350 MB idle · SSH, Terminal &amp; Gliff ready</span>
            </button>
            <button type="button" class="mode-option full" data-mode="full">
              <span class="mode-option-head"><span>Full Omarchy</span><span class="badge badge-full">DESKTOP</span></span>
              <span class="mode-option-desc">Complete Hyprland desktop environment</span>
            </button>
          </div>
        </div>

        <div class="field">
          <label>Resource Preset</label>
          <div class="preset-grid" id="nv-preset-grid">
            ${presets
              .map(
                (p) => `
                  <button type="button" class="preset-card ${p.name === selectedPreset ? 'selected' : ''}" data-preset="${esc(p.name)}">
                    <span class="preset-name">${esc(p.name)}</span>
                    <span class="preset-specs">${p.vcpus}C · ${formatMemoryMB(p.memory_mb)} · ${p.disk_gb}G</span>
                  </button>
                `
              )
              .join('')}
          </div>
        </div>

        <div class="form-grid-2">
          <div class="field">
            <label for="nv-image">Base Image (qcow2)</label>
            <select class="select mono" id="nv-image" name="image">
              <option value="" ${defaultImg === '' ? 'selected' : ''}>Blank Disk (ISO install)</option>
              ${baseImages
                .map((i) => `<option value="${esc(i.name)}" ${i.name === defaultImg ? 'selected' : ''}>${esc(i.name)}${i.tiny_ready ? ' [Tiny]' : ''}${i.kernel_path ? ' ⚡ Fast Boot' : ''}</option>`)
                .join('')}
            </select>
          </div>
          <div class="field">
            <label for="nv-iso">Installer ISO (optional)</label>
            <select class="select mono" id="nv-iso" name="iso">
              <option value="">None</option>
              ${isos
                .map((i) => `<option value="${esc(i.name)}" ${i.name === defaultIso ? 'selected' : ''}>${esc(i.name)}</option>`)
                .join('')}
            </select>
          </div>
        </div>

        <div class="account-box">
          <div class="account-box-head">
            <span>Instant Account Setup</span>
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
              <span class="badge badge-green" title="Omamox automatically injects its managed Ed25519 key (${esc(keyFp)}) plus ${authKeyCount} saved authorized key${authKeyCount === 1 ? '' : 's'}">${esc(sshBadgeText)}</span>
              <button type="button" class="link-btn" id="nv-manage-keys-btn" title="Manage persistent SSH public keys injected into all new VMs">${authKeyCount > 0 ? 'Manage keys' : '+ Add SSH keys'}</button>
            </div>
          </div>
          <div class="form-grid-2">
            <div class="field">
              <label for="nv-user">Username</label>
              <input class="input mono" id="nv-user" name="username" value="omarchy" required>
            </div>
            <div class="field">
              <label for="nv-pass">Password (optional)</label>
              <div class="input-row">
                <input class="input mono" id="nv-pass" name="password" type="password" placeholder="Optional password" autocomplete="new-password">
                <button type="button" class="btn btn-xs" id="nv-pass-eye" title="Show/Hide password">Show</button>
                <button type="button" class="btn btn-xs" id="nv-pass-gen" title="Generate password">Gen</button>
              </div>
            </div>
          </div>
          ${toggleRow({ id: 'nv-pwless', name: 'passwordless_login', title: 'Passwordless Auto-Login', desc: 'Automatically log into console & Hyprland session on boot', checked: true })}
        </div>

        <div class="account-box">
          <div class="account-box-head">
            <span>Tailnet (Tailscale)</span>
            <span class="badge ${tsCfg.oauth_configured ? 'badge-green' : (tsCfg.configured ? 'badge-tailnet' : 'badge-muted')}">
              ${tsCfg.oauth_configured
                ? `OAuth Active${tsCfg.oauth_client_id_hint ? ` · ${esc(tsCfg.oauth_client_id_hint)}` : ''}`
                : tsCfg.configured
                  ? `Key Saved · ${esc(tsCfg.key_hint || 'configured')}`
                  : 'No Saved Credentials'}
            </span>
          </div>
          ${toggleRow({
            id: 'nv-tailscale',
            name: 'tailscale',
            title: 'Auto-join Tailnet',
            desc: tsCfg.oauth_configured
              ? `Mint ephemeral key via OAuth into ${tsCfg.host_tailnet || 'your Tailnet'}${tsCfg.hostname_prefix ? ` (${tsCfg.hostname_prefix}-<vm>)` : ''}`
              : tsCfg.configured
                ? `Enroll into ${tsCfg.host_tailnet || 'your Tailnet'} on first boot using saved auth key`
                : 'Enroll on first boot (provide a per-VM auth key below or configure OAuth/key in Tailnet)',
            checked: tsAutoChecked
          })}
          <div class="tailnet-subfields ${tsAutoChecked ? '' : 'hidden'}" id="nv-ts-subfields">
            <div class="form-grid-2">
              <div class="field">
                <label for="nv-ts-key">Per-VM Auth Key ${tsReady ? '(optional override)' : '(required)'}</label>
                <input class="input mono" id="nv-ts-key" name="tailscale_auth_key" type="password" autocomplete="off"
                  placeholder="${tsCfg.oauth_configured ? 'Uses OAuth ephemeral key' : (tsCfg.configured ? 'Uses saved default key' : 'tskey-auth-...')}">
              </div>
              <div class="field">
                <label for="nv-ts-tags">Tailscale Tags (optional)</label>
                <input class="input mono" id="nv-ts-tags" name="tailscale_tags" value="${esc(tsCfg.default_tags || '')}" placeholder="tag:omarchy">
              </div>
            </div>
            ${toggleRow({
              id: 'nv-ts-ssh',
              name: 'tailscale_ssh',
              title: 'Tailscale SSH (--ssh)',
              desc: 'Enable Tailscale SSH & remote Gliff over Tailnet',
              checked: tsDefaultSSH
            })}
          </div>
        </div>

        <div class="form-stack" style="gap:8px">
          ${toggleRow({ id: 'nv-start-now', name: 'start_now', title: 'Start Immediately', desc: 'Boot the instance as soon as provisioning completes', checked: true })}
          ${toggleRow({ id: 'nv-ephemeral', name: 'ephemeral', title: 'Disposable Scratch VM', desc: 'Auto-deletes overlay disk and metadata when stopped', checked: false })}
          ${toggleRow({
            id: 'nv-gpu-accel',
            name: 'gpu_accel',
            title: '3D GPU Acceleration (virtio-gpu-gl)',
            desc: hostHasGPU
              ? 'Enable OpenGL/VirGL 3D acceleration via egl-headless (compatible with VNC & Gliff)'
              : 'Host QEMU lacks virtio-gpu-gl / egl-headless support — enabling may prevent boot',
            checked: false
          })}
        </div>

        <div class="accordion">
          <button type="button" class="accordion-trigger" id="nv-adv-toggle">
            <span>Advanced Settings (Custom Resources, Shares, Port Forwards, Auto-Start)</span>
            <span id="nv-adv-arrow">▸</span>
          </button>
          <div class="accordion-body hidden" id="nv-adv-body">
            <div class="form-grid-3">
              <div class="field"><label>vCPUs Override</label><input class="input mono" type="number" id="nv-vcpus" name="vcpus" min="1" max="64" placeholder="From preset"></div>
              <div class="field"><label>Memory (MB)</label><input class="input mono" type="number" id="nv-mem" name="memory_mb" min="512" step="256" placeholder="From preset"></div>
              <div class="field"><label>Disk (GB)</label><input class="input mono" type="number" id="nv-disk" name="disk_gb" min="4" placeholder="From preset"></div>
            </div>
            <div class="field">
              <label for="nv-extra-ssh">Extra SSH Public Key(s) (optional — one-off for this VM only)</label>
              <textarea class="textarea mono" id="nv-extra-ssh" name="ssh_public_key" rows="2" placeholder="Paste one or more ssh-ed25519 / ssh-rsa public keys for this VM only..."></textarea>
            </div>
            <div class="field">
              <div style="display:flex;justify-content:space-between;align-items:center">
                <label>Host Shares (9p virtfs)</label>
                <button type="button" class="btn btn-xs" id="nv-add-share">+ Add Share</button>
              </div>
              <div id="nv-shares-list" class="form-stack" style="gap:6px"></div>
            </div>
            <div class="field">
              <div style="display:flex;justify-content:space-between;align-items:center">
                <label>Port Forwards</label>
                <button type="button" class="btn btn-xs" id="nv-add-pf">+ Add Forward</button>
              </div>
              <div id="nv-pf-list" class="form-stack" style="gap:6px"></div>
            </div>
            ${toggleRow({ name: 'auto_start', title: 'Auto-Start with Daemon', desc: 'Automatically boot this instance when Omamox starts' })}
            <div class="field"><label>Notes</label><input class="input" name="notes" placeholder="Optional description or purpose"></div>
          </div>
        </div>
      `,
      onSubmit: async (form, fd) => {
        const name = String(fd.get('name') || '').trim();
        if (!name) return;

        const shares = [];
        sharesList.querySelectorAll('.inline-row-item').forEach((r) => {
          const tag = r.querySelector('[data-sh-tag]').value.trim();
          const hostPath = r.querySelector('[data-sh-path]').value.trim();
          if (tag && hostPath) shares.push({ tag, host_path: hostPath, read_only: r.querySelector('[data-sh-ro]').checked });
        });

        const portForwards = [];
        pfList.querySelectorAll('.inline-row-item').forEach((r) => {
          const hp = parseInt(r.querySelector('[data-pf-host]').value, 10);
          const gp = parseInt(r.querySelector('[data-pf-guest]').value, 10);
          if (hp > 0 && gp > 0) {
            portForwards.push({ protocol: r.querySelector('[data-pf-proto]').value || 'tcp', host_ip: '127.0.0.1', host_port: hp, guest_port: gp });
          }
        });

        const tsChecked = card.querySelector('#nv-tailscale').checked;
        const payload = {
          name,
          mode: selectedMode,
          tiny_mode: selectedMode === 'tiny',
          preset: selectedPreset,
          image: fd.get('image') || '',
          iso: fd.get('iso') || '',
          username: String(fd.get('username') || 'omarchy').trim() || 'omarchy',
          password: String(fd.get('password') || ''),
          passwordless_login: card.querySelector('#nv-pwless').checked,
          tailscale: tsChecked,
          tailscale_ssh: card.querySelector('#nv-ts-ssh').checked,
          tailscale_tags: tsChecked ? String(fd.get('tailscale_tags') || '').trim() : '',
          tailscale_auth_key: tsChecked ? String(fd.get('tailscale_auth_key') || '').trim() : '',
          start_now: startNowEl.checked,
          ephemeral: Boolean(card.querySelector('#nv-ephemeral')?.checked),
          gpu_accel: Boolean(card.querySelector('#nv-gpu-accel')?.checked),
          auto_start: form.elements.auto_start.checked,
          ssh_public_key: String(fd.get('ssh_public_key') || '').trim(),
          notes: String(fd.get('notes') || '').trim(),
          shares,
          port_forwards: portForwards
        };
        for (const [k, field] of [['vcpus', 'vcpus'], ['memory_mb', 'memory_mb'], ['disk_gb', 'disk_gb']]) {
          const n = parseInt(fd.get(field), 10);
          if (n > 0) payload[k] = n;
        }

        const t0 = performance.now();
        const created = await api('POST', '/api/v1/vms', payload);
        const ms = Math.max(1, Math.round(performance.now() - t0));
        closeModal();
        upsertVM(created);
        const started = created.state === 'running' || created.state === 'starting';
        if (created.claimed_from_pool) {
          toast(`⚡ Claimed ${created.name} from warm pool in ${ms}ms`, 'success');
        } else {
          toast(`${started ? 'Launched' : 'Created'} ${created.name} in ${ms}ms`, 'success');
        }
        navigate('vm', created.name, started ? 'terminal' : 'config');
        refreshVMs(false);
      }
    });

    card.querySelector('#nv-name').focus();

    card.querySelector('#nv-manage-keys-btn')?.addEventListener('click', () => {
      closeModal();
      navigate('ssh-key');
    });

    card.querySelectorAll('#nv-mode-picker [data-mode]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedMode = btn.dataset.mode;
        card.querySelectorAll('#nv-mode-picker [data-mode]').forEach((b) => b.classList.toggle('selected', b === btn));
        if (selectedMode === 'full' && selectedPreset === 'nano' && presets.some((p) => p.name === 'medium')) {
          selectedPreset = 'medium';
          card.querySelectorAll('#nv-preset-grid [data-preset]').forEach((b) =>
            b.classList.toggle('selected', b.dataset.preset === selectedPreset)
          );
        }
      });
    });

    card.querySelectorAll('#nv-preset-grid [data-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedPreset = btn.dataset.preset;
        card.querySelectorAll('#nv-preset-grid [data-preset]').forEach((b) => b.classList.toggle('selected', b === btn));
      });
    });

    const passInput = card.querySelector('#nv-pass');
    bindPasswordToggle(passInput, card.querySelector('#nv-pass-eye'));
    card.querySelector('#nv-pass-gen').addEventListener('click', () => {
      const chars = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
      const arr = new Uint8Array(14);
      crypto.getRandomValues(arr);
      passInput.value = Array.from(arr, (b) => chars[b % chars.length]).join('');
      passInput.type = 'text';
      card.querySelector('#nv-pass-eye').textContent = 'Hide';
    });

    startNowEl = card.querySelector('#nv-start-now');
    submitBtn._idleLabel = () => (startNowEl.checked ? 'Create & Launch' : 'Create Instance');
    startNowEl.addEventListener('change', () => { submitBtn.textContent = submitBtn._idleLabel(); });

    const tsToggleEl = card.querySelector('#nv-tailscale');
    const tsSubEl = card.querySelector('#nv-ts-subfields');
    if (tsToggleEl && tsSubEl) {
      tsToggleEl.addEventListener('change', () => {
        tsSubEl.classList.toggle('hidden', !tsToggleEl.checked);
      });
    }

    card.querySelector('#nv-adv-toggle').addEventListener('click', () => {
      const hidden = card.querySelector('#nv-adv-body').classList.toggle('hidden');
      card.querySelector('#nv-adv-arrow').textContent = hidden ? '▸' : '▾';
    });

    const addDynamicRow = (list, html) => {
      const row = document.createElement('div');
      row.className = 'inline-row-item';
      row.innerHTML = html + '<button type="button" class="btn btn-ghost btn-xs">✕</button>';
      row.querySelector('button').addEventListener('click', () => row.remove());
      list.appendChild(row);
    };
    sharesList = card.querySelector('#nv-shares-list');
    card.querySelector('#nv-add-share').addEventListener('click', () => addDynamicRow(
      sharesList,
      '<input class="input mono" placeholder="tag (e.g. code)" data-sh-tag><input class="input mono" placeholder="/home/user/Work" data-sh-path><label style="font-size:12px;white-space:nowrap"><input type="checkbox" data-sh-ro> RO</label>'
    ));
    pfList = card.querySelector('#nv-pf-list');
    card.querySelector('#nv-add-pf').addEventListener('click', () => addDynamicRow(
      pfList,
      '<input class="input mono" type="number" placeholder="Host port (8080)" data-pf-host><input class="input mono" type="number" placeholder="Guest port (80)" data-pf-guest><select class="select mono" data-pf-proto><option value="tcp">tcp</option><option value="udp">udp</option></select>'
    ));
  }

  // ---- Import Image Modal ----
  function openImportImageModal() {
    showFormModal({
      title: 'Import Base Image or ISO',
      formId: 'import-img-form',
      submitText: 'Import Image',
      busyText: 'Importing...',
      errPrefix: 'Import failed',
      bodyHTML: `
        <div class="form-grid-2">
          <div class="field"><label>Image Name</label><input class="input mono" name="name" required placeholder="omarchy-tiny-base"></div>
          <div class="field">
            <label>Kind</label>
            <select class="select" name="kind">
              <option value="base">Base Disk Template (qcow2/raw)</option>
              <option value="iso">Installer ISO</option>
            </select>
          </div>
        </div>
        <div class="field"><label>Local File Path on Host</label><input class="input mono" name="source_path" required placeholder="/home/user/Downloads/omarchy.qcow2"></div>
        <div class="field"><label>Description (optional)</label><input class="input" name="description" placeholder="Golden Omarchy image with guest agent"></div>
        ${toggleRow({ name: 'tiny_ready', title: 'Omarchy Tiny Ready', desc: 'Mark as prepped with Omarchy Tiny seed support', checked: true })}
        ${toggleRow({ name: 'copy', title: 'Copy into Omamox Storage Pool', desc: "Recommended so moving the source file won't break VMs", checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const res = await api('POST', '/api/v1/images/import', {
          name: String(fd.get('name') || '').trim(),
          source_path: String(fd.get('source_path') || '').trim(),
          kind: fd.get('kind') || 'base',
          description: String(fd.get('description') || '').trim(),
          tiny_ready: form.elements.tiny_ready.checked,
          copy: form.elements.copy.checked
        });
        closeModal();
        toast(`Imported image "${res.name}"`, 'success');
        await refreshImages();
      }
    });
  }

  // ---- Prep Script Modal ----
  async function openPrepScriptModal() {
    let script = 'Loading...';
    try {
      const res = await api('GET', '/api/v1/images/prep-script');
      script = (res && res.script) || '';
    } catch (err) {
      script = `# Error loading prep script: ${err.message}`;
    }

    const card = showModal(
      `
        <div class="modal-head">
          <h2>Golden Image Prep Script</h2>
          <button class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <div class="modal-body form-stack">
          <p style="margin:0;color:var(--text-secondary);font-size:13px">
            Run this inside a freshly installed Omarchy VM before shutting it down and clicking <strong>Seal as Base Image</strong>.
          </p>
          <pre class="code-block" style="max-height:55vh">${esc(script)}</pre>
        </div>
        <div class="modal-foot">
          <button class="btn btn-sm" data-modal-close>Close</button>
          <button class="btn btn-primary btn-sm" id="prep-copy-btn">Copy Script</button>
        </div>
      `,
      'modal-lg'
    );
    card.querySelector('#prep-copy-btn').addEventListener('click', () => copyToClipboard(script, 'Prep script copied'));
  }

  // ---- Clone VM Modal (Full or Snapshot Branch) ----
  function openCloneModal(srcName, snapshotName = '') {
    const isSnap = Boolean(snapshotName);
    const defaultTarget = isSnap
      ? `${srcName}-${snapshotName.replace(/[^a-zA-Z0-9._-]/g, '-').slice(0, 20)}`
      : `${srcName}-clone`;

    showFormModal({
      title: isSnap ? `Branch "${srcName}" @ ${snapshotName}` : `Clone "${srcName}"`,
      formId: 'clone-vm-form',
      submitText: isSnap ? 'Create Branch VM' : 'Clone',
      busyText: 'Cloning...',
      errPrefix: 'Clone failed',
      sizeClass: 'modal-sm',
      bodyHTML: `
        ${isSnap ? `<div class="hint-text">Creates a fresh independent VM branched from snapshot <code class="mono" style="color:var(--cyan)">${esc(snapshotName)}</code> with its own machine-id, MAC, and SSH config.</div>` : ''}
        <div class="field"><label>New Instance Name</label><input class="input mono" name="target_name" required pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" value="${esc(defaultTarget)}"></div>
        ${toggleRow({ name: 'start_now', title: 'Start Cloned Instance', desc: 'Boot immediately after cloning', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const payload = {
          target_name: String(fd.get('target_name') || '').trim(),
          start_now: form.elements.start_now.checked
        };
        if (isSnap) payload.snapshot = snapshotName;
        const res = await api('POST', `/api/v1/vms/${encodeURIComponent(srcName)}/clone`, payload);
        closeModal();
        toast(isSnap ? `Branched "${res.name}" from @${snapshotName}` : `Cloned to "${res.name}"`, 'success');
        await refreshVMs(false);
        navigate('vm', res.name, res.state === 'running' ? 'terminal' : 'config');
      }
    });
  }

  // ---- Import VM Modal (.tar.gz archive) ----
  function openImportVMModal() {
    showFormModal({
      title: 'Import Portable VM Archive',
      formId: 'import-vm-form',
      submitText: 'Import VM',
      busyText: 'Importing...',
      errPrefix: 'Import VM failed',
      sizeClass: 'modal-sm',
      bodyHTML: `
        <div class="field">
          <label for="imp-vm-path">Archive Path on Host (.tar.gz)</label>
          <input class="input mono" id="imp-vm-path" name="archive_path" required placeholder="/home/user/dev.omamox.tar.gz">
        </div>
        <div class="field">
          <label for="imp-vm-name">Instance Name (optional)</label>
          <input class="input mono" id="imp-vm-name" name="name" pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" placeholder="Keep original name from archive">
          <span class="hint-text">Imports disk, UEFI vars, and config with a fresh machine-id and MAC address.</span>
        </div>
      `,
      onSubmit: async (_form, fd) => {
        const res = await api('POST', '/api/v1/vms/import', {
          archive_path: String(fd.get('archive_path') || '').trim(),
          name: String(fd.get('name') || '').trim()
        });
        closeModal();
        upsertVM(res);
        toast(`Imported instance "${res.name}"`, 'success');
        await refreshVMs(false);
        navigate('vm', res.name, 'config');
      }
    });
  }

  // ---- Seal VM Modal ----
  function openSealModal(vmName) {
    showFormModal({
      title: `Seal "${vmName}" as Base Image`,
      formId: 'seal-vm-form',
      submitText: 'Seal Image',
      busyText: 'Sealing...',
      errPrefix: 'Seal failed',
      sizeClass: 'modal-sm',
      bodyHTML: `
        <div class="field"><label>Base Image Name</label><input class="input mono" name="image_name" required value="${esc(vmName)}-base"></div>
        <div class="field"><label>Description</label><input class="input" name="description" placeholder="Sealed from ${esc(vmName)}"></div>
        ${toggleRow({ name: 'tiny_ready', title: 'Omarchy Tiny Ready', desc: 'Supports instant Tiny/Full provisioning via seed ISO', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const img = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/seal`, {
          image_name: String(fd.get('image_name') || '').trim(),
          description: String(fd.get('description') || '').trim(),
          tiny_ready: form.elements.tiny_ready.checked
        });
        closeModal();
        toast(`Sealed base image "${img.name}"`, 'success');
        await refreshImages();
      }
    });
  }

  // ---- Warm Standby Pool Modal ----
  function renderPoolLiveHTML(p) {
    const ready = (p && p.ready) || 0;
    const warming = (p && p.warming) || 0;
    const target = (p && p.target) || 0;
    const standbys = (p && Array.isArray(p.standbys)) ? p.standbys : [];

    return `
      <div class="pool-summary-row">
        <span>Live Pool Status</span>
        <div class="pool-badges">
          <span class="badge ${ready > 0 ? 'badge-green' : 'badge-muted'}">${ready} Ready</span>
          <span class="badge ${warming > 0 ? 'badge-cyan' : 'badge-muted'}">${warming} Warming</span>
          <span class="badge badge-muted">Target ${target}</span>
        </div>
      </div>
      ${p && p.last_error ? `<div class="vm-error-banner">${esc(p.last_error)}</div>` : ''}
      ${standbys.length > 0 ? `
        <div class="pool-standby-list">
          ${standbys.map((sb) => `
            <div class="pool-standby-item">
              <span>
                <span class="status-dot ${sb.ready ? 'running' : 'starting'}" style="margin-right:6px"></span>
                ${esc(sb.name)}
              </span>
              <span style="color:var(--text-secondary)">${esc(sb.mode)} · ${esc(sb.preset)} · ${esc(sb.image)}</span>
              <span class="badge ${sb.ready ? 'badge-green' : 'badge-cyan'}">${sb.ready ? 'READY' : 'WARMING'}</span>
            </div>
          `).join('')}
        </div>
      ` : `<div style="font-size:12px;color:var(--text-muted)">${target > 0 ? 'Waiting for standby instances to warm...' : 'No standby instances running.'}</div>`}
    `;
  }

  function patchPoolModalLive() {
    const box = document.getElementById('pool-modal-live');
    if (box && state.pool) {
      box.innerHTML = renderPoolLiveHTML(state.pool);
    }
  }

  async function openPoolModal() {
    const p = (await refreshPool()) || state.pool || { target: 0, ready: 0, warming: 0, image: 'base', mode: 'tiny', preset: 'small', standbys: [] };
    const presets = state.presets.length ? state.presets : DEFAULT_PRESETS;
    const baseImages = state.images.filter((i) => i.kind !== 'iso');
    const currentImg = p.image || (baseImages[0] ? baseImages[0].name : 'base');
    const imageOptions = baseImages.some((i) => i.name === currentImg)
      ? baseImages
      : [...baseImages, ...(currentImg ? [{ name: currentImg, missing: true }] : [])];

    let selectedTarget = typeof p.target === 'number' ? p.target : 0;
    let selectedMode = p.mode === 'full' ? 'full' : 'tiny';
    let selectedPreset = presets.some((x) => x.name === p.preset) ? p.preset : 'small';

    const card = showModal(
      `
        <div class="modal-head">
          <h2>⚡ Warm Standby Pool</h2>
          <button class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <form id="pool-config-form" class="modal-body form-stack">
          <p style="margin:0;color:var(--text-secondary);font-size:13px">
            Keep pre-booted, QGA-ready VMs paused in the background so <strong>⚡ Quick Tiny</strong> and <code class="mono">omamox new</code> claim a live instance in sub-second time.
          </p>

          <div class="account-box" id="pool-modal-live">
            ${renderPoolLiveHTML(p)}
          </div>

          <div class="field">
            <label>Target Warm Instances (0–5)</label>
            <div class="pool-target-grid" id="pool-target-grid">
              ${[0, 1, 2, 3, 4, 5].map((n) => `
                <button type="button" class="pool-target-btn ${n === selectedTarget ? 'selected' : ''}" data-pool-target="${n}">${n === 0 ? 'Off' : n}</button>
              `).join('')}
            </div>
          </div>

          <div class="field">
            <label for="pool-image">Base Image</label>
            <select class="select mono" id="pool-image" name="image">
              ${imageOptions.length === 0
                ? '<option value="base">base (import a base image first)</option>'
                : imageOptions.map((img) => `<option value="${esc(img.name)}" ${img.name === currentImg ? 'selected' : ''}>${esc(img.name)}${img.missing ? ' (not imported yet)' : (img.tiny_ready ? ' [Tiny]' : '')}</option>`).join('')}
            </select>
          </div>

          <div class="field">
            <label>Mode</label>
            <div class="mode-picker" id="pool-mode-picker">
              <button type="button" class="mode-option tiny ${selectedMode === 'tiny' ? 'selected' : ''}" data-pool-mode="tiny">
                <span class="mode-option-head"><span>Omarchy Tiny</span><span class="badge badge-tiny">TINY</span></span>
                <span class="mode-option-desc">Minimal footprint · fastest warm refill</span>
              </button>
              <button type="button" class="mode-option full ${selectedMode === 'full' ? 'selected' : ''}" data-pool-mode="full">
                <span class="mode-option-head"><span>Full Omarchy</span><span class="badge badge-full">FULL</span></span>
                <span class="mode-option-desc">Complete Hyprland desktop standby</span>
              </button>
            </div>
          </div>

          <div class="field">
            <label>Preset</label>
            <div class="preset-grid" id="pool-preset-grid">
              ${presets.map((pr) => `
                <button type="button" class="preset-card ${pr.name === selectedPreset ? 'selected' : ''}" data-pool-preset="${esc(pr.name)}">
                  <span class="preset-name">${esc(pr.name)}</span>
                  <span class="preset-specs">${pr.vcpus}C · ${formatMemoryMB(pr.memory_mb)} · ${pr.disk_gb}G</span>
                </button>
              `).join('')}
            </div>
          </div>
        </form>
        <div class="modal-foot" style="justify-content:space-between">
          <button class="btn btn-danger btn-sm" type="button" id="pool-drain-btn">Drain Pool</button>
          <div style="display:flex;gap:8px">
            <button class="btn btn-sm" type="button" data-modal-close>Cancel</button>
            <button class="btn btn-primary btn-sm" type="submit" form="pool-config-form" id="pool-save-btn">Save</button>
          </div>
        </div>
      `
    );

    card.querySelectorAll('[data-pool-target]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedTarget = parseInt(btn.dataset.poolTarget, 10) || 0;
        card.querySelectorAll('[data-pool-target]').forEach((b) => b.classList.toggle('selected', b === btn));
      });
    });

    card.querySelectorAll('[data-pool-mode]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedMode = btn.dataset.poolMode;
        card.querySelectorAll('[data-pool-mode]').forEach((b) => b.classList.toggle('selected', b === btn));
      });
    });

    card.querySelectorAll('[data-pool-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedPreset = btn.dataset.poolPreset;
        card.querySelectorAll('[data-pool-preset]').forEach((b) => b.classList.toggle('selected', b === btn));
      });
    });

    const form = card.querySelector('#pool-config-form');
    const saveBtn = card.querySelector('#pool-save-btn');
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      withBusyButton(saveBtn, 'Saving...', async () => {
        const imgVal = String(card.querySelector('#pool-image').value || '').trim();
        const payload = {
          target: selectedTarget,
          mode: selectedMode,
          preset: selectedPreset
        };
        if (imgVal && baseImages.some((i) => i.name === imgVal)) {
          payload.image = imgVal;
        }
        const updated = await api('PUT', '/api/v1/pool', payload);
        state.pool = updated;
        patchPoolPill();
        closeModal();
        toast(
          updated.target > 0
            ? `Standby pool set to ${updated.target} (${updated.mode}, ${updated.preset})`
            : 'Standby pool disabled',
          'success'
        );
      }, 'Pool update failed');
    });

    const drainBtn = card.querySelector('#pool-drain-btn');
    drainBtn.addEventListener('click', () => {
      withBusyButton(drainBtn, 'Draining...', async () => {
        const updated = await api('POST', '/api/v1/pool/drain');
        state.pool = updated;
        patchPoolPill();
        closeModal();
        toast('Standby pool drained', 'success');
      }, 'Drain failed');
    });
  }

  // ---- Global Event Delegation & Keyboard Shortcuts ----
  const ACTION_HANDLERS = {
    'new-vm': () => openNewVMModal(),
    'quick-tiny': (el) => quickLaunchTiny(el),
    'open-pool': () => openPoolModal(),
    'import-vm': () => openImportVMModal(),
    'import-image': openImportImageModal,
    'pull-omarchy-iso': (el) => startOmarchyISOPull(el),
    'pull-image-url': () => openPullImageModal(),
    'prep-script': openPrepScriptModal,
    'rerun-doctor': refreshDoctor,
    'refresh-tailscale': refreshTailscale
  };

  document.addEventListener('click', (e) => {
    if (state.dropdownOpen && !e.target.closest('.dropdown-menu') && !e.target.closest('[data-gliff-menu]')) {
      closeDropdown();
    }

    if (e.target.closest('#mobile-menu-btn')) {
      e.stopPropagation();
      return toggleSidebar();
    }
    if (e.target.closest('#sidebar-backdrop, #sidebar-close-btn')) {
      return setSidebarOpen(false);
    }

    const navBtn = e.target.closest('.nav-item[data-view]');
    if (navBtn) return navigate(navBtn.dataset.view);

    if (e.target.closest('#brand-home-btn, #btn-back-instances')) return navigate('instances');

    const actionEl = e.target.closest('[data-action]');
    if (actionEl && Object.prototype.hasOwnProperty.call(ACTION_HANDLERS, actionEl.dataset.action)) {
      return ACTION_HANDLERS[actionEl.dataset.action](actionEl);
    }

    if (e.target.closest('#btn-new-instance, #sidebar-new-vm-btn')) {
      setSidebarOpen(false);
      return openNewVMModal();
    }

    if (e.target.closest('#btn-copy-alias') && state.selectedVM) {
      return copyToClipboard(`omamox-${state.selectedVM}`, 'SSH alias copied');
    }

    if (e.target.closest('#btn-copy-tailnet') && state.selectedVM) {
      const vm = getVM(state.selectedVM);
      const target = vmTailscaleTarget(vm);
      if (target) return copyToClipboard(target, 'Tailnet address copied');
    }

    const gliffLaunch = e.target.closest('[data-gliff-launch]');
    if (gliffLaunch) {
      e.stopPropagation();
      return launchGliff(gliffLaunch.dataset.gliffLaunch, false);
    }

    const gliffMenu = e.target.closest('[data-gliff-menu]');
    if (gliffMenu) {
      e.stopPropagation();
      return openGliffDropdown(gliffMenu, gliffMenu.dataset.gliffMenu);
    }

    const openVM = e.target.closest('[data-open-vm]');
    if (openVM) return navigate('vm', openVM.dataset.openVm, openVM.dataset.openTab || null);

    const vmAct = e.target.closest('[data-vm-act]');
    if (vmAct) {
      e.stopPropagation();
      const { vmAct: act, vm: vmName } = vmAct.dataset;
      if (act === 'force-stop') {
        openConfirmModal({
          title: `Force power off "${vmName}"?`,
          message: 'This immediately terminates QEMU like pulling the power cord. Unsaved guest data may be lost.',
          confirmText: 'Force Stop',
          danger: true,
          onConfirm: () => vmPowerAction(vmName, 'stop', '?force=true')
        });
      } else {
        vmPowerAction(vmName, act);
      }
      return;
    }

    if (e.target.id === 'modal-root') closeModal();
  });

  document.addEventListener('keydown', (e) => {
    if (state.auth.locked) return;
    const modalOpen = !document.getElementById('modal-root')?.classList.contains('hidden');

    if (e.key === 'Escape') {
      if (document.getElementById('app')?.classList.contains('sidebar-open')) {
        setSidebarOpen(false);
        return;
      }
      if (state.dropdownOpen) {
        closeDropdown();
        return;
      }
      if (modalOpen) {
        closeModal();
        return;
      }
      if (state.view === 'vm' && state.selectedVM && state.vmTab === 'terminal') {
        const store = getTermStore(state.selectedVM);
        if (store.zenMode) {
          toggleTermZen(state.selectedVM, false);
          return;
        }
      }
    }

    if (modalOpen) return;

    const tag = (document.activeElement?.tagName || '').toLowerCase();
    const inEditable = tag === 'input' || tag === 'textarea' || tag === 'select' || document.activeElement?.isContentEditable;
    const inVNC = document.activeElement?.id === 'vnc-canvas';
    if (inEditable || inVNC) return;

    if (e.key === 'n' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      openNewVMModal();
    } else if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      if (state.view === 'instances') {
        const search = document.getElementById('vm-filter-input');
        if (search) {
          e.preventDefault();
          search.focus();
        }
      }
    }
  });

  window.addEventListener('hashchange', () => {
    teardownVNC();
    applyInitialRoute();
    if (state.auth.locked) return;
    renderSidebar();
    renderTopbar();
    renderWorkspace();
    loadViewData();
  });

  // ---- Boot ----
  async function init() {
    initThemeUI();
    setupDynamicViewport();
    bindAuthUI();

    const hashUnlockToken = extractHashUnlockToken();
    if (hashUnlockToken) {
      history.replaceState(null, '', location.pathname + location.search + '#');
      applyInitialRoute();
      try {
        await api('POST', '/api/v1/auth/login', { token: hashUnlockToken }, { skipAuthLock: true });
        state.auth.required = true;
        state.auth.authenticated = true;
        state.auth.locked = false;
        try {
          const st = await api('GET', '/api/v1/auth/status', undefined, { skipAuthLock: true });
          if (st && typeof st.auth_required === 'boolean') state.auth.required = st.auth_required;
        } catch (_) {}
        syncLockButton();
        hideAuthOverlay();
        startApp();
        return;
      } catch (err) {
        state.auth.required = true;
        state.auth.authenticated = false;
        syncLockButton();
        showAuthOverlay(
          err && err.status === 401
            ? 'Unlock link token is invalid or expired. Enter the host API token.'
            : (err && err.message) || 'Auto-unlock failed.'
        );
        return;
      }
    }

    applyInitialRoute();

    try {
      const status = await api('GET', '/api/v1/auth/status', undefined, { skipAuthLock: true });
      const required = Boolean(status && status.auth_required);
      const authenticated = Boolean(status && status.authenticated);
      state.auth.required = required;
      state.auth.authenticated = authenticated || !required;
      syncLockButton();
      if (required && !authenticated) {
        showAuthOverlay();
        return;
      }
    } catch (err) {
      if (err && err.status && err.status !== 404) {
        enterLockedState(err.message || 'Authentication required');
        return;
      }
      state.auth.required = false;
      state.auth.authenticated = true;
      syncLockButton();
    }

    hideAuthOverlay();
    startApp();
  }

  init();
})();
