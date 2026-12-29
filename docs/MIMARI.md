# Mimari

```
Claude / Codex / Cursor …
        │ stdio, newline-delimited JSON-RPC 2.0 (MCP)
        ▼
 vdsctl.exe mcp  ─────────  PC
   internal/mcp      araçlar, koordinat çevirisi, yerel yol politikası, otomatik uyandırma
   internal/client   profiller (DPAPI), HTTP/1.1 over TLS 1.3 (mTLS), dosya transferi, wake
   internal/viewer   (yalnız uygulama penceresi) yerel sunucu, izleme, kayıt/oynatma, web arayüzü (go:embed)
        ║
        ║  TCP 47443, TLS 1.3, karşılıklı sertifika
        ▼
 vdsagent.exe (servis, SYSTEM)  ─────────  VDS
   internal/agent        uçlar, yetkilendirme, dosya, exec, denetim günlüğü
   internal/agent/session  oturum listesi, belirteç, yardımcı süreci başlatma, tscon
        │  devralınan anonim borular (uzunluk önekli JSON çerçeveler)
        ▼
 vdsagent.exe helper (kullanıcı oturumu, yükseltilmiş)
   internal/agent/desktop  GDI ekran, SendInput, pano, pencereler, ekran bilgisi
   internal/agent/ops      exec ve arka plan işleri (kullanıcı bağlamı)
```

## Neden bir "yardımcı" süreç var

Windows servisleri **Session 0**'da çalışır; kullanıcının masaüstünü göremez, fareye/klavyeye dokunamaz. Servis bu yüzden aynı `vdsagent.exe`'yi `helper` kipinde kullanıcının oturumunda başlatır:

1. `WTSQueryUserToken(oturum)` ile kullanıcı belirteci alınır; yönetici ise yükseltilmiş belirteç (`TokenLinkedToken` / `IsElevated` denetimiyle) seçilir.
2. `DuplicateTokenEx` ile birincil belirteç, `CreateEnvironmentBlock` ile ortam hazırlanır.
3. `CreateProcessAsUser`, masaüstü `winsta0\default`, `STARTUPINFOEX` + `PROC_THREAD_ATTRIBUTE_HANDLE_LIST` ile yalnızca iki boru ucu devralınır.
4. Yardımcı bir **kill-on-close job object** içindedir; servis ölürse yardımcı da gider. Yardımcı stdin'i kapanınca kendini sonlandırır. Hatalar `logs\helper.log` dosyasına yazılır.
5. **Ağ portu ve paylaşılan sır yoktur**: IPC yalnızca bu iki anonim boru üzerindendir.

IPC çerçevesi: `[uint32 BE başlık uzunluğu][uint32 BE veri uzunluğu][başlık JSON][ham veri]`. Başlık: `id, op, args, cancel, result, err{status,msg}, hello`. İstekler yardımcıda eşzamanlı yürür; `cancel` çerçevesi isteğin bağlamını iptal eder; panikler 500 olur. Yardımcı, hazır olduğunu ilk `hello` çerçevesiyle bildirir.

