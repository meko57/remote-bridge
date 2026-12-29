"""VdsBridge uygulamasini (pencereli vdsctl.exe) bastan sona dener: kurulum/ayar sayfasinin sunucusu,
eslestirme, kurulum ve kurulu kopyaya gecis (yalnizca stdlib).

Kullanim: python -I -X utf8 tests/app_smoke.py <vdsctl.exe> <eslestirme-dizesi>

Pencere acilmaz: VDSBRIDGE_URL_FILE ortam degiskeni verilince uygulama adresini o dosyaya yazar.
Istemci klasoru, LOCALAPPDATA, APPDATA ve USERPROFILE gecicidir; kurulum kisayolsuz ve kayit defteri
girdisi olmadan yapilir.

Bilerek CAGRILMAYAN islemler: claude-add (gercek Claude ayarini degistirir), uninstall (gercek
masaustu ve kayit defterine bakar), mstsc (pencere acar), kilidi kapatma (Windows sorusu acar).
"""
import hashlib
import http.client
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time

exe, code = os.path.abspath(sys.argv[1]), sys.argv[2]
bad = []


def check(name, ok, detail=""):
    print(("  ok   " if ok else "  FAIL ") + name + ("" if ok else "  -> " + str(detail)[:300]))
    if not ok:
        bad.append(name)
    return ok


root = tempfile.mkdtemp(prefix="vb-app-")
url_file = os.path.join(root, "url.txt")
env = dict(os.environ)
env.pop("VDS_GATE", None)
env.update({"VDSBRIDGE_CLIENT_HOME": os.path.join(root, "client"), "VDSBRIDGE_URL_FILE": url_file,
            "LOCALAPPDATA": os.path.join(root, "local"), "APPDATA": os.path.join(root, "roaming"),
            "USERPROFILE": os.path.join(root, "profile")})
for k in ("LOCALAPPDATA", "APPDATA", "USERPROFILE"):
    os.makedirs(env[k], exist_ok=True)
installed = os.path.join(env["LOCALAPPDATA"], "Programs", "VdsBridge", "vdsctl.exe")


class App:
    """The page's side of one running app window."""

    def __init__(self, timeout=30):
        deadline = time.time() + timeout
        m = None
        while time.time() < deadline and not m:
            time.sleep(0.2)
            try:
                with open(url_file, encoding="utf-8") as f:
                    self.url = f.read()
                m = re.match(r"http://127\.0\.0\.1:(\d+)/\?t=([0-9a-f]{32})(&p=setup)?$", self.url)
            except OSError:
                pass
        if not m:
            raise RuntimeError("uygulama adresini yazmadi")
        self.port, self.token, self.setup = int(m.group(1)), m.group(2), bool(m.group(3))
        self.cookie = ""
        st, hd, _ = self.req("GET", self.url[self.url.index("/?"):])
        self.location = hd.get("location", "")
        self.cookie = hd.get("set-cookie", "").split(";")[0]
        if st != 303 or not self.cookie:
            raise RuntimeError("oturum cerezi alinamadi: %s" % st)

    def req(self, method, path, body=None, headers=None):
        c = http.client.HTTPConnection("127.0.0.1", self.port, timeout=60)
        h = dict(headers or {})
        if self.cookie:
            h["Cookie"] = self.cookie
        c.request(method, path, body=body, headers=h)
        r = c.getresponse()
        data = r.read()
        c.close()
        return r.status, {k.lower(): v for k, v in r.getheaders()}, data

    def op(self, name, args=None):
        st, _, data = self.req("POST", "/api/panel/" + name, json.dumps(args or {}),
                               {"Content-Type": "application/json", "X-Viewer": "1",
                                "Origin": "http://127.0.0.1:%d" % self.port})
        try:
            return st, json.loads(data)
        except ValueError:
            return st, {"raw": data[:200]}

    def state(self):
        st, _, data = self.req("GET", "/api/panel/state")
        if st != 200:
            raise RuntimeError("durum okunamadi: %s %s" % (st, data[:200]))
        return json.loads(data)


def wait_gone(proc, timeout=20):
    try:
        return proc.wait(timeout)
    except subprocess.TimeoutExpired:
        return None


def kill_installed():
    """The relaunched copy is not our child; end it by its (temporary) path."""
    subprocess.run(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                    "Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -eq $env:VB_X } | "
                    "ForEach-Object { Stop-Process -Id $_.ProcessId -Force }"],
                   env=dict(os.environ, VB_X=installed), capture_output=True, timeout=60)


