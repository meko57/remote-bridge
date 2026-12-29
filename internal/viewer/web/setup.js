// VdsBridge kurulum ve ayarlar sayfası. Tüm metinler textContent ile yazılır (innerHTML yok);
// sayfa CSP ile satır içi betik/stil kullanmaz. Yapılan her işlem sunucudaki bir /api/panel/<işlem> çağrısıdır.
'use strict';
(() => {
  const $ = (id) => document.getElementById(id);
  let S = null;                 // son durum belgesi
  let agent = 'claude-code';    // seçili Claude/ajan sekmesi
  let skipInstall = false;      // "Kurmadan kullan"
  const results = new Map();    // sunucu adı -> {ok, text}
  const askRemove = new Set();  // silme onayı bekleyen sunucular
  let installed = null;         // bu oturumda yapılan kurulumun sonucu

  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }
  function btn(label, cls, onClick) {
    const b = el('button', 'btn ' + cls, label);
    b.type = 'button';
    b.addEventListener('click', onClick);
    return b;
  }
  let toastTimer = 0;
  function toast(msg, bad) {
    const t = $('toast');
    t.textContent = msg; t.className = 'toast' + (bad ? ' bad' : ''); t.hidden = false;
    clearTimeout(toastTimer); toastTimer = setTimeout(() => { t.hidden = true; }, 5000);
  }
  function setMsg(id, text, kind) { const n = $(id); n.textContent = text || ''; n.className = 'msg' + (kind ? ' ' + kind : ''); }
  async function api(op, body) {
    const r = await fetch('/api/panel/' + op, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Viewer': '1' }, body: JSON.stringify(body || {}) });
    const text = await r.text();
    let data = null;
    try { data = JSON.parse(text); } catch (_) { /* düz metin */ }
    if (!r.ok) throw new Error((data && data.error) || text.trim() || ('HTTP ' + r.status));
    return data;
  }
  async function load() {
    const r = await fetch('/api/panel/state', { cache: 'no-store' });
    if (!r.ok) throw new Error('durum okunamadı (HTTP ' + r.status + ')');
    S = await r.json();
    render();
  }
  async function busy(button, fn) {
    button.disabled = true;
    try { return await fn(); } finally { button.disabled = false; }
  }

  // ------------------------------------------------------------------ çizim
  function render() {
    document.body.classList.remove('booting');
    $('ver').textContent = 'v' + S.version;
    const hasServers = S.servers.length > 0;
    $('back').hidden = !hasServers;

    // başlık
    const hero = $('hero');
    if (!S.installed && !skipInstall) {
      hero.hidden = false;
      $('hero-title').textContent = updating() ? 'VdsBridge güncellemesi' : 'VdsBridge kurulumu';
      $('hero-text').textContent = updating()
        ? 'Bu sürümü kurulu olanın üzerine kurabilirsiniz. Eşleşmeleriniz korunur.'
        : 'Claude\'un VDS\'inizi uçtan uca şifreli bir kanalla yönetebilmesi için üç adım: kurun, VDS ile eşleşin, Claude\'a bağlayın.';
    } else {
      hero.hidden = true;
    }

    renderInstall();
    renderServers();
    renderClaude();
    renderGate();
    renderRecs();
    $('card-remove').hidden = !S.has_install;
    $('foot-text').textContent = 'Eşleşmeler ve ayarlar: ' + S.home;
  }

  // a copy was already there before this window; not the one it has just installed itself
  function updating() { return S.has_install && !installed; }

  function renderInstall() {
    const card = $('card-install');
    card.hidden = S.installed ? false : skipInstall;
    card.classList.toggle('focus', !S.installed && !installed);
    $('install-dir').textContent = S.install_dir;
    const done = S.installed || !!installed;
    $('step-install').className = 'step' + (done ? ' done' : '');
    $('step-install').textContent = done ? '✓' : '1';
    const badge = $('badge-install');
    badge.className = 'badge' + (done ? ' ok' : '');
    badge.textContent = done ? 'kurulu' : (S.has_install ? 'kurulu kopya var' : 'kurulu değil');
    $('h-install').textContent = S.installed ? 'Kurulum' : (updating() ? 'Güncelle' : 'Kur');
    $('install-text').textContent = S.installed
      ? 'VdsBridge bu bilgisayarda kurulu: ' + S.exe
      : 'Şu an indirdiğiniz dosyadan çalışıyorsunuz (' + S.exe + ').';
    $('install-list').hidden = S.installed;
    $('install-opts').hidden = S.installed || !!installed;
    $('btn-install').hidden = S.installed || !!installed;
    $('btn-install').textContent = S.has_install ? 'Güncelle' : 'Kur';
    $('btn-skip').hidden = S.installed || !!installed;
    $('install-done').hidden = !installed;
    const log = $('install-log');
    log.hidden = !installed;
    if (installed) log.textContent = installed.log.join('\n');
  }

  function renderServers() {
    const ul = $('servers');
    ul.replaceChildren();
    $('servers-empty').hidden = S.servers.length > 0;
    const done = S.servers.length > 0;
    $('step-servers').className = 'step' + (done ? ' done' : '');
    $('step-servers').textContent = done ? '✓' : '2';
    const badge = $('badge-servers');
    badge.textContent = done ? S.servers.length + ' VDS eşleşmiş' : 'eşleşme yok';
    badge.className = 'badge' + (done ? ' ok' : '');
    $('vds-cmd').textContent = S.vds_command;
    for (const sv of S.servers) {
      const li = el('li');
      const name = el('div', 'sv-name');
      name.append(el('span', null, sv.name));
      if (sv.watching) name.append(el('span', 'tag on', 'izleniyor'));
      if (sv.default && S.servers.length > 1) name.append(el('span', 'tag', 'varsayılan'));
      if (sv.cred_saved) name.append(el('span', 'tag', 'RDP girişi kayıtlı'));
      li.append(name);
      li.append(el('div', 'sv-meta', sv.hosts.join(', ') + ':' + sv.port + (sv.added ? '  ·  ' + sv.added.slice(0, 10) : '')));
      const b = el('div', 'sv-btns');
      if (askRemove.has(sv.name)) {
        b.append(el('span', 'msg', 'Bu PC\'den silinsin mi?'));
        b.append(btn('Sil', 'danger small', async (e) => {
          await busy(e.currentTarget, async () => {
            try { await api('remove', { name: sv.name }); askRemove.delete(sv.name); results.delete(sv.name); await load(); toast(sv.name + ' silindi. VDS\'te yetkiyi kaldırmak için: vdsagent revoke ' + sv.name); }
            catch (err) { toast(err.message, true); }
          });
        }));
        b.append(btn('Vazgeç', 'ghost small', () => { askRemove.delete(sv.name); render(); }));
      } else {
        b.append(btn('Sına', 'ghost small', async (e) => {
          results.set(sv.name, { text: 'Bağlanılıyor…' }); render();
          try { const r = await api('test', { name: sv.name }); results.set(sv.name, { ok: true, text: r.lines.join('\n') }); }
          catch (err) { results.set(sv.name, { ok: false, text: err.message }); }
          render();
        }));
        if (!sv.watching) b.append(btn('İzle', 'ghost small', async (e) => {
          await busy(e.currentTarget, async () => { try { await api('watch', { name: sv.name }); await load(); toast(sv.name + ' canlı izlemede.'); } catch (err) { toast(err.message, true); } });
        }));
        if (!sv.default && S.servers.length > 1) b.append(btn('Varsayılan yap', 'ghost small', async (e) => {
          await busy(e.currentTarget, async () => { try { await api('default', { name: sv.name }); await load(); } catch (err) { toast(err.message, true); } });
        }));
        const rdp = btn('RDP girişi', 'ghost small', async (e) => {
          await busy(e.currentTarget, async () => {
            try {
              await api('mstsc', { name: sv.name });
              results.set(sv.name, { ok: true, text: 'Uzak Masaüstü penceresi açıldı. Kullanıcı adı ve parolanızı orada girip "Kimlik bilgilerimi anımsa"yı işaretleyin; parola VdsBridge\'e uğramaz. Oturum kapalıyken Claude, VDS\'e bu kayıtla yeniden giriş yapabilir.' });
              render();
            } catch (err) { toast(err.message, true); }
          });
        });
        rdp.title = 'Windows\'un kendi Uzak Masaüstü penceresini açar; kimlik bilgisini orada kaydedersiniz';
        b.append(rdp);
        b.append(btn('Sil', 'ghost small', () => { askRemove.add(sv.name); render(); }));
      }
      li.append(b);
      const r = results.get(sv.name);
      if (r) li.append(el('div', 'sv-result' + (r.ok === true ? ' ok' : r.ok === false ? ' bad' : ''), r.text));
      ul.append(li);
    }
  }

  function renderClaude() {
    const agents = S.claude.agents;
    const tabs = $('agent-tabs');
    tabs.replaceChildren();
    for (const a of agents) {
      const t = el('button', 'tab', a.title);
      t.type = 'button'; t.setAttribute('role', 'tab'); t.setAttribute('aria-selected', String(a.id === agent));
      t.addEventListener('click', () => { agent = a.id; $('claude-confirm').hidden = true; renderClaude(); });
      tabs.append(t);
    }
    const cur = agents.find((a) => a.id === agent) || agents[0];
    $('agent-note').textContent = cur.note;
    $('agent-text').textContent = cur.text;
    const code = cur.id === 'claude-code';
    $('claude-add').hidden = !code || !S.claude.found;
    // no button without the program: do not talk about one
    if (code && !S.claude.found) $('agent-note').textContent = '"claude" komutu bu bilgisayarda bulunamadı. Claude Code\'u kurduktan sonra bu komutu bir terminalde bir kez çalıştırın.';
    $('claude-cmd').textContent = S.claude.command;
    $('skill-path').textContent = S.skill.path;
    const st = { missing: 'kurulu değil', current: 'kurulu ve güncel', different: 'farklı bir sürüm var' }[S.skill.state] || '';
    setMsg('skill-state', st, S.skill.state === 'current' ? 'ok' : '');
    $('btn-skill').textContent = S.skill.state === 'current' ? 'Yeniden yaz' : 'Beceri dosyasını kur';
  }

  function renderGate() {
    const g = S.gate;
    const badge = $('badge-gate');
    const b = $('btn-gate');
    $('gate-confirm').hidden = true;
    if (g.env_off) {
      badge.textContent = 'ortam değişkeniyle kapalı'; badge.className = 'badge warn';
      $('gate-text').textContent = 'VDS_GATE ortam değişkeni bu bilgisayarda kilidi devre dışı bırakıyor; ayar ne olursa olsun Claude her zaman VDS\'e bağlanabilir.';
      b.hidden = true; return;
    }
    b.hidden = false;
    if (g.on) {
      badge.textContent = 'açık'; badge.className = 'badge ok';
      $('gate-text').textContent = 'Claude (MCP) yalnızca VdsBridge penceresi açıkken VDS\'e bağlanabilir. Pencereyi kapatınca erişim de kapanır; Durdur düğmesi ise açıkken her an işlemleri keser.';
      b.textContent = 'Kilidi kapat…';
    } else {
      badge.textContent = 'kapalı'; badge.className = 'badge bad';
      $('gate-text').textContent = 'Kilit kapalı: VdsBridge penceresi kapalıyken de Claude VDS\'e bağlanabilir.';
      b.textContent = 'Kilidi aç';
    }
  }

  function renderRecs() {
    const ul = $('recs');
    ul.replaceChildren();
    $('card-recs').hidden = S.recordings.length === 0;
    for (const r of S.recordings) {
      const li = el('li');
      li.append(el('div', 'sv-name', r.profile || r.dir));
      li.append(el('div', 'sv-meta', (r.host || '') + (r.started ? '  ·  ' + r.started.replace('T', ' ').slice(0, 16) : '')));
      const b = el('div', 'sv-btns');
      b.append(btn('Oynat', 'ghost small', async (e) => {
        await busy(e.currentTarget, async () => { try { await api('replay', { dir: r.dir }); } catch (err) { toast(err.message, true); } });
      }));
      li.append(b);
      ul.append(li);
    }
  }

  // ------------------------------------------------------------------ olaylar
  document.addEventListener('click', async (e) => {
    const c = e.target.closest('[data-copy]');
    if (!c) return;
    const src = $(c.dataset.copy);
    try { await navigator.clipboard.writeText(src.textContent); const old = c.textContent; c.textContent = 'Kopyalandı'; setTimeout(() => { c.textContent = old; }, 1400); }
    catch (_) { const r = document.createRange(); r.selectNodeContents(src); const s = getSelection(); s.removeAllRanges(); s.addRange(r); toast('Kopyalanamadı; metin seçildi, Ctrl+C ile kopyalayın.', true); }
  });

  $('btn-install').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    try {
      installed = await api('install', { menu: $('opt-menu').checked, desktop: $('opt-desktop').checked,register: $('opt-register').checked });
      await load();
    } catch (err) { toast('Kurulamadı: ' + err.message, true); }
  }));
  $('btn-skip').addEventListener('click', () => { skipInstall = true; render(); });
  $('btn-launch').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    try { await api('launch-installed'); $('install-done').textContent = 'Kurulu uygulama açılıyor; bu pencere kapanacak…'; }
    catch (err) { toast(err.message, true); }
  }));

  $('btn-pair').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    const code = $('pair-code').value.trim();
    if (!code) { setMsg('pair-msg', 'Önce VDS\'in verdiği vdsb1.… dizesini yapıştırın.', 'bad'); return; }
    setMsg('pair-msg', 'Eşleştiriliyor…');
    try {
      const p = await api('pair', { code, name: $('pair-name').value.trim(), rdp_host: $('pair-rdp').value.trim() });
      $('pair-code').value = ''; $('pair-name').value = ''; $('pair-rdp').value = '';
      setMsg('pair-msg', 'Eşleşildi: ' + p.name + '. Özel anahtar yalnızca bu PC\'de, DPAPI ile korunarak durur.', 'ok');
      await load();
    } catch (err) { setMsg('pair-msg', err.message, 'bad'); }
  }));

  $('btn-claude-add').addEventListener('click', () => { $('claude-confirm').hidden = false; });
  $('btn-claude-no').addEventListener('click', () => { $('claude-confirm').hidden = true; });
  $('btn-claude-yes').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    try {
      const r = await api('claude-add', {});
      $('claude-confirm').hidden = true;
      setMsg('claude-msg', 'Eklendi. Claude Code\'u yeniden başlatın; /mcp ile vdsbridge görünmeli.' + (r.output ? ' (' + r.output + ')' : ''), 'ok');
    } catch (err) { $('claude-confirm').hidden = true; setMsg('claude-msg', err.message, 'bad'); }
  }));

  async function installSkill(force) {
    try {
      const r = await api('skill-install', { force });
      if (r.needs_confirm) { $('skill-confirm').hidden = false; return; }
      $('skill-confirm').hidden = true;
      await load();
      toast('Beceri dosyası kuruldu.');
    } catch (err) { toast(err.message, true); }
  }
  $('btn-skill').addEventListener('click', (e) => busy(e.currentTarget, () => installSkill(false)));
  $('btn-skill-yes').addEventListener('click', (e) => busy(e.currentTarget, () => installSkill(true)));
  $('btn-skill-no').addEventListener('click', () => { $('skill-confirm').hidden = true; });

  $('btn-gate').addEventListener('click', async (e) => {
    if (S.gate.on) { $('gate-confirm').hidden = false; return; }
    await busy(e.currentTarget, async () => { try { await api('gate', { on: true }); await load(); } catch (err) { toast(err.message, true); } });
  });
  $('btn-gate-no').addEventListener('click', () => { $('gate-confirm').hidden = true; });
  $('btn-gate-yes').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    try { await api('gate', { on: false }); await load(); } catch (err) { toast(err.message, true); }
  }));

  $('btn-remove').addEventListener('click', () => {
    $('remove-text').textContent = $('opt-purge').checked
      ? 'VdsBridge kaldırılacak ve eşleşmeler ile özel anahtarlar SİLİNECEK (geri alınamaz). Devam edilsin mi?'
      : 'VdsBridge kaldırılacak; eşleşmeleriniz korunur (yeniden kurarsanız çalışmaya devam eder). Devam edilsin mi?';
    $('remove-confirm').hidden = false;
  });
  $('btn-remove-no').addEventListener('click', () => { $('remove-confirm').hidden = true; });
  $('btn-remove-yes').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    try {
      const r = await api('uninstall', { purge: $('opt-purge').checked });
      $('remove-confirm').replaceChildren(el('p', null, 'VdsBridge kaldırıldı. Claude\'a eklediyseniz ayrıca kaldırın: claude mcp remove vdsbridge. Bu pencere kapanıyor…'));
      if (r && r.log) $('remove-confirm').append(el('pre', null, r.log.join('\n')));
    } catch (err) { toast('Kaldırılamadı: ' + err.message, true); }
  }));

  // sayfa açıkken uygulamanın kapanmaması için kalp atışı akışı
  const es = new EventSource('/api/panel/events');
  es.onerror = () => { /* sunucu kapandı ya da yeniden bağlanıyor */ };

  load().catch((err) => { document.body.classList.remove('booting'); toast(err.message, true); });
})();
