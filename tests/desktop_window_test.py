"""Masaüstü araçları testi: yalnızca bu betiğin açtığı küçük tkinter penceresi hedeflenir.

* Her fare/klavye eyleminden önce ön plandaki pencerenin BU pencere olduğu Win32 ile denetlenir;
  değilse eylem gönderilmez ve test "atlandı" (çıkış kodu 3) ile biter.
* Pano, başka pencereler ve başka uygulamalar kullanılmaz.
* Tam ekran görüntüsü yalnızca 64 piksellik küçük bir resim olarak alınır (yalnızca koordinat
  bilgisi için, atılır); diske yalnızca kendi pencerenin çevresindeki bölge yazılır.
* Doğruluk kaynağı, tk'nin kendi olay geri çağırımlarıdır (araçların "başardım" demesi değil).

Kullanım: python -I tests/desktop_window_test.py <vdsctl.exe> <çıktı-klasörü>
Ortam: VDSBRIDGE_CLIENT_HOME eşleşmiş istemci klasörü (smoke.ps1 hazırlar).
Çıkış: 0 geçti, 1 başarısız, 3 atlandı.
"""
import base64
import ctypes
import json
import math
import os
import queue
import re
import sys
import threading
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mcp_conformance as mc  # noqa: E402

TITLE = "VdsBridge-Test-Penceresi-%d" % os.getpid()
user32 = ctypes.windll.user32

try:
    ctypes.windll.user32.SetProcessDpiAwarenessContext(ctypes.c_void_p(-4))
except Exception:
    try:
        ctypes.windll.shcore.SetProcessDpiAwareness(2)
    except Exception:
        pass

import tkinter as tk  # noqa: E402

ev = {"clicks": 0, "double": 0, "right": 0, "press": None, "release": None, "wheel": [], "enter": 0}
ui_q = queue.Queue()


def build():
    root = tk.Tk()
    root.title(TITLE)
    root.geometry("560x360+260+160")
    root.attributes("-topmost", True)
    var = tk.StringVar()
    btn = tk.Button(root, text="TIKLA", font=("Segoe UI", 16), command=lambda: ev.__setitem__("clicks", ev["clicks"] + 1))
    btn.pack(pady=8, ipadx=20, ipady=6)
    ent = tk.Entry(root, textvariable=var, font=("Segoe UI", 14), width=36)
    ent.pack(pady=6)
    ent.bind("<Return>", lambda e: ev.__setitem__("enter", ev["enter"] + 1))
    cv = tk.Canvas(root, width=500, height=170, bg="#ddeeff", highlightthickness=1)
    cv.pack(pady=6)
    cv.bind("<ButtonPress-1>", lambda e: ev.__setitem__("press", (e.x_root, e.y_root)))
    cv.bind("<ButtonRelease-1>", lambda e: ev.__setitem__("release", (e.x_root, e.y_root)))
    cv.bind("<Double-Button-1>", lambda e: ev.__setitem__("double", ev["double"] + 1))
    cv.bind("<Button-3>", lambda e: ev.__setitem__("right", ev["right"] + 1))
    cv.bind("<MouseWheel>", lambda e: ev["wheel"].append(e.delta))
    return root, btn, ent, cv, var


def pump(root):
    try:
        while True:
            fn, box, done = ui_q.get_nowait()
            try:
                box.append(fn())
            except Exception as ex:  # noqa: BLE001
                box.append(ex)
            done.set()
    except queue.Empty:
        pass
    root.after(20, pump, root)


def ui(fn):
    box, done = [], threading.Event()
    ui_q.put((fn, box, done))
    done.wait(10)
    if isinstance(box[0], Exception):
        raise box[0]
    return box[0]