proc = subprocess.Popen([exe], env=env)
second = None
try:
    app = App()
    check("ilk acilis kurulum sayfasina gider", app.setup and app.location == "/setup", (app.url, app.location))

    for path, marker in (("/setup", b"setup.js"), ("/setup.js", b"/api/panel/"), ("/setup.css", b"{")):
        st, hd, body = app.req("GET", path)
        check("GET %s 200" % path, st == 200 and marker in body, st)
    st, hd, body = app.req("GET", "/setup")
    check("kurulum sayfasi siki CSP, satir ici betik ve stil yok",
          "default-src 'none'" in hd.get("content-security-policy", "")
          and not re.search(rb"<script(?![^>]*\bsrc=)|<style|\sstyle=|\son[a-z]+=", body), hd.get("content-security-policy"))

    s = app.state()
    check("durum: kurulu degil, eslesme yok, kilit acik",
          s["installed"] is False and s["has_install"] is False and s["servers"] == [] and s["gate"]["on"] is True, s)
    check("durum: VDS kurulum komutu ve Claude komutu hazir",
          "get-vdsagent.ps1 | iex" in s["vds_command"] and "mcp" in s["claude"]["command"], s["claude"])
    check("durum: skill kurulu degil", s["skill"]["state"] == "missing" and s["skill"]["path"].startswith(env["USERPROFILE"]), s["skill"])

    st, _, _ = app.req("POST", "/api/panel/quit", "{}", {"Content-Type": "application/json", "Origin": "http://127.0.0.1:%d" % app.port})
    check("X-Viewer basligi olmayan islem 403", st == 403, st)
    st, r = app.op("yok-boyle-bir-islem")
    check("bilinmeyen islem reddedilir", st == 400 and "error" in r, r)

    st, r = app.op("pair", {"code": "merhaba", "name": "app"})
    check("eslestirme: vdsb1 olmayan dize reddedilir", st == 400 and "vdsb1." in r.get("error", ""), r)
    # konsoldan kopyalanan dize: basinda eski komut, ortasinda satir sonu
    mid = len(code) // 2
    st, r = app.op("pair", {"code": "  vdsctl pair " + code[:mid] + "\r\n" + code[mid:] + "  ", "name": "app"})
    check("eslestirme: satir sonlu dize calisir", st == 200 and r.get("name") == "app", r)
    s = app.state()
    check("eslesen sunucu varsayilan ve izlenen",
          len(s["servers"]) == 1 and s["servers"][0]["default"] and s["servers"][0]["watching"], s["servers"])

    st, r = app.op("test", {"name": "app"})
    check("baglantiyi dene", st == 200 and "Bağlantı tamam" in " ".join(r.get("lines", [])), r)
    check("izle ve varsayilan yap", app.op("watch", {"name": "app"})[0] == 200 and app.op("default", {"name": "app"})[0] == 200)

    st, r = app.op("replay", {"dir": os.environ.get("WINDIR", r"C:\Windows")})
    check("kayit klasoru disindaki yol oynatilmaz", st == 400, r)

    st, r = app.op("skill-install")
    check("skill kurulur", st == 200 and r.get("needs_confirm") is False and app.state()["skill"]["state"] == "current", r)
    with open(app.state()["skill"]["path"], "a", encoding="utf-8") as f:
        f.write("\nkendi notum\n")
    st, r = app.op("skill-install")
    check("elle degistirilmis skill onaysiz ezilmez",
          r.get("needs_confirm") is True and app.state()["skill"]["state"] == "different", r)
    st, r = app.op("skill-install", {"force": True})
    check("onayla guncellenir", st == 200 and app.state()["skill"]["state"] == "current", r)

    st, r = app.op("install", {"menu": False, "desktop": False, "register": False})
    check("kur: program gecici LOCALAPPDATA'ya kopyalanir", st == 200 and os.path.isfile(installed), r)

    def sha(p):
        with open(p, "rb") as f:
            return hashlib.sha256(f.read()).hexdigest()

    check("kurulu dosya ayni SHA-256", os.path.isfile(installed) and sha(installed) == sha(exe))
    s = app.state()
    check("kurulumdan sonra Claude komutu kurulu kopyayi gosterir",
          s["has_install"] and installed in s["claude"]["command"], s["claude"]["command"])

    os.remove(url_file)
    st, r = app.op("launch-installed")
    check("kurulu uygulamaya gecis istendi", st == 200, r)
    check("kurulum penceresi kapanir", wait_gone(proc) == 0, proc.poll())
    second = App()
    check("kurulu kopya acildi ve canli izlemeyle basladi", not second.setup and second.location == "/", (second.url, second.location))
    s = second.state()
    check("kurulu kopya: installed=true, eslesme duruyor", s["installed"] is True and len(s["servers"]) == 1, s)
    st, hd, body = second.req("GET", "/")
    check("canli izleme sayfasi 200", st == 200 and b"app.js" in body, st)

    st, r = second.op("remove", {"name": "app"})
    check("eslesme kaldirilir", st == 200 and second.state()["servers"] == [], r)

    port = second.port
    st, r = second.op("quit")
    gone = False
    for _ in range(50):
        time.sleep(0.2)
        try:
            c = http.client.HTTPConnection("127.0.0.1", port, timeout=2)
            c.request("GET", "/")
            c.getresponse().read()
            c.close()
        except OSError:
            gone = True
            break
    check("kapat: uygulama sonlanir", st == 200 and gone, r)
except Exception as e:  # noqa: BLE001 - a test script reports whatever went wrong
    check("betik hatasi", False, repr(e))
finally:
    if proc.poll() is None:
        proc.kill()
        proc.wait(10)
    kill_installed()
    for _ in range(20):
        shutil.rmtree(root, ignore_errors=True)
        if not os.path.exists(root):
            break
        time.sleep(0.3)

print("")
if bad:
    print("APP SMOKE: %d basarisiz" % len(bad))
    sys.exit(1)
print("APP SMOKE: hepsi gecti")
