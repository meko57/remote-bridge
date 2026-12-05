"""Bağımsız MCP uyumluluk istemcisi (yalnızca standart kütüphane).

`vdsctl mcp` sürecini başlatır ve stdio üzerinden MCP el sıkışmasını, araç listesini ve
araç çağrılarını MCP şartnamesindeki kurallara göre denetler. Bu, resmi Python `mcp` SDK'sı
DEĞİLDİR; şartnameye göre yazılmış bağımsız bir istemcidir.

Kullanım (smoke.ps1 ortamı hazırlar):
  python -I tests/mcp_conformance.py <vdsctl.exe> <yerel-çalışma-klasörü>
Ortam: VDSBRIDGE_CLIENT_HOME eşleşmiş istemci klasörünü göstermelidir.
Çıkış kodu: 0 = hepsi geçti.
"""
import base64
import hashlib
import json
import os
import queue
import subprocess
import sys
import threading
import time

PASS, FAIL = [], []


def check(name, cond, detail=""):
    (PASS if cond else FAIL).append(name)
    print(("  ok   " if cond else "  FAIL ") + name + ("" if cond or not detail else "  -> " + str(detail)[:300]))
    return cond


class Client:
    def __init__(self, exe, cwd, env):
        self.p = subprocess.Popen([exe, "mcp", "--local-root", cwd], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, cwd=cwd, env=env)
        self.q = queue.Queue()
        self.err = []
        self.next_id = 1
        threading.Thread(target=self._reader, daemon=True).start()
        threading.Thread(target=lambda: [self.err.append(l) for l in self.p.stderr], daemon=True).start()

    def _reader(self):
        for line in self.p.stdout:
            self.q.put(line)
        self.q.put(None)

    def send_raw(self, text):
        self.p.stdin.write(text.encode("utf-8") + b"\n")
        self.p.stdin.flush()

    def send(self, obj):
        self.send_raw(json.dumps(obj, ensure_ascii=False))

    def recv(self, timeout=60):
        line = self.q.get(timeout=timeout)
        if line is None:
            raise EOFError("sunucu stdout'u kapattı; stderr: " + b"".join(self.err).decode("utf-8", "replace")[-500:])
        return json.loads(line)

    def request(self, method, params=None, timeout=60):
        rid = self.next_id
        self.next_id += 1
        msg = {"jsonrpc": "2.0", "id": rid, "method": method}
        if params is not None:
            msg["params"] = params
        self.send(msg)
        while True:
            r = self.recv(timeout)
            if r.get("id") == rid:
                return r
            # istemciye gelen bildirimler/istekler yok sayılır

    def notify(self, method, params=None):
        msg = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            msg["params"] = params
        self.send(msg)

    def call(self, name, args=None, timeout=120):
        return self.request("tools/call", {"name": name, "arguments": args or {}}, timeout)

    def close(self):
        try:
            self.p.stdin.close()
            self.p.wait(timeout=10)
        except Exception:
            self.p.kill()


def text_of(resp):
    res = resp.get("result", {})
    return "\n".join(c.get("text", "") for c in res.get("content", []) if c.get("type") == "text")


def main():
    exe, work = sys.argv[1], os.path.abspath(sys.argv[2])
    os.makedirs(work, exist_ok=True)
    env = dict(os.environ)
    env["VDS_AUTO_WAKE"] = "0"
    c = Client(exe, work, env)
    try:
        run(c, work)
    finally:
        c.close()
    print("\n%d geçti, %d başarısız" % (len(PASS), len(FAIL)))
    if FAIL:
        print("başarısızlar:", ", ".join(FAIL))
    return 1 if FAIL else 0