**Oturum yönetimi** (`session.Manager`): `WTSEnumerateSessions` ile oturumlar listelenir; kullanıcılı etkin/bağlı/kopuk oturum seçilir (konsol ve önceki yardımcı oturumu tercih edilir). Servis `SESSIONCHANGE` bildirimlerini ve 5 saniyelik bir denetimi dinler. Kopuk oturum varsa ve `auto_attach_console` açıksa `tscon <id> /dest:console` (en çok 20 sn'de bir) çalıştırılır; ama oturum **8 sn kesintisiz kopuk kalmış ve bu sürede o oturum için bağlanma/kilit açma olayı gelmemişse** (`session/gate.go`). Neden: siz Uzak Masaüstü'nü açınca Windows önce konsol bağlantısını koparır (olay günlüğünde neden kodu 5, "başka bir bağlantı yerini aldı") ve ~1 sn sonra oturumu istemcinize bağlar; bu aralıkta `tscon` çalışırsa yeni bağlantınızı düşürür ve bağlanamazsınız (0.1.0'daki hata). **Bağımsız oturum kipi** (`agent_user`): yapılandırmada bir hesap adı varsa `reconcile` kararlarını yalnızca `FilterUser(oturumlar, agent_user)` ile süzülmüş oturumlar üzerinden verir (`UserMatches`: büyük/küçük harfe duyarsız; yalın ad her etki alanıyla eşleşir; `.\ad` yerel hesaptır). Diğer kullanıcıların oturumları durum çıktısında görünür ama ne yardımcı başlatılır ne de `tscon` çalıştırılır; böylece siz kendi hesabınızla bağlıyken Claude'un oturumu ve imleci sizinkinden ayrı kalır. Hesabın hiç oturumu yoksa durum açık bir İngilizce hata taşır ("no desktop session for the agent account …"); oturum, hesapla bir kez Uzak Masaüstü'ne girilip pencere kapatıldığında aynı 8 sn'lik kapıdan sonra konsola taşınır. Yardımcı başlatma hatalarında `2^n × 2 sn` (en çok 60 sn) bekleme uygulanır. Durum `status.json` dosyasına yalnızca değiştiğinde yazılır; `vdsagent doctor` bunu okur.

## Protokol

HTTP/1.1 over TLS 1.3 (Go `net/http`). JSON gövdeler, hata biçimi `{"error":..., "code":...}`. `no_session` (503) = masaüstü yardımcısı yok.

| Uç | İş |
|---|---|
| `POST /v1/pair` | jeton + CSR → imzalı sertifika (sertifikasız istemciye açık tek uç) |
| `GET /v1/ping`, `/v1/info` | canlılık, sistem bilgisi, özellikler, oturum durumu |
| `GET /v1/session/status`, `POST /v1/session/attach-console` | oturumlar, konsola bağlama |
| `POST /v1/exec`, `POST /v1/jobs` | komut ve arka plan işleri (list/status/output/kill) |
| `GET /v1/fs/list`, `/stat`, `/download`, `PUT /v1/fs/upload`, `POST /v1/fs/ops` | dosya sistemi |
| `GET /v1/desktop/screenshot`, `/display`, `/windows`, `/clipboard`; `POST /input`, `/windows` (pencere eylemi); `PUT /clipboard` | masaüstü |
| `GET /v1/activity?epoch=&after=&wait=` | etkinlik akışı (uzun yoklama, en çok 30 sn): son işlemler |
| `GET /v1/control`, `POST /v1/control` | durdurma anahtarını oku / değiştir |

* **Yükleme**: parçalı, `.vdspart` dosyasına yazılır, SHA-256 doğrulanır, atomik `rename` ile tamamlanır; yarım kalan yükleme kaldığı yerden sürer. Klasörler zip olarak gönderilir ve sunucuda zip-slip korumalı açılır.
* **İndirme**: `Range` destekli; klasörler akışlı zip. İstemci SHA-256'yı VDS'ten gelen özetle karşılaştırır.
* **Exec**: PowerShell `-EncodedCommand` (UTF-8) / pwsh / cmd, **Job Object** ile süreç ağacı sonlandırma, sınırlı çıktı, zaman aşımı. Arka plan işleri disk üzerinde çıktı dosyasıyla tutulur (`s-` önekli: SYSTEM, `u-`: kullanıcı).
* **Masaüstü**: GDI ekran yakalama (çoklu monitör, DPI farkındalıklı, ölçekleme, imleç çizimi, siyah ekran tespiti), `SendInput` ile fare/klavye/Unicode metin, pano (UI iş parçacığında pencere ile), pencere listesi/odak.

## Etkinlik akışı, durdurma ve izleme penceresi

**Ajan tarafı** (`internal/agent/activity.go`, `control.go`):

* Her istemci isteği için bellekte bir **etkinlik** kaydı tutulur: işlem başlarken `start` (ne yapılacak), bitince `end` (durum, süre, hata) aynı kimlikle. Halka 600 kayıtlık, süreç başına bir `epoch` ve artan `seq` taşır; istemci `after=<seq>` ile kaldığı yerden okur, `epoch` değişirse (ajan yeniden başladı) baştan alır. Fare/klavye eylemleri (`start` kaydında koordinatlar, tuşlar, yazılan metin) imleci çizmek için akışa girer.
* `X-Vds-Source` başlığı (`mcp` / `cli` / `viewer`, başka bir değer `other` olur) denetim günlüğüne `source` olarak yazılır. İzleme penceresinin okuma (GET) istekleri akışa ve — başarılıysa — denetim günlüğüne girmez, yoksa pencerenin kendi yoklaması günlüğü doldurur.
* **Durdurma anahtarı**: `control.json` (VDS durum klasörü). Açıkken `route()`, `ping/info/session status/activity/control` ve görüntüleyicinin ekran GET'leri dışında 423 `paused` döner; çalışan çağrılar `context` iptaliyle (`ErrPaused`) kesilir. Anahtarı `POST /v1/control`, `vdsagent pause|resume` veya (dosya değişikliğini 0,5 sn içinde fark eden) `Watch` değiştirir. Bozuk dosya "durdurulmuş" sayılır.
* MCP, `paused` kodunu "PAUSED BY THE USER … tekrar deneme" metnine çevirir (`isError`).

**Uygulama kilidi** (`internal/client/gate*.go`, `cmd/vdsctl/app.go`, `panel.go`):

* `Store.Gate`, `Store.Open` ile her `Client`'a kopyalanır ve `Client.req`'in en başında çağrılır: kilit açık ve izleyici çalışmıyorsa istek hiç bağlantı açılmadan `app_closed` koduyla döner. `Wake` ilk adımı (`SessionStatus`) bir istek olduğundan kendiliğinden kapsanır; `Source == "viewer"` her zaman geçer. `pair` ayrı bir yoldur (istemci yokken çalışır), kilide takılmaz.
* "Uygulama açık" = `Local\VdsBridgeViewer-<istemci klasörünün özetinden 8 bayt>` adlı çekirdek muteksi; uygulama süreci `HoldViewerLock` ile tutar, `ViewerOpen` `OpenMutex` ile bakar. Süreç ölünce Windows muteksi kapatır. Oynatma penceresi (`replay`) kilidi tutmaz.
* Ayar `settings.json` (`{"gate": bool}`), varsayılan açık; bozuk dosya açık sayılır. `VDS_GATE=0|off|false|no` ortam değişkeni kapatır (testler, başsız makineler). Uygulamadan kapatmak için sayfadaki onaya ek olarak yerel bir Windows onay kutusu (varsayılan "Hayır") gerekir.
* MCP tarafında `errResult`, `app_closed`'u **`Status==0` (ulaşılamıyor) testinden önce** ayırır ve modele tek bir "VDS APP CLOSED … Do NOT retry" metni verir; `vds_servers` da aynı notu ekler. Kilit bir sertlik katmanı değil emniyet kilididir ([GUVENLIK.md](GUVENLIK.md#canlı-izleme-durdur-ve-kayıt)).
* **Uygulama gibi çalışma** (`cmd/vdsctl/app.go`): `vdsctl.exe` GUI alt sistemiyle derlenir (`-H=windowsgui`), konsol açmaz; MCP istemcisi onu borularla başlattığında stdio yine çalışır. Argümansız açılış penceredir; ikinci kopya "zaten açık" kutusuyla reddedilir, hatalar `MessageBox` ile gösterilir. Kurulu kopya ve eşleşme varsa canlı izleme, yoksa kurulum sayfası açılır. Pencere kapanınca süreç biter: birincil işaret `--app` tarayıcı sürecinin çıkışı; ikincisi, SSE abone sayısına bakan bekçi (`IdleExit` bağlanma sonrası 20 sn, `StartGrace` ilk bağlantı öncesi 2 dk). Testler için `VDSBRIDGE_URL_FILE` tanımlıysa pencere açılmaz, adres o dosyaya yazılır ve bekçi çalışmaz.

**Kurulum ve ayarlar sayfası** (`internal/viewer/panel.go`, `cmd/vdsctl/panel.go`): izleme sunucusu, `Panel` arayüzünü (`State`, `Do(op)`) uygulayan uygulamanın sayfasını da sunar. İşlemler sabit bir listedir: `install`, `launch-installed`, `pair`, `test`, `watch`, `default`, `remove`, `mstsc`, `claude-add`, `skill-install`, `gate`, `replay`, `uninstall`, `quit`. Ayarlar sayfasının kendi nabız akışı vardır: sayfa açıkken uygulama kapanmaz ama ekran döngüsü çalışmaz.

**İzleme ekranı** (`internal/viewer`):

```
 pencere (Edge/Chrome --app) ◄── SSE /api/events, GET /api/frame ──  yerel HTTP sunucusu 127.0.0.1:<rastgele>
                                POST /api/pause|record|settings|visible  │  activityLoop: GET /v1/activity (uzun yoklama)
                                                                         │  frameLoop:    GET /v1/desktop/screenshot (cursor=false)
                                                                         ▼  recorder:     recordings/<profil>-<tarih>/
                                                                     vdsagent (mTLS)
```

* **Karşı koruma**: 128 bitlik anahtar adreste bir kez → `HttpOnly` çerez; `Host` beyaz listesi; değiştirme isteklerinde `Origin` + `X-Viewer`; CSP `default-src 'none'`; yalnızca sabit bir dosya listesi sunulur (izleme ve kurulum sayfalarının HTML/JS/CSS'i, `favicon.svg`).
* **Kare döngüsü**: görünür bir pencere veya kayıt yokken VDS'e hiç ekran isteği gitmez; simge durumundaki ya da tamamen örtülen sayfa bunu `POST /api/visible` ile bildirir ve yeniden görününce hemen tazelenir. Etkinlik varken ayarlanan hızda (varsayılan 3 kare/sn, en çok 10), yokken 1,5 sn'de bir; Claude bir işlem yapınca bu bekleme kesilir. İstek, eldeki karenin özetini taşır (`if_hash`): ekran değişmediyse ajan görüntüyü kodlamaz ve göndermez, yalnızca üst veriyi (imleç yeri) yanıtlar (`unchanged`). Özet her süreçte rastgele tohumludur. `if_hash` bilmeyen eski ajan görüntüyü yine gönderir, karşılaştırma o zaman PC'de yapılır. Kalite ön ayarları: düşük 960 px/%60, orta 1280/%70, yüksek 1920/%80.
* **İmleç**: VDS'in gerçek imleci çizilmez (`cursor=false`); Claude'un imleci, etkinlik akışındaki eylemlerden (`move/click/drag/scroll/key/type`) ve kare meta verisinden (`Left/Top/Scale`) canvas'ta hesaplanır: `tuval = kaydırma + (gerçek − sol) × ölçek × sığdırma`. Eylem kuyruğu aşamalara bölünür (hareket → tıklama halkası → sürükleme izi …), böylece 150 ms'lik bir eylem de görünür olur. Çizim saniyede en çok ~70 karedir; uzun süren bir komutta (yalnızca halka oynarken) yaklaşık 12'ye iner.
* **Olay akışı**: SSE `hello` (geçmiş dahil), `conn`, `desktop`, `control`, `frame`, `activity`, `rec`, `settings` olayları. Aynı olaylar `events.jsonl` olarak kayda yazılır; **oynatma** aynı sayfanın dosyadan beslenmesidir (`/api/replay/events`, `/api/replay/frame?n=`), arama ve hız ayarı istemcidedir.
* **Kayıt**: `session.json`, her olay için bir satır `events.jsonl` (satır başına flush: süreç öldürülse bile kayıt eksiksiz), `frames/NNNNNN.jpg` (en çok 1 sn arayla), 2 GiB sınırı; yazılan metin `[N karakter]` olarak karartılır.

## MCP katmanı

* Elle yazılmış stdio sunucusu (ek bağımlılık yok); protokol sürümleri 2024-11-05 … 2025-11-25 müzakere edilir. Araç çağrıları eşzamanlı yürür, `notifications/cancelled` isteği iptal eder ve yanıt göndermez.
* Her araç isteğe bağlı `server` argümanı alır; tek profilde veya varsayılan varsa gerekmez. İstemci başına önbelleğe alınan bağlantı kullanılır.
* **Koordinatlar**: model, en son ekran görüntüsünün pikselleriyle konuşur. `gerçek = Left + x / Scale`. Bölge (`region`) görüntülerinde Left/Top/Scale o bölgeye göre güncellenir; eylem araçlarından sonra istenirse tam ekran görüntüsü alınıp durum yenilenir. Henüz görüntü yoksa tıklama reddedilir.
* **Otomatik uyandırma**: masaüstü çağrısı `no_session` alırsa `Wake` en çok 90 sn'de bir denenir ve çağrı tekrarlanır.
* **Yerel yol politikası**: `VDS_LOCAL_ROOTS`; sembolik bağlantılar ve 8.3 kısa adlar çözülerek karşılaştırılır; istemci anahtar klasörü her zaman yasak.

## Kurucular ve tek komut betikleri

* **`vdsagent` (VDS)**: argümansız ve konsolda çalışıyorsa sihirbaz açılır (`setup|wizard` aynı şeydir). Yönetici değilse `winx.Elevate` (`ShellExecute runas`, UAC iptali `ErrDeclined`) kendini `setup` ile yeni bir konsolda yükseltilmiş başlatır; kendi konsolu varsa (çift tıklama) bitince Enter bekler. Kurulumda genel ana bilgisayarı adaptörlerdeki bir genel IPv4'ten tahmin eder (özel/loopback/link-local/CGNAT dışlanır; **dışarıdaki hiçbir "IP öğrenme" hizmetine bağlanmaz**), sonra `cmdInstall`'ı çağırır. Kuruluysa menü: eşleştirme dizesi, `doctor`, durdur/devam, bağımsız oturum, güncelle, kaldır. Hesap işlemleri `internal/agent/winsvc/accounts.go` içindedir (`NetUserAdd`, `NetLocalGroupAddMembers`; gruplar iyi bilinen SID'lerle, yani Türkçe/İngilizce Windows'ta aynı çalışır).
* **`vdsctl` (PC)**: grafik kurucu uygulamanın kendisidir (kurulum sayfası). Kurma yönetici istemez (`cmd/vdsctl/install.go`): `%LOCALAPPDATA%\Programs\VdsBridge`, isteğe bağlı Başlat menüsü ve masaüstü kısayolu, `HKCU` kaldırma girdisi; PATH'e dokunmaz (yalnızca 0.2'nin eklediği girdiyi ve eski kısayolları temizler). Kaldırma, çalışan exe'yi silemeyeceği için ayrı bir `cmd` ile kendini siler; klasörü yinelemeli silmez. Beceri dosyası `go:embed` ile exe'nin içindedir (`skill/embed.go`); var olan, farklı bir dosyanın üzerine açık onay olmadan yazılmaz. Claude Code kaydı yalnızca kullanıcı komutu görüp **Çalıştır** derse yapılır (`cmd/vdsctl/claude.go`). Exe'nin kabul ettiği argümanlar: `mcp`, `setup`, `replay <klasör>`, `uninstall`, `version`.
* **Geliştirici derlemesi**: `-tags devcli` ile ayrıca konsol aracı `dist\dev\vdsctl-dev.exe` derlenir (`pair`, `ping`, `exec`, `put`, `get`, `shot`, `view` …). Testler ve sorun giderme içindir; sürüme konmaz.
* **`scripts/get-*.ps1`**: indir → SHA-256 doğrula → `setup` → temizle (bkz. [GUVENLIK.md](GUVENLIK.md#tek-komutla-kurulum-neye-güveniyorsunuz)). Sürüm dizesi `-ldflags -X vdsbridge/internal/proto.Version=…` ile derlemede yazılır.
* **CI**: `.github/workflows/ci.yml` (gofmt, vet, test, derleme) ve `release.yml` (`v*` etiketinde derler, `SHA256SUMS.txt` üretir, derleme kanıtı verir, sürümü oluşturur).

## Doğrulama durumu

Geliştirme PC'sinde (Windows 11, yönetici olmayan kabuk, SYSTEM yok) **çalıştırılıp doğrulananlar**:

* `go vet ./...` ve `go test ./...`: PKI, eşleştirme (tek kullanımlık/süresi dolmuş jeton, yanlış CA, sertifikasız istemci, iptal), dosya (yükle/indir/devam, SHA hatası, zip-slip, çakışma, klasör zip), exec/jobs (PowerShell/cmd, zaman aşımı, Türkçe karakter, arka plan), IPC çerçeveleme ve iptal, yardımcı boru hattı, oturum seçimi/yönetici, masaüstü tuş çözümleme, MCP uçtan uca (sahte masaüstü arka ucu + gerçek exec/dosya + gerçek mTLS), etkinlik akışı (kayıt sırası, `epoch` sıfırlama, uzun yoklama), durdurma (423, çalışan çağrının iptali, muaf uçlar, `vdsagent pause|resume` dosyası, bozuk dosyada güvenli düşme) ve izleme penceresi (gerçek ajan + gerçek mTLS + sentetik masaüstü: çerez/`Host`/`Origin` korumaları, olay akışı, Durdur'un ajana ulaşması, kayıt ve metin karartma, oynatma).
* **İzleme penceresi arayüzü**: `tests/fakevds` (sentetik, kendi çizdiği 1920×1080 masaüstü ve Claude'u taklit eden bir betik) ile gerçek izleme sunucusu çalıştırılıp yerleşik tarayıcıda gözle doğrulandı: canlı imleç ve tıklama halkaları, sürükleme/kaydırma, işlem günlüğü satırları, Durdur/Devam et ve kırmızı uyarı bandı, bağlantı kopması ve geri gelmesi, kayıt ve metin karartma, oynatmada arama/hız/boş süre atlama. 0.3.0'ın kurulum sayfası aynı yolla denendi (kurma, bağlantı sınama, canlı izlemeye geçiş). Gerçek VDS ekranına karşı bu pencere **denenmedi**.
* **Duman testi** (`tests\smoke.ps1`), **derlenmiş** `vdsagent.exe`, `vdsctl.exe` ve geliştirici aracıyla, `vdsagent run` kipinde 127.0.0.1 üzerinde gerçek mTLS sunucusuyla (servis kurulmaz): eşleşme (tek kullanımlık dize, bozuk dize), istemci anahtarının DPAPI ile saklandığı, `ping/status/exec` (çıkış kodu, Türkçe çıktı, zaman aşımı 124, cmd, arka plan), `put/get` (klasör, 2 MiB ikili, SHA-256, üzerine yazmama), `ls`, `shot`, denetim günlüğü, sertifikasız/TLS 1.2/düz HTTP istemcilerin reddi, `vdsagent revoke` sonrası bağlantı kesilmesi, denetim günlüğünde `source`, `vdsagent pause|resume`, yerel sunucunun korumaları (`tests\viewer_smoke.py`; olay akışına abone olmaz, gerçek ekranı istemez) ve **yayınlanan GUI exe'nin kurulum sayfası** (`tests\app_smoke.py`, geçici klasörlerde: eşleştirme, sınama, beceri kurulumu, kurma, kurulu kopyaya geçiş, silme, çıkış; `claude mcp add`, kaldırma, `mstsc` ve kilidi kapatma çağrılmaz). Uygulama kilidi gerçek exe'lerle sınanır: kilit açık ve uygulama kapalıyken istek reddedilir, uygulama çalışırken geçer, süreç bitince yeniden kapanır; birim testleri kilit ayarını, muteksi (iki ayrı klasör, ikinci kopya), gerçek mTLS sunucusuna karşı kapı davranışını ve MCP'de "VDS APP CLOSED" metnini kapsar. `-NoDesktop` ile çalıştırıldığında masaüstü bölümü atlanır (fare ve klavye kodu 0.3.0'dan beri değişmedi; ekran okuma kodu değişti ve `TestToRGBA`, `TestDisplayAndScreenshot` ile, ayrıca bilinen renklerde bir pencereye karşı denendi).
* **MCP uyumluluğu** (`tests\mcp_conformance.py`): GUI olarak derlenmiş `vdsctl.exe mcp` sürecine yalnızca standart kütüphaneyle yazılmış **bağımsız** bir Python istemcisi bağlanır (51 kontrol): `initialize` (sürüm müzakeresi, `instructions`), `ping`, `tools/list` (21 araç, şemalar), hata kodları (-32700/-32601/-32602, `isError`), araç çağrıları (exec, işler, dosya, klasör, 3 MiB ikili gidiş-dönüş), eşzamanlı çağrılar ve `notifications/cancelled`. **Resmi Python `mcp` SDK'sı bu PC'de kurulu olmadığı için onunla ayrıca bir deneme yapılmadı**; yani uyumluluk, şartnameye göre yazılmış kendi istemcimizle doğrulandı, SDK ile değil. Gerçek bir istemciyle şu doğrulandı: kayıttan sonra Claude Code 2.1.335, `claude mcp get vdsbridge` ile sunucuyu başlatıp bağlandı (`Status: Connected`). Araç çağrılarının Claude içinden çalıştığının son kanıtı, yeni bir oturumda `vds_servers` ve `vds_status` çağrısıdır.
* **Masaüstü** (`tests\desktop_window_test.py`): ajan `run` kipinde yalnızca betiğin açtığı tkinter penceresine tıklama (sol, sağ, çift), Unicode yazı, tuş, sürükleme (±3 px), kaydırma, bölge ekran görüntüsü ve pencere listesi; sonuçlar aracın "başardım" demesine değil tk'nin kendi olay geri çağırımlarına bakılarak doğrulandı. Her girdiden önce ön plandaki pencerenin test penceresi olduğu denetlenir.

**Bu ortamda doğrulanamayanlar** (gerçek VDS'te `vdsagent doctor` ve ilk denemeyle doğrulanmalı):

* `tscon` ile konsola bağlama (RDP penceresi kapanınca) ve `mstsc` ile uyandırma (kayıtlı kimlik bilgisi gerekir).
* Kilit ekranı ve UAC güvenli masaüstü (tasarım gereği desteklenmez).
* **Uygulama gibi açılış** (Edge/Chrome `--app` penceresinin yeni GUI exe'den açılması, `internal/viewer/launch.go`; `MessageBox` kutuları; Başlat menüsü/masaüstü kısayolunun tıklanıp açılması) otomatik testle doğrulanmadı; kısayol dosyalarının oluşup silindiği birim testleriyle denenir. Gerçek bir masaüstünde elle bir kez deneyin.
* **Gerçek VDS'te henüz denenmedi**: VDS sihirbazı (UAC gerektirir), `vdsagent agentuser create` ve bir kez Uzak Masaüstü ile girip pencereyi kapatma akışı, `tscon` ile bağımsız oturumun konsola taşınması, bağımsız oturumda fare/klavyenin gerçekten ayrı kalması ve imzasız exe'lere Defender/SmartScreen tepkisi. Yerelde doğrulananlar: oturum süzme mantığı (birim testleri), parola üretimi, PC kurulumu/kaldırması (geçici klasör ve geçici kayıt defteri anahtarına karşı), beceri kurulumu, tek komut betikleri (yerel bir sunucuyla `tests/oneliner.ps1`: indirme + doğrulama + yanlış özetin reddi + yarım betik).
* İzleme ve Durdur 0.1.x ajanında **yoktur**: eski ajanı `vdsagent.exe` ile güncelleyin (VDS'te sihirbaz → güncelle, veya tek komutu yeniden çalıştırın). Eski ajana karşı uygulama bunu pencerede açıkça söyler.

Gerçek VDS'te şunlar görüldü: servis kuruldu, eşleşme PC → VDS genel IP:47443 üzerinden tamamlandı (mTLS ve port erişimi çalışıyor), durum sorgusunda servis ve masaüstü yardımcısı hazır göründü ve Claude Code `vdsctl mcp` sunucusuna bağlandı (bu denemeler 0.3.0'dan önceki sürümlerle yapıldı). `icacls` izinleri ve güvenlik duvarı kuralının ayrıntıları bu görünümden ayrıca doğrulanmadı (`vdsagent doctor` gösterir).

Doğrulanamayan kısımlar için `vdsagent doctor` ve `status.json` hata ayıklamayı kolaylaştırır; bir sorunla karşılaşırsanız `vdsagent logs`, `logs\helper.log` ve `vdsagent doctor` çıktısını paylaşın.

## Başarım

`tests/perf` ölçer: `go run ./tests/perf -agent <vdsagent.exe>` (ajan, aktarım, canlı izlemenin ajana maliyeti), `… -fake <fakevds.exe>` (hiç değişmeyen ekran), `python -I -X utf8 tests/perf/window.py <vdsctl.exe> <fakevds.exe>` (pencere, görünmeyen ayrı bir Edge profiliyle). İki sürümü karşılaştırırken **aynı koşulda ve dönüşümlü** ölçün: tek bir koşu, Edge'in kendi açılış işleri ve ekrandaki hareket ve işlemcinin saat hızı yüzünden kolayca iki kat oynar.

* **Bellek** (`internal/memx`): ekran görüntüsü ve aktarım kısa süre onlarca MB ister. İş bitince 15 sn (iş sürerse en geç 1 dk) sonra bellek Windows'a geri verilir.
* **Kilitler**: masaüstü kilidi yalnızca ekran okunurken tutulur; görüntüyü kodlamak sıradaki fare/klavye eylemini bekletmez.
* **Klasör aktarımı**: zaten sıkışık türler (jpg, png, zip, mp4 …) zip'e yeniden sıkıştırılmadan konur (`internal/zipx`).
* **Değişmeyenler**: tek bir ekran görüntüsünün süresini Windows'un ekranı okuması belirler (4480×1440'ta yaklaşık 40 ms); PowerShell'in açılışı ~150 ms'dir. Eylemden sonraki 600 ms'lik bekleme bilerek duruyor: kısaltmak Claude'a eski ekranı gösterebilir.

## Bilinçli olarak yapılmayanlar

* Röle/NAT geçişi yok (doğrudan IP:port). VDS genel IP'ye sahip olmalı.
* Ekran çözünürlüğü değiştirme yok (yaygın uzak masaüstü sorunlarına yol açtığı için çıkarıldı).
* Ses, dosya sürükle-bırak ve **birden çok Claude oturumu aynı anda** yok (bağımsız oturum, Claude için tek ayrı hesaptır).
* **Gizli/ikinci masaüstü (HVNC), loopback RDP otomasyonu ve parolanın LSA'ya yazılıp otomatik oturum açma yapılmaz**: bunlar zararlı yazılım tekniğidir veya parola saklar. Bağımsız imleç için gereken tek şey ayrı bir Windows oturumudur.
* Kod imzalama yok (bkz. GUVENLIK).
* Kilit ekranı/UAC güvenli masaüstü kontrolü yok.
