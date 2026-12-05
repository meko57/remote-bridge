"""Canli izleme penceresinin (vdsctl view) yerel sunucusunu ve durdurma dugmesini dener (yalnizca stdlib).

Kullanim: python -I -X utf8 tests/viewer_smoke.py <vdsctl.exe>
Ortam: VDSBRIDGE_CLIENT_HOME, calisan bir ajana eslesmis profili gostermeli (smoke.ps1 bunu ayarlar).
Cikis 0 = hepsi beklendigi gibi.

Bilerek YAPILMAYANLAR: olay akisina (/api/events) abone olunmaz ve kayit acilmaz. Abonelik, goruntuleyicinin
ekran goruntusu almasini baslatir; bu betik gercek bir ajanin gercek ekranina karsi calistigi icin ekran
goruntusu hic istenmez. Canli akis, kayit ve oynatma, sentetik masaustuyle internal/viewer testlerinde
ve tests/fakevds ile dogrulanir.
"""
import http.client
import json
import queue
import re
import subprocess
import sys
import threading
import time

ctl = sys.argv[1]
bad = []


def check(name, ok, detail=""):
    print(("  ok   " if ok else "  FAIL ") + name + ("" if ok else "  -> " + str(detail)))
    if not ok:
        bad.append(name)


def run_ctl(*args, timeout=60):
    p = subprocess.run([ctl, *args], capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout)
    return p.returncode, (p.stdout or "") + (p.stderr or "")


proc = subprocess.Popen([ctl, "view", "--no-open", "--fps", "1"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                        text=True, encoding="utf-8", errors="replace")
lines = queue.Queue()


def pump():
    for ln in proc.stdout:
        lines.put(ln)


threading.Thread(target=pump, daemon=True).start()

try:
    port = token = None
    deadline = time.time() + 20
    seen = []
    while time.time() < deadline and not port:
        try:
            ln = lines.get(timeout=0.5)
        except queue.Empty:
            if proc.poll() is not None:
                break
            continue
        seen.append(ln.rstrip())
        m = re.search(r"http://127\.0\.0\.1:(\d+)/\?t=([0-9a-f]+)", ln)
        if m:
            port, token = int(m.group(1)), m.group(2)
    check("vdsctl view --no-open yerel adresi yazdi (yalniz 127.0.0.1, 128 bit anahtar)", bool(port) and len(token) == 32, " | ".join(seen))
    if not port:
        raise SystemExit(1)

    def req(method, path, headers=None, body=None, host=None):
        c = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
        h = dict(headers or {})
        if host:
            h["Host"] = host
        c.request(method, path, body=body, headers=h)
        r = c.getresponse()
        data = r.read()
        out = (r.status, {k.lower(): v for k, v in r.getheaders()}, data)
        c.close()
        return out

    st, _, _ = req("GET", "/")
    check("anahtarsiz istek 401", st == 401, st)
    st, _, _ = req("GET", "/?t=" + "0" * 32)
    check("yanlis anahtar 403", st == 403, st)
    st, hd, _ = req("GET", "/?t=" + token)
    sc = hd.get("set-cookie", "")
    check("dogru anahtar: HttpOnly + SameSite=Strict cerez, yonlendirme", st == 303 and "HttpOnly" in sc and "SameSite=Strict" in sc, (st, sc))
    cookie = sc.split(";")[0]
    ck = {"Cookie": cookie}

    st, hd, body = req("GET", "/", ck)
    check("sayfa 200, siki CSP", st == 200 and b"app.js" in body and "default-src 'none'" in hd.get("content-security-policy", ""), (st, hd.get("content-security-policy")))
    check("guvenlik basliklari (nosniff, frame DENY, referrer yok)",
          hd.get("x-content-type-options") == "nosniff" and hd.get("x-frame-options") == "DENY" and hd.get("referrer-policy") == "no-referrer", hd)
    for p, want in (("/app.js", 200), ("/app.css", 200), ("/favicon.svg", 200), ("/index.html", 404), ("/web/app.js", 404), ("/x", 404)):
        st, _, _ = req("GET", p, ck)
        check("statik beyaz liste %s -> %d" % (p, want), st == want, st)
    # '..' ile ust klasore cikma: Go yolu temizleyip yonlendirir; yonlendirilen adres de dosya vermemeli
    for p in ("/../go.mod", "/..%2fgo.mod", "/%2e%2e/go.mod", "/web/../../go.mod"):
        st, hd, body = req("GET", p, ck)
        if st in (301, 307, 308) and hd.get("location"):
            st, hd, body = req("GET", hd["location"], ck)
        check("yol gecisi %s dosya vermez" % p, st in (400, 404) and b"module vdsbridge" not in body, st)
    st, _, _ = req("GET", "/", ck, host="evil.example")
    check("yabanci Host 403 (DNS rebinding)", st == 403, st)
    st, _, _ = req("GET", "/api/frame", {})
    check("cerezsiz API 401", st == 401, st)

    pj = json.dumps({"paused": True, "reason": "duman testi"})
    origin = "http://127.0.0.1:%d" % port
    jh = {"Content-Type": "application/json"}
    st, _, _ = req("POST", "/api/pause", {**ck, **jh, "Origin": origin}, pj)
    check("POST X-Viewer basligi olmadan 403", st == 403, st)
    st, _, _ = req("POST", "/api/pause", {**ck, **jh, "X-Viewer": "1", "Origin": "http://evil.example"}, pj)
    check("POST yabanci Origin ile 403", st == 403, st)
    st, _, _ = req("POST", "/api/pause", {**jh, "X-Viewer": "1", "Origin": origin}, pj)
    check("POST cerezsiz 401", st == 401, st)
    code, out = run_ctl("exec", "Write-Output hazir")
    check("henuz durdurulmadi: exec calisir", code == 0 and "hazir" in out, out)

    st, _, body = req("POST", "/api/pause", {**ck, **jh, "X-Viewer": "1", "Origin": origin}, pj)
    check("Durdur dugmesi: ajan duraklatildi", st == 200 and json.loads(body).get("paused") is True, (st, body[:200]))
    code, out = run_ctl("exec", "Write-Output olmamali")
    check("duraklatilmisken exec reddedilir", code != 0 and "olmamali" not in out.replace("Write-Output olmamali", ""), (code, out))
    code, out = run_ctl("ping")
    check("duraklatilmisken ping calisir (izleme ve durum muaf)", code == 0, out)
    code, out = run_ctl("status")
    check("vdsctl status duraklatmayi gosterir", code == 0 and "DURDURULDU" in out, out)
    st, _, body = req("POST", "/api/pause", {**ck, **jh, "X-Viewer": "1", "Origin": origin}, json.dumps({"paused": False}))
    check("Devam et dugmesi: ajan yeniden acildi", st == 200 and json.loads(body).get("paused") is False, (st, body[:200]))
    code, out = run_ctl("exec", "Write-Output tamam")
    check("devam ettikten sonra exec calisir", code == 0 and "tamam" in out, out)
finally:
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(10)
        except subprocess.TimeoutExpired:
            proc.kill()

print("")
if bad:
    print("VIEWER SMOKE: %d basarisiz" % len(bad))
    sys.exit(1)
print("VIEWER SMOKE: hepsi gecti")
