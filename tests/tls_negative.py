"""Sunucunun sertifikasiz / eski TLS istemcilerini reddettigini dogrular (yalnizca stdlib).

Kullanim: python -I tests/tls_negative.py <host> <port>
Cikis 0 = hepsi beklendigi gibi reddedildi.
"""
import socket
import ssl
import sys

host, port = sys.argv[1], int(sys.argv[2])
bad = []


def ctx(maxv=None):
    c = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    c.check_hostname = False
    c.verify_mode = ssl.CERT_NONE          # sunucu sertifikasini degil, sunucunun bizi reddetmesini deniyoruz
    if maxv:
        c.maximum_version = maxv
    return c


def attempt(c, label):
    try:
        with socket.create_connection((host, port), timeout=5) as s:
            with c.wrap_socket(s, server_hostname=host) as t:
                t.sendall(b"GET /v1/ping HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
                data = t.recv(4096)
                return label, ("yanit: " + data[:40].decode("latin1")) if data else "bos yanit", True
    except (ssl.SSLError, ConnectionError, socket.timeout, OSError) as e:
        return label, "reddedildi: %s" % type(e).__name__, False


# 1) istemci sertifikasi yok -> /v1/ping HTTP 200 donmemeli
label, info, answered = attempt(ctx(), "sertifikasiz TLS1.3")
ok = (not answered) or ("200" not in info)
print(("  ok   " if ok else "  FAIL ") + label + " -> " + info)
if not ok:
    bad.append(label)

# 2) TLS 1.2 ile el sikisma -> reddedilmeli
label, info, answered = attempt(ctx(ssl.TLSVersion.TLSv1_2), "TLS 1.2")
ok = not answered
print(("  ok   " if ok else "  FAIL ") + label + " -> " + info)
if not ok:
    bad.append(label)

# 3) TLS'siz (duz HTTP) istek -> yanit vermemeli
try:
    with socket.create_connection((host, port), timeout=5) as s:
        s.sendall(b"GET /v1/ping HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
        s.settimeout(5)
        d = s.recv(4096)
        ok = b"200 OK" not in d
        info = "yanit: " + d[:40].decode("latin1") if d else "baglanti kapandi"
except (ConnectionError, socket.timeout, OSError) as e:
    ok, info = True, "reddedildi: %s" % type(e).__name__
print(("  ok   " if ok else "  FAIL ") + "duz HTTP -> " + info)
if not ok:
    bad.append("duz HTTP")

sys.exit(1 if bad else 0)
