"""Uygulama penceresinin (Edge) islemci ve bellek kullanimini olcer: sahte bir VDS'e (tests/fakevds) bagli
gercek vdsctl.exe, ekranda gorunmeyen (headless) ayri bir Edge profiliyle acilir. Kullanicinin
penceresine, profiline ve ayarlarina dokunmaz; her sey gecici klasordedir.

Kullanim: python -I -X utf8 tests/perf/window.py <vdsctl.exe> <fakevds.exe> [sn] [ek Edge secenekleri...]
"""
import concurrent.futures, ctypes, ctypes.wintypes as W, os, re, shutil, subprocess, sys, tempfile, time

exe, fake = os.path.abspath(sys.argv[1]), os.path.abspath(sys.argv[2])
secs = float(sys.argv[3]) if len(sys.argv) > 3 else 15
extra = sys.argv[4:]
settle = float(os.environ.get("VB_SETTLE", "9"))
# pencereyi acan secenekler kaynaktan okunur, boylece olculen pencere kullanicinin gordugudur
src = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "../../internal/viewer/launch.go"), encoding="utf-8").read()
BASE = [a for a in re.findall(r'"(--[^"]+)"', src) if not a.startswith(("--app=", "--user-data-dir="))]
edge = next(p for p in (os.path.join(os.environ[b], r"Microsoft\Edge\Application\msedge.exe")
                        for b in ("ProgramFiles(x86)", "ProgramFiles")) if os.path.exists(p))
k32, psapi = ctypes.WinDLL("kernel32"), ctypes.WinDLL("psapi")
k32.OpenProcess.restype = W.HANDLE


class Mem(ctypes.Structure):
    _fields_ = [("cb", W.DWORD), ("f", W.DWORD)] + [(n, ctypes.c_size_t) for n in
                ("pws", "ws", "a", "b", "c", "d", "pf", "ppf", "priv", "privws")] + [("sh", ctypes.c_ulonglong)]


def usage(pid):
    h = k32.OpenProcess(0x0410, False, pid)
    if not h:
        return 0, 0
    t = [W.FILETIME() for _ in range(4)]
    k32.GetProcessTimes(W.HANDLE(h), *map(ctypes.byref, t))
    m = Mem(); m.cb = ctypes.sizeof(m)
    psapi.GetProcessMemoryInfo(W.HANDLE(h), ctypes.byref(m), m.cb)
    k32.CloseHandle(W.HANDLE(h))
    return sum((x.dwHighDateTime << 32 | x.dwLowDateTime) / 1e7 for x in t[2:]), m.privws / 2**20


def procs(marker):  # {pid: tur}
    out = subprocess.run(["powershell.exe", "-NoProfile", "-Command",
                          "Get-CimInstance Win32_Process -Filter \"Name='msedge.exe'\" | ? { $_.CommandLine -like '*%s*' } | %% { \"$($_.ProcessId) $(if ($_.CommandLine -match '--type=([a-z-]+)') { $Matches[1] } else { 'ana' })\" }" % marker],
                         capture_output=True, text=True).stdout
    return {int(a): b for a, b in (x.split() for x in out.splitlines() if x.strip())}


def run(scene, args):
    root = tempfile.mkdtemp(prefix="vb-win-")
    fv = app = ed = None
    try:
        fv = subprocess.Popen([fake, "-dir", os.path.join(root, "f")] + args, stdout=subprocess.PIPE, text=True, encoding="utf-8")
        for line in fv.stdout:
            if line.startswith("profil:"):
                break
        env = dict(os.environ, VDSBRIDGE_CLIENT_HOME=os.path.join(root, "f", "client"), VDSBRIDGE_URL_FILE=os.path.join(root, "url"))
        app = subprocess.Popen([exe], env=env)
        url = ""
        while not url:
            time.sleep(0.1)
            if os.path.exists(env["VDSBRIDGE_URL_FILE"]):
                url = open(env["VDSBRIDGE_URL_FILE"]).read()
        url = url.replace("&p=setup", "")
        prof = os.path.join(root, "edge-profile")
        ed = subprocess.Popen([edge, "--headless=new", "--app=" + url, "--user-data-dir=" + prof] + BASE + extra,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        time.sleep(settle)  # yeni profille acilan Edge'in kendi baslangic isleri gecsin
        ps = procs(os.path.basename(root))
        before, a0 = {p: usage(p)[0] for p in ps}, usage(app.pid)[0]
        time.sleep(secs)
        us, ap = {p: usage(p) for p in ps}, usage(app.pid)
        kinds = {}
        for p, k in ps.items():
            kinds[k] = kinds.get(k, 0) + 100 * (us[p][0] - before[p]) / secs
        split = "  ".join("%s %.1f" % kv for kv in sorted(kinds.items(), key=lambda kv: -kv[1]) if kv[1] >= 0.5)
        return "%-22s Edge: islemci %%%5.1f  bellek %5.0f MB (%d surec)   vdsctl: islemci %%%4.1f  bellek %4.1f MB   [%s]" % (
            scene, sum(kinds.values()), sum(u[1] for u in us.values()), len(ps), 100 * (ap[0] - a0) / secs, ap[1], split)
    finally:
        for p in (ed, app, fv):
            if p:
                subprocess.run(["taskkill", "/T", "/F", "/PID", str(p.pid)], capture_output=True)
        for _ in range(20):
            shutil.rmtree(root, ignore_errors=True)
            if not os.path.exists(root):
                break
            time.sleep(0.3)


only = os.environ.get("VB_SCENES", "")  # "bosta" gibi: yalnizca adi bununla baslayanlar
for s, a in (("bosta", ["-no-script"]), ("Claude calisirken", ["-gap", "700ms", "-rest", "0s"]), ("uzun komut surerken", ["-long"])):
    if s.startswith(only):
        print(run(s, a), flush=True)