def center(w):
    return (w.winfo_rootx() + w.winfo_width() // 2, w.winfo_rooty() + w.winfo_height() // 2)


def is_foreground(root):
    fg = user32.GetForegroundWindow()
    mine = user32.GetAncestor(root.winfo_id(), 2)  # GA_ROOT
    return bool(fg) and fg == mine


def parse_meta(text):
    m = re.search(r"captured area (\d+)x(\d+) real px at (-?\d+),(-?\d+), scale ([0-9.]+)", text)
    if not m:
        raise RuntimeError("görüntü bilgisi ayrıştırılamadı: " + text[:200])
    return dict(w=int(m[1]), h=int(m[2]), left=int(m[3]), top=int(m[4]), scale=float(m[5]))


def save_image(resp, path):
    for c in resp["result"]["content"]:
        if c.get("type") == "image":
            with open(path, "wb") as fh:
                fh.write(base64.b64decode(c["data"]))
            return True
    return False


def worker(root, btn, ent, cv, var, exe, outdir, result):
    try:
        result["code"] = drive(root, btn, ent, cv, var, exe, outdir)
    except Exception as ex:  # noqa: BLE001
        import traceback
        traceback.print_exc()
        mc.check("beklenmeyen istisna yok", False, repr(ex))
        result["code"] = 1
    finally:
        ui(lambda: root.quit())


def drive(root, btn, ent, cv, var, exe, outdir):
    time.sleep(0.6)
    ui(lambda: (root.lift(), root.attributes("-topmost", True), root.focus_force(), root.update()))
    time.sleep(0.6)
    if not ui(lambda: is_foreground(root)):
        print("ATLANDI: test penceresi öne alınamadı (başka bir pencerede çalışıyor olabilirsiniz); girdi gönderilmedi.")
        return 3

    env = dict(os.environ, VDS_AUTO_WAKE="0")
    c = mc.Client(exe, outdir, env)
    try:
        c.request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "desk", "version": "1"}})
        c.notify("notifications/initialized")

        def guard():
            ok = ui(lambda: is_foreground(root))
            if not ok:
                raise RuntimeError("ön plan değişti: güvenlik için girdi gönderilmedi")

        def imgxy(w):
            rx, ry = ui(lambda: center(w))
            return round((rx - meta["left"]) * meta["scale"]), round((ry - meta["top"]) * meta["scale"])

        # 1) yalnızca koordinat bilgisi için 64 px'lik küçük resim (atılır)
        r = c.call("vds_screenshot", {"max_edge": 256, "format": "jpeg"})
        t = mc.text_of(r)
        meta = parse_meta(t)
        mc.check("küçük tam ekran görüntüsü alındı, meta var", "image" in [x.get("type") for x in r["result"]["content"]], t[:200])

        # 2) pencerenin çevresindeki bölge (kenar payı bırakılır)
        x0, y0, w0, h0 = ui(lambda: (root.winfo_rootx(), root.winfo_rooty(), root.winfo_width(), root.winfo_height()))
        pad = 80   # küçük resmin yuvarlama hatasını (~8 gerçek px) karşılar
        s = meta["scale"]
        tw, th = meta["w"] * s, meta["h"] * s       # küçük resmin piksel boyutu
        rx0, ry0 = max(0, math.floor((x0 - pad - meta["left"]) * s)), max(0, math.floor((y0 - pad - meta["top"]) * s))
        rw = min(math.ceil((w0 + 2 * pad) * s) + 1, math.floor(tw) - rx0)
        rh = min(math.ceil((h0 + 2 * pad) * s) + 1, math.floor(th) - ry0)
        # max_edge açıkça verilir: sunucu son max_edge'i (256) hatırlar ve bölge de küçülürdü
        r = c.call("vds_screenshot", {"region": [rx0, ry0, rw, rh], "max_edge": 1568})
        t = mc.text_of(r)
        if r["result"].get("isError"):
            mc.check("bölge görüntüsü", False, t)
            return 1
        meta = parse_meta(t)
        os.makedirs(outdir, exist_ok=True)
        mc.check("bölge görüntüsü kaydedildi", save_image(r, os.path.join(outdir, "bolge-once.png")), t[:200])
        mc.check("bölge ölçeği 1 (yakınlaştırılmış, tam detay)", abs(meta["scale"] - 1.0) < 0.01, meta)

        # 3) düğme tıklaması
        guard()
        bx, by = imgxy(btn)
        r = c.call("vds_click", {"x": bx, "y": by, "screenshot": False})
        time.sleep(0.4)
        mc.check("vds_click: düğme tıklaması tk'de görüldü", ev["clicks"] == 1, (ev["clicks"], mc.text_of(r)))

        # 4) metin kutusu + Unicode yazı
        guard()
        ex_, ey_ = imgxy(ent)
        c.call("vds_click", {"x": ex_, "y": ey_, "screenshot": False})
        time.sleep(0.3)
        guard()
        typed = "Merhaba Çağrı ğüşıöç € 日本"
        r = c.call("vds_type", {"text": typed, "screenshot": False})
        time.sleep(0.5)
        got = ui(lambda: var.get())
        mc.check("vds_type: Unicode metin tk'de aynen göründü", got == typed, repr(got))

        guard()
        c.call("vds_key", {"keys": "ctrl+a backspace", "screenshot": False})
        time.sleep(0.4)
        mc.check("vds_key: ctrl+a + backspace metni sildi", ui(lambda: var.get()) == "", repr(ui(lambda: var.get())))
        guard()
        c.call("vds_type", {"text": "abc", "screenshot": False})
        c.call("vds_key", {"keys": "enter", "screenshot": False})
        time.sleep(0.4)
        mc.check("vds_key enter: <Return> olayı tetiklendi", ev["enter"] == 1 and ui(lambda: var.get()) == "abc", (ev["enter"], ui(lambda: var.get())))
        guard()
        c.call("vds_type", {"text": "ab\tc", "screenshot": False})  # sekme: odak değişir, sorun değil

        # 5) tuval: çift tık, sağ tık, sürükleme, kaydırma
        guard()
        cx, cy = imgxy(cv)
        c.call("vds_click", {"x": cx, "y": cy, "clicks": 2, "screenshot": False})
        time.sleep(0.4)
        mc.check("vds_click clicks=2: çift tık", ev["double"] >= 1, ev["double"])
        guard()
        c.call("vds_click", {"x": cx, "y": cy, "button": "right", "screenshot": False})
        time.sleep(0.4)
        mc.check("vds_click button=right: sağ tık", ev["right"] == 1, ev["right"])

        guard()
        sc = meta["scale"]   # ofsetler gerçek piksel; görüntü pikseline çevrilir
        x1, y1, x2, y2 = cx - round(120 * sc), cy - round(40 * sc), cx + round(100 * sc), cy + round(40 * sc)
        r = c.call("vds_drag", {"x": x1, "y": y1, "x2": x2, "y2": y2, "screenshot": False})
        time.sleep(0.5)
        ok = False
        if ev["press"] and ev["release"]:
            dx1 = abs(ev["press"][0] - (meta["left"] + x1 / meta["scale"])) + abs(ev["press"][1] - (meta["top"] + y1 / meta["scale"]))
            dx2 = abs(ev["release"][0] - (meta["left"] + x2 / meta["scale"])) + abs(ev["release"][1] - (meta["top"] + y2 / meta["scale"]))
            ok = dx1 <= 6 and dx2 <= 6
        mc.check("vds_drag: basma/bırakma noktaları beklenen gerçek piksellerde (±3 px)", ok, (ev["press"], ev["release"], mc.text_of(r)[:120]))

        guard()
        c.call("vds_scroll", {"x": cx, "y": cy, "direction": "down", "amount": 2, "screenshot": False})
        time.sleep(0.4)
        mc.check("vds_scroll down: tekerlek olayları, negatif delta", len(ev["wheel"]) >= 1 and all(d < 0 for d in ev["wheel"]), ev["wheel"])

        # 6) pencere listesi: yalnızca kendi pencerem raporlanır
        r = c.call("vds_windows", {})
        line = [l for l in mc.text_of(r).splitlines() if TITLE in l]
        mc.check("vds_windows: test penceresi listede ve ön planda", bool(line) and "[foreground]" in line[0], line)
        if line:
            print("    ", line[0])

        # 7) son bölge görüntüsü
        guard()
        r = c.call("vds_screenshot", {"region": [0, 0, int(meta["w"] * meta["scale"]), int(meta["h"] * meta["scale"])], "max_edge": 1568})
        mc.check("bölge görüntüsü (sonrası) kaydedildi", (not r["result"].get("isError")) and save_image(r, os.path.join(outdir, "bolge-sonra.png")), mc.text_of(r)[:200])
    finally:
        c.close()
    return 0 if not mc.FAIL else 1


def main():
    exe, outdir = sys.argv[1], os.path.abspath(sys.argv[2])
    os.makedirs(outdir, exist_ok=True)
    root, btn, ent, cv, var = build()
    result = {"code": 1}
    root.after(50, pump, root)
    threading.Thread(target=worker, args=(root, btn, ent, cv, var, exe, outdir, result), daemon=True).start()
    root.mainloop()
    try:
        root.destroy()
    except Exception:
        pass
    print("\n%d geçti, %d başarısız" % (len(mc.PASS), len(mc.FAIL)))
    if mc.FAIL:
        print("başarısızlar:", ", ".join(mc.FAIL))
    return result["code"]


if __name__ == "__main__":
    sys.exit(main())
