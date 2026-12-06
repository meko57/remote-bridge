# Kurulum

İki taraf var: **VDS** (ajan, Windows servisi) ve **bu PC** (`vdsctl`, Claude'un başlattığı MCP sunucusu). İkisi de **tek bir exe**dir ve kendi kurulum sihirbazını içerir; ayrıca betik, zip veya kurulum paketi yoktur.

## 0. Önkoşullar

* VDS: Windows Server 2022 (diğer 64 bit Windows sürümleri de çalışmalı), yönetici hesabı, Uzak Masaüstü ile erişim.
* VDS'in dışarıdan erişilebilir bir **genel IP**'si veya alan adı ve **TCP 47443** portu (değiştirilebilir). Sağlayıcınızın web panelinde de güvenlik duvarı varsa orada da bu porta izin verin.
* PC: Windows 10/11. PC tarafı kurulumu **yönetici istemez** (kendi kullanıcı klasörünüze kurulur).

## 1. Tek komutla kurulum (önerilen)

Hiçbir dosyayı elle indirmeniz gerekmez: komut, exe'yi GitHub sürümünden geçici bir klasöre indirir, `SHA256SUMS.txt` ile **doğrular** (uyuşmazsa çalıştırmaz), sihirbazı başlatır ve işi bitince geçici klasörü siler.

**VDS'te** (Uzak Masaüstü'nde PowerShell veya cmd açın; yönetici olmanız gerekmez, sihirbaz Windows onayını (UAC) kendisi ister):

```powershell
irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsagent.ps1 | iex
```

cmd'den (aynı şeyi PowerShell'e yaptırır):

```bat
powershell -NoProfile -ExecutionPolicy Bypass -Command "irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsagent.ps1 | iex"
```

Betiği hiç kullanmadan, yalnızca cmd'nin kendi `curl.exe`'siyle (Windows 10 1803+ / Server 2019+ içinde vardır) de olur; bu yol SHA-256 doğrulaması **yapmaz**, yalnızca GitHub'ın TLS'ine güvenir:

```bat
curl.exe -fsSL -o "%TEMP%\vdsagent.exe" https://github.com/meko57/remote-bridge/releases/latest/download/vdsagent.exe && "%TEMP%\vdsagent.exe"
```

**PC'de** (PowerShell):

```powershell
irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsctl.ps1 | iex
```

Belirli bir sürüme sabitlemek (önerilir; `main` değişebilir) için: `$env:VDSBRIDGE_VERSION = 'v0.2.0'` yazıp aynı komutu çalıştırın ve betik adresindeki `main` yerine `v0.2.0` koyun. Çalıştırmadan önce betiği okumak için komuttaki `| iex` kısmını silin: betik ekrana yazılır.