def run(c, work):
    print("[el sıkışma]")
    r = c.request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                 "clientInfo": {"name": "conformance", "version": "1"}})
    res = r.get("result", {})
    check("initialize: result var, error yok", "result" in r and "error" not in r, r)
    check("initialize: protocolVersion istenenle aynı", res.get("protocolVersion") == "2025-06-18", res.get("protocolVersion"))
    check("initialize: capabilities.tools var", isinstance(res.get("capabilities", {}).get("tools"), dict), res.get("capabilities"))
    si = res.get("serverInfo", {})
    check("initialize: serverInfo name+version", bool(si.get("name")) and bool(si.get("version")), si)
    ins = res.get("instructions", "")
    check("initialize: instructions güvenilmeyen-veri uyarısı içerir", "untrusted" in ins.lower(), ins[:120])
    check("jsonrpc 2.0 ve id eşleşmesi", r.get("jsonrpc") == "2.0" and r.get("id") == 1, r)

    c.notify("notifications/initialized")
    r = c.request("ping")
    check("ping -> boş result", r.get("result") == {} and "error" not in r, r)

    # desteklenmeyen/eski sürüm: sunucu kendi desteklediği bir sürümle yanıt vermeli
    c2 = Client(sys.argv[1], work, dict(os.environ, VDS_AUTO_WAKE="0"))
    try:
        r2 = c2.request("initialize", {"protocolVersion": "1999-01-01", "capabilities": {}, "clientInfo": {"name": "x", "version": "1"}})
        pv = r2.get("result", {}).get("protocolVersion", "")
        check("bilinmeyen sürüm -> sunucu desteklediği sürümü döndürür", pv >= "2024-11-05", r2)
    finally:
        c2.close()

    print("[tools/list]")
    r = c.request("tools/list")
    tools = r.get("result", {}).get("tools", [])
    names = [t.get("name") for t in tools]
    expected = ["vds_servers", "vds_status", "vds_wake", "vds_screenshot", "vds_click", "vds_mouse_move", "vds_drag",
                "vds_scroll", "vds_type", "vds_key", "vds_wait", "vds_windows", "vds_clipboard", "vds_exec", "vds_job",
                "vds_file_list", "vds_file_read", "vds_file_write", "vds_file_upload", "vds_file_download", "vds_file_ops"]
    check("21 araç ve beklenen adlar", sorted(names) == sorted(expected), sorted(set(expected) ^ set(names)))
    check("araç adları benzersiz", len(names) == len(set(names)))
    bad = [t["name"] for t in tools if not (t.get("description") and t.get("inputSchema", {}).get("type") == "object")]
    check("her araçta description + inputSchema(type=object)", not bad, bad)
    bad = [t["name"] for t in tools if t["name"] != "vds_servers" and "server" not in t["inputSchema"].get("properties", {})]
    check("vds_servers dışındaki araçlarda 'server' özelliği", not bad, bad)
    badreq = [t["name"] for t in tools if any(k not in t["inputSchema"].get("properties", {}) for k in t["inputSchema"].get("required", []))]
    check("required alanları properties içinde tanımlı", not badreq, badreq)
    badsch = [t["name"] for t in tools if "$ref" in json.dumps(t["inputSchema"])]
    check("şemalarda $ref yok (istemci uyumluluğu)", not badsch, badsch)

    print("[hata biçimleri]")
    r = c.request("no/such/method")
    check("bilinmeyen yöntem -> -32601", r.get("error", {}).get("code") == -32601, r)
    r = c.call("vds_no_such_tool")
    check("bilinmeyen araç -> JSON-RPC hatası -32602", r.get("error", {}).get("code") == -32602, r)
    c.send_raw("{bozuk json")
    r = c.recv()
    check("bozuk JSON -> -32700, id null", r.get("error", {}).get("code") == -32700 and r.get("id") is None, r)
    r = c.call("vds_exec", {})
    check("eksik zorunlu argüman -> isError sonucu (protokol hatası değil)",
          "result" in r and r["result"].get("isError") is True, r)
    r = c.call("vds_click", {"x": 5, "y": 5})
    check("ekran görüntüsü yokken tıklama reddedilir", r.get("result", {}).get("isError") is True, r)
    r = c.call("vds_file_upload", {"local_path": "C:\\Windows\\System32\\drivers\\etc\\hosts", "remote_path": "C:\\x"})
    check("yerel yol politikası: kök dışı yol reddedilir", r.get("result", {}).get("isError") is True and "outside" in text_of(r).lower(), text_of(r))
    ck = os.path.join(os.environ.get("VDSBRIDGE_CLIENT_HOME", ""), "x")
    r = c.call("vds_file_upload", {"local_path": ck, "remote_path": "C:\\x"})
    check("yerel yol politikası: istemci anahtar klasörü yasak", r.get("result", {}).get("isError") is True, text_of(r))

    print("[araç çağrıları: VDS ile]")
    r = c.call("vds_servers")
    check("vds_servers eşleşmiş sunucuyu listeler", "smoke" in text_of(r), text_of(r))
    r = c.call("vds_status")
    t = text_of(r)
    check("vds_status: ulaşılabilir, sistem bilgisi", "Reachable" in t and "OS:" in t and not r["result"].get("isError"), t[:300])
    check("vds_status: masaüstü yardımcısı satırı", "Desktop helper" in t, t[:300])

    remote = os.path.join(work, "uzak-alan")   # smoke.ps1'de ajan aynı makinede çalışır
    os.makedirs(remote, exist_ok=True)

    r = c.call("vds_exec", {"command": "Write-Output 'Çağrı ğüşıöç € 日本'; $host.Version.Major"})
    t = text_of(r)
    check("vds_exec: Unicode çıktı bozulmaz", "Çağrı ğüşıöç € 日本" in t and "exit_code: 0" in t, t)
    r = c.call("vds_exec", {"command": "exit 7"})
    check("vds_exec: sıfır olmayan çıkış kodu normal sonuçtur", "exit_code: 7" in text_of(r) and not r["result"].get("isError"), text_of(r))
    r = c.call("vds_exec", {"command": "Start-Sleep 20", "timeout_sec": 2})
    check("vds_exec: zaman aşımı isError ve 'TIMED OUT'", r["result"].get("isError") is True and "TIMED OUT" in text_of(r), text_of(r))
    r = c.call("vds_exec", {"command": "echo %OS%", "shell": "cmd"})
    check("vds_exec: cmd kabuğu", "Windows_NT" in text_of(r), text_of(r))
    r = c.call("vds_exec", {"command": "$input | ForEach-Object { $_.ToUpper() }", "stdin": "merhaba"})
    check("vds_exec: stdin", "MERHABA" in text_of(r), text_of(r))

    r = c.call("vds_exec", {"command": "1..3 | ForEach-Object { $_; Start-Sleep -Milliseconds 300 }", "background": True})
    t = text_of(r)
    jid = t.split("job ")[1].split()[0] if "job " in t else ""
    check("vds_exec background: iş kimliği döner", bool(jid), t)
    if jid:
        out = ""
        for _ in range(30):
            time.sleep(0.5)
            out = text_of(c.call("vds_job", {"action": "output", "id": jid}))
            if "state: running" not in out:
                break
        check("vds_job output: tamamlandı ve çıktı var", "exit_code: 0" in out and "3" in out, out)
        check("vds_job list: işi listeler", jid in text_of(c.call("vds_job", {"action": "list"})))

    f = os.path.join(remote, "not.txt")
    body = "satır 1: Çağrı ğüşıöç\nsatır 2: € 日本\n"
    r = c.call("vds_file_write", {"path": f, "content": body})
    check("vds_file_write", not r["result"].get("isError") and "sha256" in text_of(r), text_of(r))
    r = c.call("vds_file_write", {"path": f, "content": "ezme"})
    check("vds_file_write: var olanı ezmez", r["result"].get("isError") is True, text_of(r))
    r = c.call("vds_file_read", {"path": f})
    check("vds_file_read: içerik aynı", body in text_of(r), text_of(r))
    r = c.call("vds_file_list", {"path": remote})
    check("vds_file_list", "not.txt" in text_of(r), text_of(r))
    want = hashlib.sha256(body.encode("utf-8")).hexdigest()
    r = c.call("vds_file_ops", {"op": "hash", "path": f})
    check("vds_file_ops hash = yerel SHA-256", want in text_of(r), text_of(r))

    # PC -> VDS -> PC gidiş dönüş (ikili veri, 3 MiB)
    blob = os.urandom(3 * 1024 * 1024 + 17)
    src = os.path.join(work, "kaynak.bin")
    with open(src, "wb") as fh:
        fh.write(blob)
    dst = os.path.join(remote, "hedef.bin")
    r = c.call("vds_file_upload", {"local_path": src, "remote_path": dst})
    check("vds_file_upload (3 MiB ikili)", not r["result"].get("isError"), text_of(r))
    r = c.call("vds_file_ops", {"op": "hash", "path": dst})
    check("yüklenen dosyanın uzak SHA-256'sı doğru", hashlib.sha256(blob).hexdigest() in text_of(r), text_of(r))
    back = os.path.join(work, "geri.bin")
    r = c.call("vds_file_download", {"remote_path": dst, "local_path": back})
    ok = os.path.exists(back) and open(back, "rb").read() == blob
    check("vds_file_download: bayt bayt aynı", ok and not r["result"].get("isError"), text_of(r))
    r = c.call("vds_file_download", {"remote_path": dst, "local_path": back})
    check("vds_file_download: var olan yerel dosyayı ezmez", r["result"].get("isError") is True, text_of(r))
    r = c.call("vds_file_download", {"remote_path": dst, "local_path": back, "overwrite": True})
    check("vds_file_download overwrite=true", not r["result"].get("isError"), text_of(r))

    # klasör gidiş dönüş
    d = os.path.join(work, "klasor")
    os.makedirs(os.path.join(d, "alt"), exist_ok=True)
    for rel, data in {"a.txt": b"A", os.path.join("alt", "b ç.txt"): "B ç".encode("utf-8")}.items():
        with open(os.path.join(d, rel), "wb") as fh:
            fh.write(data)
    rd = os.path.join(remote, "klasor-uzak")
    r = c.call("vds_file_upload", {"local_path": d, "remote_path": rd})
    check("vds_file_upload (klasör)", not r["result"].get("isError"), text_of(r))
    r = c.call("vds_exec", {"command": "Get-ChildItem -Recurse -File '%s' | ForEach-Object { $_.FullName.Substring(%d) }" % (rd, len(rd) + 1)})
    check("klasör içeriği uzakta doğru", "a.txt" in text_of(r) and "b ç.txt" in text_of(r), text_of(r))
    r = c.call("vds_file_ops", {"op": "delete", "path": rd})
    check("vds_file_ops: boş olmayan klasör recursive olmadan silinmez", r["result"].get("isError") is True, text_of(r))
    r = c.call("vds_file_ops", {"op": "delete", "path": rd, "recursive": True})
    check("vds_file_ops delete recursive", not r["result"].get("isError"), text_of(r))
    r = c.call("vds_file_ops", {"op": "delete", "path": "C:\\Windows"})
    check("vds_file_ops: korumalı yol (C:\\Windows) reddedilir", r["result"].get("isError") is True, text_of(r))

    print("[eşzamanlılık ve iptal]")
    ids = []
    for i in range(4):
        rid = c.next_id
        c.next_id += 1
        ids.append(rid)
        c.send({"jsonrpc": "2.0", "id": rid, "method": "tools/call",
                "params": {"name": "vds_exec", "arguments": {"command": "Start-Sleep 2; 'n%d'" % i}}})
    t0 = time.time()
    got = {}
    while len(got) < 4 and time.time() - t0 < 60:
        m = c.recv()
        if m.get("id") in ids:
            got[m["id"]] = m
    el = time.time() - t0
    check("4 eşzamanlı çağrı birlikte yürür (< 7 sn)", len(got) == 4 and el < 7, "%d yanıt, %.1f sn" % (len(got), el))

    rid = c.next_id
    c.next_id += 1
    c.send({"jsonrpc": "2.0", "id": rid, "method": "tools/call",
            "params": {"name": "vds_exec", "arguments": {"command": "Start-Sleep 30", "timeout_sec": 60}}})
    time.sleep(1.0)
    c.notify("notifications/cancelled", {"requestId": rid, "reason": "test"})
    r = c.request("ping", timeout=10)
    check("iptalden sonra sunucu yanıt vermeye devam eder", r.get("result") == {}, r)
    stray = None
    try:
        m = c.q.get(timeout=3)
        stray = json.loads(m) if m else None
    except queue.Empty:
        pass
    check("iptal edilen istek için yanıt gönderilmez", not (stray and stray.get("id") == rid), stray)

    print("[sunucu stdout'u temiz]")
    check("stderr'e günlük yazılabilir ama stdout yalnızca JSON-RPC (yukarıdaki tüm okumalar json.loads ile geçti)", True)


if __name__ == "__main__":
    sys.exit(main())
