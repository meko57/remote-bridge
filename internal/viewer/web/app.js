// VdsBridge canlı izleme arayüzü. Yalnızca izler: VDS'e fare/klavye göndermez.
// Tüm metinler textContent ile yazılır (innerHTML yok); sayfa CSP ile satır içi betik/stil kullanmaz.
'use strict';
(() => {
  const SVGNS = 'http://www.w3.org/2000/svg';
  const $ = (id) => document.getElementById(id);
  const E = {};
  for (const id of ['vds-name', 'vds-host', 'chip-conn', 'chip-desk', 'sel-quality', 'sel-fps', 'btn-rec', 'rec-label', 'btn-stop',
    'stop-label', 'live-tools', 'replay-tools', 'banner', 'banner-title', 'banner-text', 'stage', 'screen', 'empty', 'empty-text',
    'now', 'now-text', 'chk-shots', 'log', 'log-empty', 'st-idle', 'st-size', 'st-sep-rec', 'st-rec', 'replay-bar', 'rp-play',
    'rp-play-ic', 'rp-time', 'rp-seek', 'rp-total', 'rp-speed', 'toast', 'btn-settings', 'empty-link']) E[id] = $(id);

  const state = {
    mode: 'live', name: '', host: '', conn: { ok: false, msg: '' }, desktop: 'ready', control: { paused: false },
    rec: { on: false }, meta: null, img: null, imgN: 0, wantN: 0, loading: false, sse: false, noServer: false, page: 0,
  };
  const rows = new Map();     // activity id -> row
  const descs = new Map();    // activity id -> description
  const pending = new Set();  // ids that started and did not end
  const fastIds = new Set();  // ids whose end arrived: finish their animation quickly
  let lastRow = null, lastActAt = 0, nowText = '', nowHold = 0, animSpeed = 1, replay = null;

  // ------------------------------------------------------------------ yardımcılar
  const pad2 = (n) => String(n).padStart(2, '0');
  const clock = (d) => `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
  const mmss = (ms) => { const s = Math.max(0, Math.floor(ms / 1000)); return `${Math.floor(s / 60)}:${pad2(s % 60)}`; };
  function fmtDur(ms) {
    if (ms == null) return '';
    if (ms < 1000) return `${ms} ms`;
    const s = ms / 1000;
    if (s < 60) return `${s.toFixed(1).replace('.', ',')} sn`;
    return `${Math.floor(s / 60)} dk ${Math.round(s % 60)} sn`;
  }
  function ago(ms) {
    const s = Math.floor(ms / 1000);
    if (s < 4) return 'az önce';
    if (s < 60) return `${s} sn önce`;
    if (s < 3600) return `${Math.floor(s / 60)} dk önce`;
    return `${Math.floor(s / 3600)} sa önce`;
  }
  const one = (s, n) => { s = String(s || '').replace(/\s+/g, ' ').trim(); return s.length > n ? s.slice(0, n - 1) + '…' : s; };
  const xy = (x, y) => `(${x}, ${y})`;
  function humanBytes(n) {
    if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + ' GiB';
    if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MiB';
    return Math.max(0, Math.round(n / 1024)) + ' KiB';
  }
  function icon(name) {
    const known = ['input', 'screenshot', 'exec', 'job', 'file', 'clipboard', 'window', 'session', 'control'];
    const s = document.createElementNS(SVGNS, 'svg');
    s.setAttribute('class', 'ic');
    const u = document.createElementNS(SVGNS, 'use');
    u.setAttribute('href', '#i-' + (known.includes(name) ? name : 'control'));
    s.appendChild(u);
    return s;
  }
  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }
  // aynı değeri yeniden yazmak bile sayfayı yeniden çizdirir: yalnızca değişeni yaz
  function setText(n, t) { if (n.textContent !== t) n.textContent = t; }
  function setHidden(n, h) { if (n.hidden !== h) n.hidden = h; }
  let toastTimer = 0;
  function toast(msg, bad) {
    E.toast.textContent = msg;
    E.toast.className = 'toast' + (bad ? ' bad' : '');
    E.toast.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { E.toast.hidden = true; }, 4500);
  }
  async function post(path, body) {
    const r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Viewer': '1' }, body: JSON.stringify(body) });
    const text = await r.text();
    let data = null;
    try { data = JSON.parse(text); } catch (_) { /* düz metin */ }
    if (!r.ok) throw new Error((data && data.error) || text.trim() || ('HTTP ' + r.status));
    return data;
  }

  // ------------------------------------------------------------------ Türkçe açıklamalar
  const dirTR = { up: 'yukarı', down: 'aşağı', left: 'sola', right: 'sağa' };
  const inputNames = { click: 'tıklama', double_click: 'çift tıklama', triple_click: 'üçlü tıklama', move: 'fare taşıma', down: 'fare basma',
    up: 'fare bırakma', drag: 'sürükleme', scroll: 'kaydırma', text: 'yazma', key: 'tuş', wait: 'bekleme' };
  const fsOps = { delete: 'silme', remove: 'silme', copy: 'kopyalama', move: 'taşıma', rename: 'yeniden adlandırma', mkdir: 'klasör oluşturma' };

  function fmtKeys(keys) {
    return String(keys || '').trim().split(/\s+/).map((chord) => chord.split('+').map((t) =>
      t.length === 1 ? t.toUpperCase() : t.charAt(0).toUpperCase() + t.slice(1)).join(' + ')).join('   ');
  }
  function actText(a) {
    const t = String(a.type || '').toLowerCase();
    const at = (a.x || a.y) ? ' ' + xy(a.x, a.y) : '';
    const hold = a.hold && a.hold.length ? ` [${a.hold.join('+')}]` : '';
    switch (t) {
      case 'move': return `Fare taşıma ${xy(a.x, a.y)}`;
      case 'click': case 'double_click': case 'triple_click': {
        const n = t === 'double_click' ? 2 : t === 'triple_click' ? 3 : Math.max(1, a.clicks || 1);
        const kind = n === 2 ? 'Çift tıklama' : n === 3 ? 'Üçlü tıklama' : a.button === 'right' ? 'Sağ tıklama' : a.button === 'middle' ? 'Orta tıklama' : 'Tıklama';
        return `${kind} ${xy(a.x, a.y)}${hold}`;
      }
      case 'down': return `Fare tuşuna basma${at}`;
      case 'up': return `Fare tuşunu bırakma${at}`;
      case 'drag': return `Sürükleme ${xy(a.x, a.y)} → ${xy(a.x2, a.y2)}${hold}`;
      case 'scroll': return `Kaydırma ${dirTR[a.direction] || a.direction || 'aşağı'} ×${a.amount || 3}${at}`;
      case 'text': return `Yazma (${[...(a.text || '')].length} karakter)`;
      case 'key': return `Tuş: ${fmtKeys(a.keys)}${a.amount > 1 ? ' ×' + a.amount : ''}`;
      case 'wait': return `Bekleme ${a.delay_ms || 500} ms`;
      default: return String(a.type || 'işlem');
    }
  }
  function D(head, mono, full) { return { head, mono: mono || '', full: full || mono || head, key: head + '|' + (mono || '') }; }

  function describeInput(a) {
    const acts = a.actions || [];
    if (acts.length === 1 && acts[0].type === 'text') return D('Yazma', `“${one(acts[0].text, 120)}”`, acts[0].text);
    if (acts.length === 1 && acts[0].type === 'key') return D('Tuş', fmtKeys(acts[0].keys) + (acts[0].amount > 1 ? ' ×' + acts[0].amount : ''));
    if (acts.length) {
      const parts = acts.slice(0, 3).map(actText);
      if (acts.length > 3) parts.push(`+${acts.length - 3} işlem`);
      return D(parts.join(' · '));
    }
    const m = /^input\s+(.*)$/.exec(a.summary || '');
    const names = (m ? m[1] : '').split(',').map((k) => inputNames[k.trim()] || k.trim()).filter(Boolean);
    const head = names.length ? 'Fare/klavye: ' + names.join(', ') : 'Fare/klavye işlemi';
    return D(head);
  }

  function describe(a) {
    const s = a.summary || '';
    let m;
    switch (a.kind) {
      case 'input': return describeInput(a);
      case 'screenshot': return D('Ekran görüntüsü');
      case 'exec':
        m = /^\[([^/\]\s]+)\/([^\s\]]+) bg=(true|false)\]\s*([\s\S]*?)(?:\s\[durdurma ile iptal edildi\])?$/.exec(s);
        if (m) return D(m[3] === 'true' ? 'Arka plan komutu' : 'Komut', one(m[4], 160), m[4]);
        return D('Komut', one(s, 160), s);
      case 'job':
        m = /^jobs\s+(\S+)\s*(.*)$/.exec(s);
        return m ? D('Arka plan işi: ' + m[1], m[2]) : D('Arka plan işi', one(s, 80));
      case 'file':
        if ((m = /^ls (.*)$/.exec(s))) return D('Klasör listeleme', m[1]);
        if ((m = /^stat (.*)$/.exec(s))) return D('Dosya bilgisi', m[1]);
        if ((m = /^download (.*?)(?: range=.*)?$/.exec(s))) return D('Dosya indirme', m[1]);
        if ((m = /^upload (.*?) offset=/.exec(s))) return D('Dosya yükleme', m[1]);
        if ((m = /^fs (\S+) (.*?)(?: -> (.*))?$/.exec(s))) return D('Dosya ' + (fsOps[m[1]] || m[1]), m[3] ? `${m[2]} → ${m[3]}` : m[2]);
        return D('Dosya işlemi', one(s, 100));
      case 'clipboard':
        if ((m = /^clipboard set len=(\d+)/.exec(s))) return D(`Pano yazma (${m[1]} karakter)`);
        return D('Pano okuma');
      case 'window': {
        const tok = s.split(/\s+/);
        const act = tok[1] && !/^\d+$/.test(tok[1]) ? tok[1] : 'list';
        return D('Pencere: ' + ({ list: 'listeleme', focus: 'öne getirme', close: 'kapatma', minimize: 'küçültme', maximize: 'büyütme', restore: 'geri yükleme' }[act] || act));
      }
      case 'session': return D('Oturum konsola alındı');
      default: return D(one(s, 160) || 'İşlem');
    }
  }

  // ------------------------------------------------------------------ günlük (sağ panel)
  function nearBottom() { return E.log.scrollHeight - E.log.scrollTop - E.log.clientHeight < 70; }
  function stick(was) { if (was) E.log.scrollTop = E.log.scrollHeight; }

  function newRow(a, d, running) {
    const stickNow = nearBottom();
    const li = el('li', `row k-${a.kind || 'other'} fresh`);
    const ri = el('span', 'ri'); ri.appendChild(icon(a.kind));
    const rt = el('div', 'rt'); rt.appendChild(document.createTextNode(d.head));
    if (d.mono) { rt.appendChild(document.createTextNode(' ')); rt.appendChild(el('span', a.kind === 'input' ? 'ktext' : 'coord', d.mono)); }
    if (d.full && d.full !== d.head) li.title = d.full;
    const rs = el('span', 'rs');
    const rm = el('div', 'rm');
    const when = a.ts ? new Date(a.ts) : new Date();
    rm.appendChild(el('span', 'time mono', isNaN(when) ? '' : clock(when)));
    if (a.source) rm.appendChild(el('span', 'badge' + (a.source === 'mcp' ? ' mcp' : ''), a.source === 'mcp' ? 'Claude' : a.source === 'cli' ? 'komut satırı' : a.source));
    const cnt = el('span', 'badge'); cnt.hidden = true; rm.appendChild(cnt);
    li.append(ri, rt, rs, rm);
    if (running) li.classList.add('running');
    E.log.appendChild(li);
    while (E.log.children.length > 500) E.log.removeChild(E.log.firstChild);
    E['log-empty'].hidden = true;
    stick(stickNow);
    const row = { li, rs, cnt, key: d.key, kind: a.kind, count: 1, done: !running, ok: true, at: Date.now() };
    lastRow = row;
    return row;
  }

  function finishRow(row, a) {
    const stickNow = nearBottom();
    row.li.classList.remove('running');
    row.done = true; row.at = Date.now();
    const bad = a.status >= 400;
    row.ok = !bad;
    row.rs.textContent = bad ? 'hata' : fmtDur(a.ms);
    row.li.classList.toggle('err', bad);
    const old = row.li.querySelector('.rerr');
    if (old) old.remove();
    if (bad) {
      const msg = a.status === 423 ? 'Durduruldu: istek reddedildi veya yarıda kesildi.' : (a.error || `HTTP ${a.status}`);
      row.li.appendChild(el('div', 'rerr', msg));
    }
    if (row.count > 1) { row.cnt.hidden = false; row.cnt.textContent = '×' + row.count; }
    stick(stickNow);
  }

  function endOnlyRow(a, d) {
    const merge = (a.kind === 'screenshot' || (a.kind === 'file' && /^Dosya (yükleme|indirme)$/.test(d.head))) && a.status < 400;
    if (merge && lastRow && lastRow.done && lastRow.ok && lastRow.key === d.key && lastRow.li.isConnected && Date.now() - lastRow.at < 20000) {
      lastRow.count++;
      lastRow.li.classList.remove('fresh'); void lastRow.li.offsetWidth; lastRow.li.classList.add('fresh');
      return lastRow;
    }
    return newRow(a, d, false);
  }

  function addActivity(a, animate) {
    const id = a.id;
    if (a.phase === 'start') {
      pending.add(id);
      const d = describe(a);
      descs.set(id, d);
      rows.set(id, newRow(a, d, true));
      if (animate) {
        lastActAt = Date.now();
        if (a.kind === 'input' && a.actions && a.actions.length) enqueue(id, a.actions);
        nowText = d.head + (d.mono ? ' ' + d.mono : ''); nowHold = 0;
      } else lastActAt = Math.max(lastActAt, a.rx || 0);
    } else if (a.phase === 'end') {
      pending.delete(id);
      fastIds.add(id);
      let row = rows.get(id);
      const d = descs.get(id) || describe(a);
      if (!row || !row.li.isConnected) { row = endOnlyRow(a, d); rows.set(id, row); }
      finishRow(row, a);
      if (animate) {
        lastActAt = Date.now();
        if (a.kind === 'screenshot') addFx({ type: 'shot', t0: performance.now(), dur: 520 });
        if (!pending.size) { nowText = d.head + (d.mono ? ' ' + d.mono : ''); nowHold = Date.now() + 2500; }
      } else lastActAt = Math.max(lastActAt, a.rx || 0);
    } else {
      const row = newRow(a, { head: a.summary || 'Olay', mono: '', full: a.summary || '', key: 'ev' + id }, false);
      row.rs.textContent = '';
      if (animate) { lastActAt = Date.now(); }
    }
    if (rows.size > 1500) { for (const [k, r] of rows) if (!r.li.isConnected) rows.delete(k); }
    if (fastIds.size > 3000) fastIds.clear();
    renderNow(); requestDraw();
  }

  function clearLog() {
    E.log.textContent = '';
    E['log-empty'].hidden = false;
    rows.clear(); descs.clear(); pending.clear(); fastIds.clear();
    lastRow = null; lastActAt = 0; nowHold = 0;
    queue.length = 0; curStep = null; fx.length = 0;
  }

  function renderNow() {
    if (pending.size) {
      let last = 0; for (const id of pending) last = id;
      const d = descs.get(last);
      if (d) nowText = d.head + (d.mono ? ' ' + d.mono : '');
    }
    const show = state.mode === 'live' && (pending.size > 0 || Date.now() < nowHold) && !state.control.paused;
    setHidden(E.now, !show);
    setText(E['now-text'], 'Claude: ' + nowText);
  }

  // ------------------------------------------------------------------ üst çubuk, afiş, durum şeridi
  function setChip(node, cls, text) { node.className = 'chip' + (cls ? ' ' + cls : ''); node.lastElementChild.textContent = text; }

  function renderChips() {
    if (state.mode === 'replay') { E['chip-conn'].hidden = true; E['chip-desk'].hidden = true; return; }
    E['chip-conn'].hidden = false;
    const c = state.conn;
    if (state.noServer) { setChip(E['chip-conn'], '', 'eşleşme yok'); E['chip-desk'].hidden = true; return; }
    if (c.ok) setChip(E['chip-conn'], 'ok', 'bağlı');
    else if (c.msg) setChip(E['chip-conn'], 'bad', c.msg);
    else setChip(E['chip-conn'], '', 'bağlanılıyor…');
    const dk = state.desktop;
    E['chip-desk'].hidden = !c.ok || dk === 'ready';
    if (dk === 'none') setChip(E['chip-desk'], 'warn', 'masaüstü oturumu yok');
    else if (dk === 'blocked') setChip(E['chip-desk'], 'warn', 'ekran okuma engelli');
  }

  function renderBanner() {
    const c = state.control;
    const b = E.banner;
    if (state.mode === 'live' && c.paused) {
      b.className = 'banner'; b.hidden = false;
      E['banner-title'].textContent = 'DURDURULDU';
      let t = 'Claude\'un VDS\'teki işlemleri durduruldu; yeni istekler reddediliyor.';
      if (c.reason) t += ' Neden: ' + c.reason + '.';
      if (c.by) t += ' (' + c.by + ')';
      E['banner-text'].textContent = t;
    } else if (state.mode === 'live' && state.noServer) {
      b.hidden = true;
    } else if (state.mode === 'live' && !state.sse) {
      b.className = 'banner warn'; b.hidden = false;
      E['banner-title'].textContent = 'Görüntüleyici kapandı.';
      E['banner-text'].textContent = 'Bu pencere artık güncellenmiyor; VdsBridge uygulamasını kapatıp yeniden açın.';
    } else if (state.mode === 'live' && state.conn.ok && state.desktop === 'none') {
      b.className = 'banner warn'; b.hidden = false;
      E['banner-title'].textContent = 'VDS\'te açık masaüstü oturumu yok.';
      E['banner-text'].textContent = 'Claude "vds_wake" ile oturumu açabilir; o zamana kadar ekran görünmez.';
    } else b.hidden = true;
  }

  function renderControl() {
    const p = !!state.control.paused;
    document.body.classList.toggle('paused', p);
    E['stop-label'].textContent = p ? 'Devam ettir' : 'Durdur';
    E['btn-stop'].classList.toggle('resume', p);
    E['btn-stop'].querySelector('use').setAttribute('href', p ? '#i-play' : '#i-stop');
    E['btn-stop'].title = p ? 'Claude\'un işlemlerine yeniden izin ver' : 'Claude\'un VDS\'teki tüm işlemlerini hemen durdurur';
    renderBanner(); renderNow(); requestDraw();
  }

  function renderRec() {
    const r = state.rec || {};
    E['btn-rec'].classList.toggle('rec-on', !!r.on);
    E['rec-label'].textContent = r.on ? 'Kaydediliyor' : 'Kayıt';
    const parts = [];
    if (r.dir) parts.push((r.on ? 'Kayıt: ' : 'Kayıt bitti: ') + r.dir);
    if (!r.on && r.dir && r.frames != null) parts.push(`${r.frames} kare, ${humanBytes(r.bytes || 0)}`);
    if (r.note) parts.push(r.note);
    E['st-rec'].textContent = parts.join(' · ');
    E['st-rec'].hidden = parts.length === 0;
    E['st-sep-rec'].hidden = parts.length === 0;
  }

  function renderEmpty() {
    const c = state.conn, dk = state.desktop;
    const spin = E.empty.querySelector('.spin');
    let msg = '', spinning = true, show = true;
    E['empty-link'].hidden = true;
    if (state.mode === 'replay') { msg = 'Bu ana ait ekran görüntüsü yok.'; spinning = false; show = !state.img; }
    else if (state.noServer) { msg = 'Henüz bir VDS ile eşleşilmedi.'; spinning = false; E['empty-link'].hidden = !E['btn-settings'] || E['btn-settings'].hidden; }
    else if (!c.ok) msg = c.msg ? c.msg + ' — yeniden deneniyor…' : 'VDS\'e bağlanılıyor…';
    else if (dk === 'none') { msg = 'VDS\'te açık masaüstü oturumu yok.'; spinning = false; }
    else if (dk === 'blocked') { msg = 'Ekran okuma şu an engelli.'; spinning = false; }
    else if (!state.img) msg = 'VDS ekranı bekleniyor…';
    else show = false;
    E.empty.hidden = !show;
    E['empty-text'].textContent = msg;
    spin.hidden = !spinning;
  }
  const isStale = () => state.mode === 'live' && (!state.conn.ok || state.desktop !== 'ready');

  function renderIdle() {
    let t;
    if (replay) t = `Oynatma  ${mmss(replay.pos)} / ${mmss(replay.duration)}`;
    else if (state.control.paused) t = 'Durduruldu';
    else if (pending.size) t = 'İşlem sürüyor…';
    else if (lastActAt) t = 'Son işlem: ' + ago(Date.now() - lastActAt);
    else t = 'Henüz işlem yok';
    setText(E['st-idle'], t);
  }

  function renderSize() {
    const m = state.meta;
    if (!m) { setText(E['st-size'], ''); return; }
    setText(E['st-size'], `${m.orig_width}×${m.orig_height}` + (cur.known ? ` · fare ${Math.round(cur.tx)}, ${Math.round(cur.ty)}` : ''));
  }

  function applyHeader() {
    E['vds-name'].textContent = state.name || '—';
    E['vds-host'].textContent = state.host || '';
    document.title = 'VdsBridge · ' + (state.name || 'VDS');
  }

  function setSelect(sel, v) {
    const s = String(v);
    for (const o of sel.options) if (o.value === s || o.text === s) { sel.value = o.value; return; }
    const o = new Option(s, s); sel.add(o); sel.value = s;
  }

  // ------------------------------------------------------------------ ekran görüntüsü + tuval
  const canvas = E.screen, ctx = canvas.getContext('2d');
  let dpr = 1, stageW = 0, stageH = 0, L = null, drawQueued = false;
  const cur = { known: false, x: 0, y: 0, fx: 0, fy: 0, tx: 0, ty: 0, t0: 0, dur: 0 };  // gerçek VDS pikselleri
  const queue = [];     // bekleyen eylem adımları
  let curStep = null;
  const fx = [];        // kısa ömürlü efektler
  const ease = (p) => p < 0.5 ? 4 * p * p * p : 1 - Math.pow(-2 * p + 2, 3) / 2;
  const easeOut = (p) => 1 - Math.pow(1 - p, 3);
  const clamp01 = (p) => Math.max(0, Math.min(1, p));

  function resize() {
    const r = E.stage.getBoundingClientRect();
    dpr = window.devicePixelRatio || 1;
    stageW = Math.max(1, Math.round(r.width)); stageH = Math.max(1, Math.round(r.height));
    canvas.width = Math.round(stageW * dpr); canvas.height = Math.round(stageH * dpr);
    requestDraw();
  }
  new ResizeObserver(resize).observe(E.stage);

  function setImage(im) {  // eski karenin belleğini çöp toplayıcıyı beklemeden bırak
    if (state.img) state.img.close();
    state.img = im;
  }
  function frameURL(n) { return (state.mode === 'replay' ? '/api/replay/frame?n=' : '/api/frame?n=') + n; }
  function loadFrame(n) {
    state.wantN = n;
    if (state.loading) return;
    const run = () => {
      const want = state.wantN;
      if (want === state.imgN) return;
      state.loading = true;
      fetch(frameURL(want)).then((r) => (r.ok ? r.blob() : Promise.reject(new Error('HTTP ' + r.status))))
        .then((b) => createImageBitmap(b))
        .then((im) => { setImage(im); state.imgN = want; renderEmpty(); requestDraw(); })
        .catch(() => requestDraw())  // kayıtta eksik kare: önceki görüntü kalır, imleç yine de yerine çizilir
        .finally(() => { state.loading = false; if (state.wantN !== want) run(); });
    };
    run();
  }

  function onFrame(f, animate) {
    if (f.meta) state.meta = f.meta;
    if (f.changed || !state.img) loadFrame(f.n);
    if (f.meta && !curStep && !queue.length) {
      tweenTo(f.meta.cursor_x, f.meta.cursor_y, animate ? 160 : 0, performance.now());
    }
    renderSize();
    if (!f.changed || cur.dur > 0) requestDraw();  // yeni kare yüklenince zaten çizilecek
  }

  function curPos(now) {
    if (cur.dur > 0) {
      const p = clamp01((now - cur.t0) / cur.dur);
      if (p >= 1) { cur.x = cur.tx; cur.y = cur.ty; cur.dur = 0; }
      else { const e = ease(p); return { x: cur.fx + (cur.tx - cur.fx) * e, y: cur.fy + (cur.ty - cur.fy) * e }; }
    }
    return { x: cur.x, y: cur.y };
  }
  function tweenTo(x, y, dur, t0) {
    const now = t0 || performance.now();
    if (!cur.known || dur <= 0) { cur.known = true; cur.x = cur.tx = x; cur.y = cur.ty = y; cur.dur = 0; return; }
    const p = curPos(now);
    cur.fx = p.x; cur.fy = p.y; cur.tx = x; cur.ty = y; cur.t0 = now; cur.dur = dur;
  }

  function layout() {
    const m = state.meta, im = state.img;
    if (!im || !m) return null;
    const iw = im.width, ih = im.height;
    const fit = Math.min(stageW / iw, stageH / ih);
    const dw = iw * fit, dh = ih * fit;
    return { ox: (stageW - dw) / 2, oy: (stageH - dh) / 2, dw, dh, k: (m.scale || 1) * fit, left: m.left || 0, top: m.top || 0 };
  }
  const toCanvas = (rx, ry) => [L.ox + (rx - L.left) * L.k, L.oy + (ry - L.top) * L.k];

  // ---- eylem animasyonları (Claude'un fare/klavye işlemleri)
  function enqueue(id, actions) {
    if (document.hidden) {  // sekme gizliyken animasyon biriktirme: yalnızca imleci son noktaya taşı
      for (const a of actions) if (a.x || a.y) tweenTo(a.x2 || a.x, a.y2 || a.y, 0);
      return;
    }
    for (const a of actions) queue.push({ id, a, phases: buildPhases(a), i: -1, pt0: 0 });
    requestDraw();
  }

  function buildPhases(a) {
    const t = String(a.type || '').toLowerCase();
    const P = [];
    const travel = (x, y, d) => P.push({ dur: d, enter: (dd, t0) => tweenTo(x, y, dd, t0) });
    const hold = (d, fn) => P.push({ dur: d, enter: fn || (() => {}) });
    const hasXY = !!(a.x || a.y);
    switch (t) {
      case 'move': travel(a.x, a.y, 280); break;
      case 'click': case 'double_click': case 'triple_click': {
        const n = t === 'double_click' ? 2 : t === 'triple_click' ? 3 : Math.min(3, Math.max(1, a.clicks || 1));
        travel(a.x, a.y, 240);
        hold(150 + 90 * (n - 1), (dd, t0) => { for (let i = 0; i < n; i++) addFx({ type: 'ripple', x: a.x, y: a.y, t0: t0 + i * 110, dur: 620, btn: a.button }); });
        break;
      }
      case 'down': case 'up':
        if (hasXY) travel(a.x, a.y, 200);
        hold(170, (dd, t0) => { const p = curPos(t0); addFx({ type: 'ripple', x: hasXY ? a.x : p.x, y: hasXY ? a.y : p.y, t0, dur: 420, small: true, btn: a.button }); });
        break;
      case 'drag':
        travel(a.x, a.y, 200);
        P.push({ dur: 460, enter: (dd, t0) => { tweenTo(a.x2, a.y2, dd, t0); addFx({ type: 'drag', x1: a.x, y1: a.y, x2: a.x2, y2: a.y2, t0, dur: dd, fade: 900 }); } });
        hold(120);
        break;
      case 'scroll':
        if (hasXY) travel(a.x, a.y, 200);
        hold(560, (dd, t0) => addFx({ type: 'scroll', dir: a.direction || 'down', t0, dur: dd + 250 }));
        break;
      case 'text': {
        const len = [...(a.text || '')].length;
        hold(Math.min(1800, Math.max(350, len * 28)) + 150, (dd, t0) => addFx({ type: 'bubble', kind: 'text', text: a.text || '', t0, dur: Math.max(60, dd - 150), life: dd + 1100 }));
        break;
      }
      case 'key':
        hold(480, (dd, t0) => addFx({ type: 'bubble', kind: 'key', text: fmtKeys(a.keys) + (a.amount > 1 ? ' ×' + a.amount : ''), t0, dur: 120, life: dd + 1100 }));
        break;
      case 'wait': hold(Math.min(1500, Math.max(200, a.delay_ms || 500))); break;
      default: hold(150);
    }
    return P;
  }

  function addFx(f) { fx.push(f); requestDraw(); }

  function advance(now) {
    for (let guard = 0; guard < 200; guard++) {
      if (!curStep) {
        if (!queue.length) return;
        curStep = queue.shift();
      }
      const s = curStep;
      if (s.i < 0) { s.i = 0; s.pt0 = now; s.started = false; }
      const ph = s.phases[s.i];
      if (!ph) { curStep = null; continue; }
      const scale = (queue.length > 6 ? 0.4 : 1) * (fastIds.has(s.id) ? 0.35 : 1);
      const dur = Math.max(30, ph.dur * scale / animSpeed);
      if (!s.started) { s.started = true; s.dur = dur; ph.enter(dur, s.pt0); }
      if (now - s.pt0 < s.dur) return;
      s.pt0 += s.dur; s.i++; s.started = false;
      if (s.i >= s.phases.length) curStep = null;
    }
  }

  function requestDraw() {
    if (drawQueued) return;
    drawQueued = true;
    requestAnimationFrame(frame);
  }
  const needAnim = () => curStep || queue.length || fx.length || cur.dur > 0;
  let pulseTimer = 0, lastDraw = 0;

  function frame() {
    drawQueued = false;
    const now = performance.now();
    if (now - lastDraw < 12) { requestDraw(); return; }  // 144 Hz ekranda da saniyede en çok ~60-72 çizim
    lastDraw = now;
    advance(now);
    draw(now);
    if (needAnim()) requestDraw();
    // uzun süren bir işlemde yalnızca imlecin halkası oynar: saniyede birkaç çizim yeter
    else if (pending.size && !pulseTimer) pulseTimer = setTimeout(() => { pulseTimer = 0; requestDraw(); }, 80);
  }

  function rrect(x, y, w, h, r) {
    ctx.beginPath();
    ctx.moveTo(x + r, y); ctx.arcTo(x + w, y, x + w, y + h, r); ctx.arcTo(x + w, y + h, x, y + h, r);
    ctx.arcTo(x, y + h, x, y, r); ctx.arcTo(x, y, x + w, y, r); ctx.closePath();
  }

  function draw(now) {
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, stageW, stageH);
    L = layout();
    if (!L) return;
    ctx.imageSmoothingEnabled = true; ctx.imageSmoothingQuality = 'high';
    ctx.drawImage(state.img, L.ox, L.oy, L.dw, L.dh);
    if (isStale()) { ctx.fillStyle = 'rgba(8,10,14,.6)'; ctx.fillRect(L.ox, L.oy, L.dw, L.dh); }
    for (let i = fx.length - 1; i >= 0; i--) if (now > fx[i].t0 + (fx[i].life || fx[i].dur + (fx[i].fade || 0))) fx.splice(i, 1);
    for (const f of fx) if (f.type !== 'bubble') drawFx(f, now);
    drawCursor(now);
    for (const f of fx) if (f.type === 'bubble') drawBubble(f, now);
  }

  function drawFx(f, now) {
    const p = (now - f.t0) / f.dur;
    if (p < 0 && f.type !== 'drag') return;
    if (f.type === 'ripple') {
      if (p < 0 || p > 1) return;
      const [x, y] = toCanvas(f.x, f.y);
      const r = (f.small ? 5 : 7) + (f.small ? 14 : 30) * easeOut(p);
      const col = f.btn === 'right' ? '91,164,245' : f.btn === 'middle' ? '63,185,122' : '238,122,76';
      ctx.beginPath(); ctx.arc(x, y, r, 0, Math.PI * 2);
      ctx.strokeStyle = `rgba(${col},${0.9 * (1 - p)})`; ctx.lineWidth = 3 - 1.6 * p; ctx.stroke();
      ctx.fillStyle = `rgba(${col},${0.22 * (1 - p)})`; ctx.fill();
    } else if (f.type === 'drag') {
      const prog = clamp01(p);
      const fade = now > f.t0 + f.dur ? 1 - clamp01((now - f.t0 - f.dur) / f.fade) : 1;
      if (p < 0) return;
      const [x1, y1] = toCanvas(f.x1, f.y1), [x2, y2] = toCanvas(f.x2, f.y2);
      const ex = x1 + (x2 - x1) * ease(prog), ey = y1 + (y2 - y1) * ease(prog);
      ctx.save();
      ctx.setLineDash([7, 5]); ctx.lineWidth = 2.2; ctx.strokeStyle = `rgba(238,122,76,${0.85 * fade})`;
      ctx.beginPath(); ctx.moveTo(x1, y1); ctx.lineTo(ex, ey); ctx.stroke();
      ctx.setLineDash([]); ctx.fillStyle = `rgba(238,122,76,${fade})`;
      ctx.beginPath(); ctx.arc(x1, y1, 4, 0, Math.PI * 2); ctx.fill();
      ctx.restore();
    } else if (f.type === 'scroll') {
      if (!cur.known || p > 1) return;
      const c = curPos(now), [x, y] = toCanvas(c.x, c.y);
      const v = { up: [0, -1], down: [0, 1], left: [-1, 0], right: [1, 0] }[f.dir] || [0, 1];
      const alpha = 0.85 * (1 - clamp01(p));
      ctx.save(); ctx.translate(x, y); ctx.strokeStyle = `rgba(238,122,76,${alpha})`; ctx.lineWidth = 3; ctx.lineCap = 'round'; ctx.lineJoin = 'round';
      for (let i = 0; i < 3; i++) {
        const off = 22 + ((p * 70 + i * 16) % 48);
        const cx = v[0] * off, cy = v[1] * off, px = -v[1], py = v[0];
        ctx.beginPath();
        ctx.moveTo(cx - v[0] * 5 + px * 8, cy - v[1] * 5 + py * 8); ctx.lineTo(cx + v[0] * 5, cy + v[1] * 5);
        ctx.lineTo(cx - v[0] * 5 - px * 8, cy - v[1] * 5 - py * 8); ctx.stroke();
      }
      ctx.restore();
    } else if (f.type === 'shot') {
      if (p > 1) return;
      const a = 1 - p;
      ctx.fillStyle = `rgba(255,255,255,${0.13 * a})`; ctx.fillRect(L.ox, L.oy, L.dw, L.dh);
      const x0 = L.ox + 16, y0 = L.oy + 16, x1 = L.ox + L.dw - 16, y1 = L.oy + L.dh - 16, n = 28;
      ctx.save(); ctx.strokeStyle = `rgba(238,122,76,${0.95 * a})`; ctx.lineWidth = 3; ctx.lineCap = 'round';
      ctx.beginPath();
      ctx.moveTo(x0, y0 + n); ctx.lineTo(x0, y0); ctx.lineTo(x0 + n, y0);
      ctx.moveTo(x1 - n, y0); ctx.lineTo(x1, y0); ctx.lineTo(x1, y0 + n);
      ctx.moveTo(x1, y1 - n); ctx.lineTo(x1, y1); ctx.lineTo(x1 - n, y1);
      ctx.moveTo(x0 + n, y1); ctx.lineTo(x0, y1); ctx.lineTo(x0, y1 - n);
      ctx.stroke(); ctx.restore();
    }
  }

  function drawCursor(now) {
    if (!cur.known) return;
    const p = curPos(now), [x, y] = toCanvas(p.x, p.y);
    if (x < -40 || y < -40 || x > stageW + 40 || y > stageH + 40) return;
    const active = pending.size > 0 || !!curStep;
    ctx.save(); ctx.translate(x, y);
    if (active) {
      const ph = (now % 1100) / 1100;
      ctx.beginPath(); ctx.arc(0, 0, 8 + ph * 18, 0, Math.PI * 2);
      ctx.strokeStyle = `rgba(238,122,76,${0.55 * (1 - ph)})`; ctx.lineWidth = 2; ctx.stroke();
    }
    ctx.shadowColor = 'rgba(0,0,0,.6)'; ctx.shadowBlur = 6; ctx.shadowOffsetY = 2;
    ctx.beginPath();
    ctx.moveTo(0, 0); ctx.lineTo(0, 17); ctx.lineTo(4.4, 13.2); ctx.lineTo(7.4, 19.8); ctx.lineTo(10.2, 18.6); ctx.lineTo(7.2, 12.2); ctx.lineTo(12.4, 12); ctx.closePath();
    ctx.fillStyle = '#ee7a4c'; ctx.fill();
    ctx.shadowColor = 'transparent'; ctx.lineJoin = 'round'; ctx.lineWidth = 1.6; ctx.strokeStyle = '#ffffff'; ctx.stroke();
    ctx.font = '600 11px "Segoe UI", system-ui, sans-serif';
    const w = ctx.measureText('Claude').width + 14;
    const lx = x + 14 + w > stageW ? -w - 4 : 14;
    ctx.fillStyle = '#ee7a4c'; rrect(lx, 20, w, 17, 8.5); ctx.fill();
    ctx.fillStyle = '#1b0f09'; ctx.textBaseline = 'middle'; ctx.fillText('Claude', lx + 7, 28.8);
    ctx.restore();
  }

  function drawBubble(f, now) {
    if (!cur.known) return;
    const age = now - f.t0;
    if (age < 0) return;
    const life = f.life || f.dur;
    const alpha = Math.min(1, age / 120) * (1 - clamp01((age - (life - 350)) / 350));
    if (alpha <= 0) return;
    const c = curPos(now), [x, y] = toCanvas(c.x, c.y);
    let label;
    if (f.kind === 'text') {
      const chars = [...f.text];
      const shown = chars.slice(0, Math.ceil(chars.length * clamp01(age / Math.max(60, f.dur))));
      label = (shown.length > 44 ? '…' + shown.slice(-43).join('') : shown.join('')) + (age < f.dur ? '▍' : '');
    } else label = f.text;
    ctx.save(); ctx.globalAlpha = alpha;
    ctx.font = '500 13px "Cascadia Mono", Consolas, monospace';
    const w = Math.max(34, ctx.measureText(label).width + 22), h = 28;
    let bx = Math.min(Math.max(8, x + 12), stageW - w - 8), by = y + 44;
    if (by + h > stageH - 8) by = Math.max(8, y - 12 - h);
    ctx.shadowColor = 'rgba(0,0,0,.5)'; ctx.shadowBlur = 10; ctx.shadowOffsetY = 3;
    ctx.fillStyle = 'rgba(20,25,34,.96)'; rrect(bx, by, w, h, 8); ctx.fill();
    ctx.shadowColor = 'transparent'; ctx.strokeStyle = 'rgba(238,122,76,.8)'; ctx.lineWidth = 1.2; ctx.stroke();
    ctx.fillStyle = '#f2f4f8'; ctx.textBaseline = 'middle'; ctx.fillText(label, bx + 11, by + h / 2 + 0.5);
    ctx.restore();
  }

  // ------------------------------------------------------------------ olaylar (SSE)
  function applyHello(h) {
    state.mode = h.mode || 'live';
    state.name = h.name || state.name; state.host = h.host || state.host;
    state.conn = h.conn || { ok: false }; state.desktop = h.desktop || 'ready';
    state.control = h.control || { paused: false }; state.rec = h.rec || { on: false };
    setSelect(E['sel-fps'], h.fps || 3); setSelect(E['sel-quality'], h.quality || 'mid');
    state.sse = true;
    if (h.page) { state.page = h.page; if (document.hidden) sendVisible(); }
    state.noServer = !!h.no_server;
    E['btn-settings'].hidden = !h.panel;
    E['btn-stop'].disabled = state.noServer; E['btn-rec'].disabled = state.noServer;
    clearLog();
    for (const a of (h.history || [])) addActivity(a, false);
    if (h.frame) { state.meta = h.frame.meta; loadFrame(h.frame.n); if (h.frame.meta) tweenTo(h.frame.meta.cursor_x, h.frame.meta.cursor_y, 0); }
    const replayMode = state.mode === 'replay';
    E['live-tools'].hidden = replayMode; E['replay-tools'].hidden = !replayMode; E['replay-bar'].hidden = !replayMode;
    applyHeader(); renderChips(); renderControl(); renderRec(); renderEmpty(); renderIdle(); renderSize();
    if (replayMode && !replay) startReplay();
  }

  function connect() {
    const es = new EventSource('/api/events');
    const on = (name, fn) => es.addEventListener(name, (e) => { let d; try { d = JSON.parse(e.data); } catch (_) { return; } fn(d); });
    on('hello', applyHello);
    on('activity', (a) => addActivity(a, !!a.live && !document.hidden));
    on('frame', (f) => onFrame(f, true));
    on('conn', (c) => {
      state.conn = c;
      if (!c.ok) { for (const id of pending) { const r = rows.get(id); if (r) finishRow(r, { status: 599, ms: 0, error: 'Bağlantı kesildi; sonucu bilinmiyor.' }); } pending.clear(); }
      renderChips(); renderBanner(); renderEmpty(); renderNow(); requestDraw();
    });
    on('desktop', (d) => { state.desktop = d.state; renderChips(); renderBanner(); renderEmpty(); requestDraw(); });
    on('control', (c) => { state.control = c; renderControl(); });
    on('rec', (r) => {
      const wasOn = state.rec && state.rec.on;
      state.rec = r; renderRec();
      if (wasOn && !r.on) toast(r.note ? r.note : 'Kayıt kaydedildi: ' + r.dir, !!r.note);
    });
    on('settings', (s) => { setSelect(E['sel-fps'], s.fps); setSelect(E['sel-quality'], s.quality); });
    es.onopen = () => { if (!state.sse) { state.sse = true; renderBanner(); } };
    es.onerror = () => { state.sse = false; renderBanner(); };
  }

  // ------------------------------------------------------------------ kullanıcı denetimleri
  E['btn-stop'].addEventListener('click', async () => {
    const pause = !state.control.paused;
    E['btn-stop'].disabled = true;
    try {
      const st = await post('/api/pause', { paused: pause, reason: pause ? 'görüntüleyiciden durduruldu' : '' });
      state.control = st; renderControl();
    } catch (err) { toast('İşlem yapılamadı: ' + err.message, true); }
    finally { E['btn-stop'].disabled = false; }
  });

  E['btn-rec'].addEventListener('click', async () => {
    E['btn-rec'].disabled = true;
    try {
      const was = !!(state.rec && state.rec.on);
      const r = await post('/api/record', { on: !was });
      state.rec = r || { on: false }; renderRec();
      if (was) toast('Kayıt kaydedildi: ' + (r && r.dir ? r.dir : ''));
    } catch (err) { toast('Kayıt başlatılamadı: ' + err.message, true); }
    finally { E['btn-rec'].disabled = false; }
  });

  function sendSettings() {
    post('/api/settings', { fps: parseFloat(E['sel-fps'].value), quality: E['sel-quality'].value }).catch((err) => toast(err.message, true));
  }
  E['sel-fps'].addEventListener('change', sendSettings);
  E['sel-quality'].addEventListener('change', sendSettings);
  E['chk-shots'].addEventListener('change', () => { E.log.classList.toggle('no-shots', !E['chk-shots'].checked); stick(true); });

  // ------------------------------------------------------------------ oynatma (kayıttan)
  async function startReplay() {
    replay = { events: [], duration: 0, pos: 0, idx: 0, playing: false, last: 0, speed: 1 };
    let data;
    try {
      const r = await fetch('/api/replay/events');
      if (!r.ok) throw new Error(await r.text());
      data = await r.json();
    } catch (err) { toast('Kayıt okunamadı: ' + err.message, true); return; }
    const s = data.session || {};
    state.name = s.profile || state.name; state.host = s.host || state.host; applyHeader();
    replay.events = (data.events || []).filter((e) => e && typeof e.t === 'number').sort((a, b) => a.t - b.t);
    replay.duration = replay.events.length ? replay.events[replay.events.length - 1].t : 0;
    E['rp-total'].textContent = mmss(replay.duration);
    seek(0);
    play(true);
  }

  function applyEvent(ev, animate) {
    const v = ev.v;
    switch (ev.k) {
      case 'activity': addActivity(v, animate && v.live !== false); break;
      case 'frame': onFrame(v, animate); break;
      case 'control': state.control = v; renderControl(); break;
      case 'conn': state.conn = v; break;
      case 'desktop': state.desktop = v.state; break;
      default: break;
    }
  }

  function seek(t) {
    const R = replay;
    R.pos = Math.max(0, Math.min(R.duration, t));
    clearLog();
    state.control = { paused: false }; setImage(null); state.imgN = 0; state.wantN = 0; cur.known = false;
    let lastFrame = null, lastCtl = null, lastDesk = null;
    const acts = [];
    let i = 0;
    for (; i < R.events.length && R.events[i].t <= R.pos; i++) {
      const e = R.events[i];
      if (e.k === 'activity') acts.push(e); else if (e.k === 'frame') lastFrame = e; else if (e.k === 'control') lastCtl = e; else if (e.k === 'desktop') lastDesk = e;
    }
    R.idx = i;
    if (lastCtl) applyEvent(lastCtl, false);
    if (lastDesk) applyEvent(lastDesk, false);
    for (const e of acts.slice(-300)) applyEvent(e, false);
    if (lastFrame) applyEvent(lastFrame, false);
    pending.clear();   // geriye sarılan bir kayıtta yarım kalmış işlem göstermeyelim
    for (const r of rows.values()) r.li.classList.remove('running');
    renderEmpty(); renderNow(); renderIdle(); updateBar(); requestDraw();
  }

  function updateBar() {
    const R = replay;
    E['rp-time'].textContent = mmss(R.pos);
    E['rp-seek'].value = R.duration ? String(Math.round(R.pos / R.duration * 1000)) : '0';
  }

  function play(on) {
    const R = replay;
    R.playing = on;
    E['rp-play-ic'].setAttribute('href', on ? '#i-pause' : '#i-play');
    if (on) { R.last = performance.now(); requestAnimationFrame(rpTick); }
  }

  function rpTick(ts) {
    const R = replay;
    if (!R.playing) return;
    const dt = Math.min(250, ts - R.last); R.last = ts;
    let adv = dt * R.speed;
    const next = R.events[R.idx];
    if (next && next.t - R.pos > 3000 && !pending.size && !curStep && !queue.length && !fx.length) adv = Math.max(adv, next.t - R.pos - 1000);  // boşlukları atla
    R.pos += adv;
    while (R.idx < R.events.length && R.events[R.idx].t <= R.pos) applyEvent(R.events[R.idx++], true);
    if (R.idx >= R.events.length && R.pos >= R.duration) { R.pos = R.duration; play(false); }
    updateBar(); renderIdle(); renderNow();
    if (R.playing) requestAnimationFrame(rpTick);
  }

  E['rp-play'].addEventListener('click', () => {
    const R = replay; if (!R) return;
    if (!R.playing && R.pos >= R.duration) seek(0);
    play(!R.playing);
  });
  E['rp-seek'].addEventListener('input', () => { if (replay) seek(replay.duration * (parseInt(E['rp-seek'].value, 10) || 0) / 1000); });
  E['rp-speed'].addEventListener('change', () => { if (replay) { replay.speed = parseFloat(E['rp-speed'].value) || 1; animSpeed = replay.speed; } });

  // ------------------------------------------------------------------ zamanlayıcı ve başlangıç
  setInterval(() => { renderIdle(); renderNow(); }, 500);
  // pencere simge durumundayken VDS'ten ekran istenmez; yeniden görününce hemen tazelenir
  function sendVisible() {
    if (state.mode !== 'live' || !state.page) return;
    const hidden = document.hidden;
    post('/api/visible', { page: state.page, hidden }).catch(() => { if (!hidden && !document.hidden) setTimeout(sendVisible, 1000); });
  }
  document.addEventListener('visibilitychange', () => { sendVisible(); if (!document.hidden) requestDraw(); });
  resize();
  applyHeader(); renderChips(); renderControl(); renderRec(); renderEmpty();
  connect();
})();