Neye güvendiğiniz ve sınırları: [GUVENLIK.md](GUVENLIK.md#tek-komutla-kurulum-neye-güveniyorsunuz).

## 2. Exe'yi kendiniz indirerek (çift tıklama)

Releases sayfasından `vdsagent.exe` (VDS için) ve `vdsctl.exe` (PC için) dosyalarını indirin, **çift tıklayın**. Argümansız çalışınca ikisi de sihirbaza açılır. İndirdiğiniz dosyanın `SHA256SUMS.txt` ile uyuştuğunu `Get-FileHash .\vdsagent.exe` ile denetleyebilirsiniz.

### VDS sihirbazı (`vdsagent.exe`)

Çift tıklayınca Windows onayı (UAC) istenir, sonra yönetici penceresinde sihirbaz açılır. Kurulu değilse şunları sorar (varsayılanlar köşeli parantezde):

1. Bu VDS'e dışarıdan hangi IP/alan adıyla ulaşılıyor? (adaptörde genel IP varsa kendisi önerir; hiçbir "IP öğrenme" sitesine bağlanmaz)
2. Ajan portu `[47443]`
3. İzin verilen IP/CIDR listesi (boş = herkes; sertifika yine zorunludur)
4. Claude'un imleci sizinkinden **bağımsız** olsun mu? Evet derseniz ayrı bir Windows hesabı kurulur (bkz. [7](#7-bağımsız-claude-oturumu-ayrı-imleç))

Sonra servisi kurar ve `vdsb1.…` eşleştirme dizesini yazar. Kuruluysa menü açılır: yeni eşleştirme dizesi, sağlık denetimi, Claude'u durdur/aç, bağımsız oturum, güncelle, kaldır.

Aynı işlerin hepsinin düz komutu da vardır (betiklerde kullanmak için): `vdsagent install --public-host <IP> [--listen 0.0.0.0:50443] [--allow-ip <IP>]`, `vdsagent pair`, `vdsagent agentuser create`, `vdsagent uninstall`.

| `install` adımı | Ne olur |
|---|---|
| 1 | `vdsagent.exe` → `C:\Program Files\VdsBridge\` |
| 2 | Durum klasörü `C:\ProgramData\VdsBridge` oluşturulur, yalnızca SYSTEM ve Administrators'a açılır |
| 3 | `config.json`, özel CA ve sunucu sertifikası üretilir |
| 4 | `VdsBridge` Windows servisi kurulur (otomatik başlar, LocalSystem, hata olursa yeniden başlar) |
| 5 | Gelen TCP portu için `VdsBridge Agent` güvenlik duvarı kuralı eklenir |
| 6 | Servis başlar, masaüstü yardımcısı hazır olana kadar beklenir, eşleştirme dizesi yazılır |

Eşleştirme dizesi 10 dakika geçerli ve tek kullanımlıktır. Süresi dolarsa yenisi için sihirbazda 1 veya `vdsagent pair`. Genel IP'yi sonradan eklemek: `vdsagent config set public_host <IP>`, `vdsagent restart`, `vdsagent pair`.

Denetim: `vdsagent doctor` (servis, port, güvenlik duvarı, oturumlar, yardımcı, RDP kayıt ayarları).

### PC sihirbazı (`vdsctl.exe`)

Çift tıklayınca (veya PowerShell'de argümansız `vdsctl` yazınca) önce kurulum önerir. **Kur** derseniz:

| Adım | Ne olur |
|---|---|
| 1 | `vdsctl.exe` → `%LOCALAPPDATA%\Programs\VdsBridge\` |
| 2 | Bu klasör **yalnızca sizin** PATH'inize eklenir (yeni pencerelerde `vdsctl` yazabilirsiniz) |
| 3 | "VdsBridge Canlı İzleyici" kısayolu **Başlat menüsüne ve masaüstüne** (uygulama gibi açılır, konsol penceresi çıkmaz), ayrıca "VdsBridge Yönetim" Başlat menüsüne. Arama kutusuna "VdsBridge" yazınca da çıkar |
| 4 | Ayarlar > Uygulamalar listesine kaldırma girdisi |

Sonra sırayla sorar: eşleştirme dizesini yapıştırmak, Claude'a bağlamak (Claude Code'da `claude mcp add` komutunu **önce gösterir**, siz "evet" demeden çalıştırmaz), beceri dosyasını kurmak. Hiçbiri kendiliğinden yapılmaz. Düz komutlar: `vdsctl install [--dir klasör] [--no-path] [--no-shortcuts] [--no-desktop] [--no-register]`, `vdsctl uninstall [--purge --yes]`, `vdsctl skill install`.

## 3. PC'de eşleşme

Sihirbaz sorar; elle:

```powershell
vdsctl pair vdsb1.XXXXXXXX
vdsctl status
vdsctl shot -o vds.png
```

Eşleşme sırasında PC'de bir anahtar çifti üretilir; VDS'e yalnızca sertifika isteği (CSR) gider, **özel anahtar PC'den çıkmaz** ve DPAPI ile bu Windows kullanıcısına bağlı saklanır. Profiller `%APPDATA%\VdsBridge` altındadır (`VDSBRIDGE_CLIENT_HOME` ile değiştirilebilir). Birden çok VDS'i `vdsctl pair … --name ad` ile ekleyebilir, `vdsctl default ad` ile varsayılanı seçebilirsiniz.

## 4. Claude'a tanıtma

Bu adımı **siz** yaparsınız; proje hiçbir yapılandırmayı kendiliğinden değiştirmez. En kolayı PC sihirbazı (`vdsctl`, menü 4 ve 5). Elle:

```powershell
vdsctl mcp-config claude-code                        # komutu yazar, çalıştırmaz
claude mcp add --scope user vdsbridge -- "$env:LOCALAPPDATA\Programs\VdsBridge\vdsctl.exe" mcp
vdsctl skill install                                 # ~\.claude\skills\vds-bridge\SKILL.md
```

Claude Desktop ve diğer ajanlar için [AJANLAR.md](AJANLAR.md). Kayıttan sonra Claude'u yeniden başlatın ve "VDS'imin durumuna bak" deyin.

Yerel dosya araçları (`vds_file_upload/download`) varsayılan olarak yalnızca çalışma klasörü, İndirilenler, Masaüstü, Belgeler ve geçici klasörle sınırlıdır. Genişletmek için ortam değişkeni: `VDS_LOCAL_ROOTS=D:\projeler;D:\paylaşım`.

## 5. Ekran kontrolü ve "uyandırma"

Ekran, fare ve klavye bir **oturum** ister. Uzak Masaüstü penceresini kapattığınızda oturum "kopuk" kalır; Windows kopuk oturumu çizmeyi bırakır ve ekran görüntüsü siyah gelir. VdsBridge bunu üç katmanla çözer:

1. **Kendiliğinden**: oturum **8 saniye kesintisiz kopuk kalırsa** ajan oturumu `tscon <id> /dest:console` ile konsola bağlar. (Bekleme, sizin Uzak Masaüstü'ne yeniden bağlanmanızı bozmamak içindir; bkz. [MIMARI.md](MIMARI.md).) Kapatmak: `vdsagent config set auto_attach_console false`.
2. **`vds_wake` / `vdsctl wake`**: aynı işi isteğe bağlı yapar. Hiç oturum yoksa (VDS yeni açıldı) PC'de `mstsc` ile Uzak Masaüstü oturumu açar, ajan oturumu konsola alır, mstsc kapanır.
3. **Otomatik**: masaüstü aracı "oturum yok" hatası alırsa MCP sunucusu `vds_wake`'i bir kez dener (en çok 90 sn'de bir). Kapatmak: `VDS_AUTO_WAKE=0` veya `vdsctl mcp --no-auto-wake`.

Üçüncü durum için Windows'ta **kayıtlı kimlik bilgisi** gerekir. Parolayı siz, bir kez girersiniz:

```powershell
vdsctl wake --save-credentials --user VDS\Administrator
```

Windows parolayı kendisi sorar (`cmdkey /pass`); bu programlar parolayı görmez, MCP araçlarında parola parametresi yoktur. Alternatif: mstsc'de VDS'e bağlanırken "Kimlik bilgilerimi anımsa"yı işaretleyin. Bağımsız oturum kullanıyorsanız (bölüm 7) kaydedilecek kimlik Claude'un hesabıdır.

**Dikkat edilecekler**

* Oturum kilitliyse (Win+L, ekran koruyucu kilidi) kilit ekranı uzaktan açılamaz. VDS'te ekran koruyucuyu ve "makine hareketsizlik sınırı" ilkesini kapatın.
* Kopuk oturumların otomatik kapatılmaması için `gpedit.msc` > Bilgisayar Yapılandırması > Yönetim Şablonları > Windows Bileşenleri > Uzak Masaüstü Hizmetleri > Oturum Zaman Sınırları > "Kopuk oturumlar için zaman sınırı belirle" = **Hiçbir zaman**. `vdsagent doctor` bu ayar tanımlıysa uyarır.
* Oturum konsola bağlıyken sağlayıcının web konsolundan (VNC/KVM) bakan kişi açık masaüstünü görür.
* Windows Server'da aynı anda bir konsol oturumu vardır; ortak oturum kipinde siz mstsc ile yeniden bağlanınca kendi kopuk oturumunuza dönersiniz.

## 6. Ortak oturum ve bağımsız oturum

| | Ortak oturum (varsayılan) | Bağımsız oturum (`agent_user`) |
|---|---|---|
| Claude nerede çalışır | Sizin Windows oturumunuzda | Ayrı bir Windows hesabının oturumunda (VDS konsolunda) |
| Fare imleci ve klavye | **Ortak**: siz bağlıyken Claude tıklarsa imleciniz oynar, siz yazarsanız onun penceresine girer | **Ayrı**: ikiniz aynı anda çalışabilirsiniz |
| Uzak Masaüstü'ne girince | Aynı masaüstüne bağlanırsınız; Claude'un açtığı pencereleri görürsünüz | Kendi ayrı masaüstünüze girersiniz, Claude'unkine dokunmazsınız (onu `vdsctl view` ile izlersiniz) |
| Dosyalar / profil | Sizinkiyle aynı | Claude'un kendi profili (yönetici ise her yere erişebilir) |
| Kurulum | Hiçbir şey | Bir kez: hesap + bir kez RDP girişi |

## 7. Bağımsız Claude oturumu (ayrı imleç)

Her Windows oturumunun **tek** fare imleci ve klavye odağı vardır; iki kişi (sizle Claude) aynı oturumda olursa birbirinizi bozarsınız. Çözüm, Claude'a kendi oturumunu vermektir: ajan yalnızca belirlediğiniz hesabın oturumunu sunar ve konsola taşır, başka kullanıcıların oturumlarına **hiç dokunmaz** (siz Uzak Masaüstü'ndeyken `tscon` ile bağlantınızı düşürmez).

Kurulum sihirbazında "bağımsız olsun mu?" sorusuna Evet deyin, ya da sonradan VDS'te yönetici olarak:

```powershell
vdsagent agentuser create                  # VdsClaude hesabı, rastgele parola (yalnızca bir kez gösterilir)
vdsagent agentuser create --name Claude1 --standard   # yönetici yetkisi vermeden
vdsagent agentuser use Hesabim             # var olan bir hesabı kullan
vdsagent agentuser                         # durum
vdsagent agentuser off                     # eski, ortak oturum davranışı
```

Hesap oluşturulunca ekranda **bir kez** parola gösterilir (hiçbir yere kaydedilmez). Sonra **yalnızca bir kez**:

1. Kendi PC'nizde Uzak Masaüstü Bağlantısı'nı (mstsc) açın; VDS'e **VdsClaude** ve gösterilen parolayla bağlanın.
2. Masaüstü görününce pencereyi **X ile kapatın** (oturumu kapatmayın, bağlantıyı kesin).
3. 8–10 saniye sonra ajan bu oturumu VDS konsoluna taşır; Claude orada çalışır. `vdsagent agentuser` ve `vdsctl status` doğrular.

Sonrasında kendi hesabınızla istediğiniz zaman girip çıkabilirsiniz. VDS yeniden başlarsa Claude'un oturumu kapanır; `vdsctl wake` (Claude'un hesabının kimliği Windows'ta kayıtlıysa, bölüm 5) onu yeniden açar, yoksa yukarıdaki iki adımı yineleyin.

Bilmeniz gerekenler:

* Oturum sayısı: Windows Server varsayılanı **2 eşzamanlı Uzak Masaüstü** oturumudur (yönetim amaçlı). Claude'unkine konsol olarak taşındığı için kendi oturumunuz + bir tane daha rahatça sığar.
* Claude'un hesabı **Yöneticiler grubundadır** (tam yönetim için; `--standard` ile vermezsiniz) ve Uzak Masaüstü Kullanıcıları grubundadır. Parola uzun ve rastgeledir; yine de bu, VDS'te Uzak Masaüstü ile girilebilen **ikinci bir yönetici hesabı** demektir: RDP portunu IP ile kısıtlayın ([GUVENLIK.md](GUVENLIK.md)).
* Claude başka bir kullanıcı profilinde çalıştığı için sizin masaüstünüz ve açık programlarınız onun değildir; yönetici olduğundan `C:\Users\<siz>\…` dosyalarına `vds_exec`/dosya araçlarıyla erişebilir.
* Parolayı unutursanız: `net user VdsClaude *` (yeni parola sorar).
* Geri almak: `vdsagent agentuser off`; hesabı silmek için `net user VdsClaude /delete`.

## 8. Günlük kullanım komutları

| VDS'te (yönetici) | |
|---|---|
| `vdsagent` | sihirbaz/menü |
| `vdsagent status` | servis durumu |
| `vdsagent restart` | yeniden başlat |
| `vdsagent logs -n 100` · `vdsagent logs --audit -f` | ajan günlüğü · kim ne yaptı (JSON satırları) |
| `vdsagent clients` · `vdsagent revoke <ad>` | yetkili istemciler · erişimi anında kaldır |
| `vdsagent config` · `config set <anahtar> <değer>` | yapılandırma |
| `vdsagent harden --allow-ip <IP>` · `--any` | yalnızca bu IP'ler bağlanabilsin · kısıtı kaldır |
| `vdsagent doctor` | sağlık denetimi |
| `vdsagent pause [--reason "metin"]` · `vdsagent resume` | Claude'un erişimini durdur / yeniden aç (Durdur düğmesinin VDS'teki karşılığı) |
| `vdsagent agentuser …` | bağımsız Claude oturumu |

| PC'de | |
|---|---|
| `vdsctl` | sihirbaz/menü |
| `vdsctl ping` · `status` · `list` | bağlantı, durum (durdurulduysa belirtir), eşleşmeler |
| `vdsctl view` · `view --record` · `view --replay <klasör>` | canlı izleme penceresi, kayıtlı izleme, kayıttan oynatma |
| `vdsctl view --gui` | konsolsuz, uygulama gibi açılır (kısayolların kullandığı biçim) |
| `vdsctl gate` · `gate on` · `gate off` | uygulama kilidini gösterir / açar / kaldırır (bölüm 9) |
| `vdsctl exec "Get-Process"` · `exec --bg "<uzun iş>"` | komut / arka plan işi |
| `vdsctl put <yerel> <uzak>` · `get <uzak> <yerel>` · `ls <yol>` | dosya işlemleri |
| `vdsctl shot -o ekran.png` | ekran görüntüsü |
| `vdsctl wake` | masaüstünü uyandır |

Yapılandırma anahtarları (`vdsagent config set …`): `listen`, `allowed_ips`, `features.exec|files|desktop|clipboard` (`false` ile o özelliği tamamen kapatır), `file_roots` (dosya araçlarını klasörlerle sınırlar), `max_exec_output`, `default_run_as` (`user`|`system`), `auto_attach_console`, `agent_user` (bağımsız oturum hesabı; `vdsagent agentuser` ile yönetin), `helper_elevated`, `pair_ttl_minutes`, `public_host`. `listen` ve `public_host` için servisi yeniden başlatın; diğerleri birkaç saniye içinde uygulanır.

## 9. Canlı izleme uygulaması, Durdur düğmesi ve uygulama kilidi

**VdsBridge Canlı İzleyici**, Windows'ta sıradan bir uygulama gibi çalışır: Başlat menüsünde veya masaüstünde simgesine çift tıklarsınız (arama kutusuna "VdsBridge" yazmanız yeter; kurulmadıysa önce `vdsctl install`). Konsol penceresi açılmaz; bir hata olursa kutu içinde gösterilir. İkinci kez açmaya çalışırsanız "zaten açık" der. Pencereyi **kapatınca program da biter**.

### Uygulama kilidi: uygulama kapalıyken Claude bağlanamaz

Varsayılan ayar budur ve bilerek böyle seçilmiştir:

| Durum | Claude (MCP) ve `vdsctl` komutları |
|---|---|
| İzleyici uygulaması **açık** | VDS'e normal bağlanır; her şeyi pencerede izlersiniz |
| İzleyici uygulaması **kapalı** | VDS'e **hiç bağlanmaz**: bağlantı bile açılmaz. Claude "VDS APP CLOSED" görür ve size uygulamayı açmanızı söyler, tekrar denemez |

Yani izlemediğiniz sırada Claude VDS'te bir şey yapamaz; pencereyi kapatmak anahtarı kapatmaktır. Uygulamanın kendisi (Durdur düğmesi dahil) her zaman bağlanabilir.

```powershell
vdsctl gate           # kilit açık mı, izleyici şu an açık mı
vdsctl gate on        # kilidi (yeniden) aç
vdsctl gate off       # kilidi kaldır: izleyici kapalıyken de bağlanılır
```

* `gate off` yalnızca **kendi konsolunuzda**, soruyu elle yanıtlayarak çalışır; arka planda komut çalıştıran bir ajan bunu yapamaz. Ayar `%APPDATA%\VdsBridge\settings.json` dosyasındadır.
* Başsız makinelerde ve testlerde ortam değişkeni `VDS_GATE=0` kilidi o süreç için kapatır.
* Pencereyi kapatınca süreç biter. Yetim süreç kalmasın diye ek önlem: izleme sayfası kapandıktan 20 sn sonra (ya da hiç açılmadıysa 2 dk sonra) program kendiliğinden çıkar.
* **Dürüst sınır**: bu, Durdur düğmesi gibi bir **emniyet kilididir**, güvenlik duvarı değildir. Aynı Windows kullanıcısı olarak çalışan kötü niyetli bir program kilidi taklit edebilir ya da ayar dosyasını değiştirebilir. Amaç, ajan (Claude veya başkası) siz izlemezken çalışmasın ve kapatma düğmesi basit olsun. Gerçek yetki kesmek için VDS'te `vdsagent revoke <ad>` ya da `vdsagent pause` kullanın.
* Eşleştirme (`vdsctl pair`) kilide takılmaz; ilk kurulumda uygulamayı açmadan eşleşebilirsiniz.

### Pencere ve komut satırı

`vdsctl view` aynı pencereyi komut satırından açar (Edge veya Chrome'un `--app` kipi, ayrı bir profil klasörüyle):

```powershell
vdsctl view                       # varsayılan VDS; -s <ad> ile başka profil
vdsctl view --record              # açılır açılmaz oturumu da kaydet
vdsctl view --fps 5 --quality high
vdsctl view --replay "$env:APPDATA\VdsBridge\recordings\<kayıt klasörü>"
```

Pencerede şunlar görünür:

* **VDS ekranı** ve üzerinde **Claude'un fare imleci**: tıklamada halka, sürüklemede iz, kaydırmada ok; yazılan tuşlar ve "Claude şunu yapıyor" kutusu. İmleç, Claude'un gönderdiği eylemlere göre çizilir; VDS'in gerçek imleci değildir.
* **İşlem günlüğü** (sağ panel): ekran görüntüsü, tıklama, yazma, komut, dosya aktarımı, pencere işlemleri; kim istedi (MCP/CLI), ne kadar sürdü, hata var mı. "ekran görüntüleri" kutusu sık görüntü satırlarını gizler.
* **Durum çipleri**: bağlantı, masaüstü oturumu, Claude'un erişimi (açık/durduruldu).
* **Durdur** (kırmızı): Claude'un VDS'teki tüm işlemlerini hemen durdurur. Çalışan çağrılar iptal edilir, yeniler reddedilir; Claude bunu "kullanıcı durdurdu, tekrar deneme" olarak görür ve size sorar. **Devam et** düğmesi yeniden açar. VDS'in kendisinden de yapılabilir: `vdsagent pause [--reason "metin"]` / `vdsagent resume`.
* **Kayıt**: oturumu `…\VdsBridge\recordings\<profil>-<tarih>\` klasörüne yazar (`session.json`, `events.jsonl`, `frames\*.jpg`; en çok saniyede bir kare, 2 GiB sınırı). Yazılan metinler kayda **girmez** (yalnızca "[12 karakter]"); ekran görüntüleri girer, bu yüzden varsayılan olarak kapalıdır. Kaydı silmek klasörü silmektir.
* **Kalite** ve **Kare/sn** ayarları: ağ kullanımını belirler. Etkinlik yokken görüntü seyrek (1,5 sn) çekilir; pencere kapalıyken ve kayıt yokken VDS'ten hiç ekran görüntüsü istenmez.

Pencere **yalnızca izler**: fare veya klavye göndermez, VDS'e dosya veya komut yollamaz. Tek yazma işlemi Durdur/Devam et'tir.

`--no-open` pencere açmaz; yerel adresi (`http://127.0.0.1:<port>/?t=<anahtar>`) yazar, tarayıcıda siz açarsınız. Adres yalnızca bu PC'de ve komut çalıştığı sürece geçerlidir. Edge/Chrome bulunamazsa komut adresi yazıp bekler.

VDS'e bağlanılamıyorsa pencere hata nedenini ve "yeniden deneniyor…" bilgisini gösterir, bağlantı gelince kendiliğinden devam eder.

## 10. Güncelleme ve kaldırma

* **Güncelleme**: bölüm 1'deki komutu yeniden çalıştırın (en yeni sürümü indirir; sihirbazda "Bu exe ile güncelle"). Var olan servis güncellenir; sertifikalar, eşleşmeler ve yapılandırma korunur. `vdsctl view` ve Durdur düğmesi ajanın da güncel olmasını ister; eski ajana bağlanınca pencere bunu yazar. İkisini birlikte güncellemek en sorunsuzudur. PC tarafını güncellemek için yeni `vdsctl.exe` ile `vdsctl install` çalıştırmanız yeter (kısayollar ve PATH yenilenir; eşleşmeler korunur). Uygulama açıkken exe değiştirilemez: önce pencereyi kapatın.
* **Kaldırma (VDS)**: sihirbazda "Kaldır" veya `vdsagent uninstall` (servis ve güvenlik duvarı kuralı gider, durum klasörü kalır) / `vdsagent uninstall --purge --yes` (sertifikalar ve günlükler dahil her şey). Bağımsız oturum hesabı silinmez: `net user VdsClaude /delete`.
* **Kaldırma (PC)**: Ayarlar > Uygulamalar > VdsBridge, `vdsctl uninstall` veya `vdsctl uninstall --purge --yes` (eşleşmeleri ve özel anahtarları da siler). Claude'a eklediyseniz ayrıca `claude mcp remove vdsbridge`.

## 11. Sorun giderme

| Belirti | Çözüm |
|---|---|
| `vdsctl status` zaman aşımı / bağlanamıyor | VDS'te `vdsagent doctor`. Servis çalışıyor mu? Windows güvenlik duvarı kuralı var mı? **Sağlayıcı panelindeki güvenlik duvarında** TCP 47443 açık mı? `allowed_ips` kullanıyorsanız PC'nizin IP'si listede mi? |
| `eşleştirme dizesindeki … uyuşmuyor` / `jeton geçersiz` | Dize eksik kopyalanmış, süresi dolmuş (10 dk) veya kullanılmış: `vdsagent pair` ile yenisini alın |
| Çok sayıda hatalı eşleşme denemesi | Aynı IP'den 10 dakikada 5 hata sonrası eşleşme geçici engellenir; bekleyin |
| Ekran görüntüsü siyah / "oturum yok" | `vdsctl wake`. Kayıtlı kimlik bilgisi yoksa 5. bölümdeki komutla kaydedin. Bağımsız oturumdaysanız `vdsagent agentuser`: Claude'un hesabıyla bir kez girip pencereyi kapatmış olmalısınız |
| Uzak Masaüstü "uzak bilgisayarda başka bir bağlantı var" diyor veya bağlanır bağlanmaz düşüyor | Ajan 0.1.0'da kısa bir yarış vardı (oturumu tam siz bağlanırken konsola geri alıp bağlantınızı düşürüyordu); 0.2.0 oturumu 8 sn kesintisiz kopuk kalmadan almaz. Güncel `vdsagent.exe`'yi kurun (bölüm 10). Kesin çözüm: bağımsız oturum (bölüm 7) |
| Komutlar `ran_as: system` çıkıyor | Masaüstü yardımcısı hazır değil, ajan SYSTEM'e düştü. `vdsagent doctor` yardımcı durumunu gösterir; önce masaüstünü uyandırın |
| Kilit ekranı / UAC penceresi | Güvenli masaüstü uzaktan kontrol edilemez; makinede elle açın |
| Claude "PAUSED BY THE USER" / "durduruldu" diyor | Durdur'a basılmış (veya `vdsagent pause`). Pencerede **Devam et** ya da VDS'te `vdsagent resume`. `vdsctl` kasıtlı olarak devam etme komutu içermez |
| Claude "VDS APP CLOSED" diyor, `vdsctl ping` "izleme uygulaması kapalı" diyor | Uygulama kilidi (bölüm 9): "VdsBridge Canlı İzleyici"yi açın (Başlat menüsü / masaüstü / `vdsctl view`). Kapalıyken de bağlanılmasını isterseniz kendi konsolunuzda `vdsctl gate off` |
| `vdsctl view` penceresi açılmıyor | Edge veya Chrome gerekir. `vdsctl view --no-open` ile adresi alıp tarayıcıya yapıştırın |
| İzleme penceresinde "oturum yok" / siyah ekran | Normal `vdsctl wake` kuralları geçerli; pencere uyandırmaz, yalnızca durumu gösterir |
| Windows Defender veya SmartScreen dosyayı işaretledi | Exe'ler henüz **kod imzalı değil** ve servis kurup güvenlik duvarını değiştiren imzasız Go ikilileri sezgisel taramalara takılabilir. `irm`/`curl` ile inen dosya SmartScreen işareti taşımaz; tarayıcıdan inen taşır ("Yine de çalıştır"). Dosyanın SHA-256'sını `SHA256SUMS.txt` ile karşılaştırın; gerekirse `Add-MpPreference -ExclusionPath "C:\Program Files\VdsBridge"` |
| Port başka bir programda | `vdsagent config set listen 0.0.0.0:50443`, `vdsagent restart`, güvenlik duvarı için `vdsagent harden`, yeni dize için `vdsagent pair`; PC'de `vdsctl pair <dize> --name <aynı-ad>` profili yeni portla yeniler, eski istemci kaydını da `vdsagent clients` / `vdsagent revoke <ad>` ile silin |
| Saat farkı | TLS sertifika geçerliliği saate bağlıdır; VDS ve PC saatleri doğru olmalı |

## 12. Kaynaktan derleme

Derleme için ek bir şey kurmanız gerekmez; proje kendi taşınabilir Go'sunu `.tools\go` içinde taşır (yoksa PATH'teki Go 1.22+ kullanılır).

```powershell
.\scripts\build.ps1 -Test          # go vet + go test, sonra dist\vdsagent.exe, dist\vdsctl.exe, dist\SHA256SUMS.txt
.\scripts\build.ps1 -Version 0.2.1 # sürüm dizesini exe'lere yazar
```

Uçtan uca duman testi (yönetici gerekmez, servis kurmaz): `.\tests\smoke.ps1`; tek komut betiklerinin testi (yerel bir sunucuyla, hiçbir şey kurmaz): `.\tests\oneliner.ps1`.
