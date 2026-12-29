# Kurulum

İki taraf var:

* **Bu PC**: `vdsctl.exe`, **pencereli bir uygulama** (grafik kurucu, eşleştirme, canlı izleme). Komut satırı yoktur. Claude de MCP sunucusu olarak aynı dosyayı arka planda başlatır.
* **VDS**: `vdsagent.exe`, **konsol programı** (hafif kalsın diye) ve Windows servisi.

İkisi de **tek bir exe**dir; ayrıca zip veya kurulum paketi yoktur.

## 0. Önkoşullar

* VDS: Windows Server 2022 (diğer 64 bit Windows sürümleri de çalışmalı), yönetici hesabı, Uzak Masaüstü ile erişim.
* VDS'in dışarıdan erişilebilir bir **genel IP**'si veya alan adı ve **TCP 47443** portu (değiştirilebilir). Sağlayıcınızın web panelinde de güvenlik duvarı varsa orada da bu porta izin verin.
* PC: Windows 10/11, Microsoft Edge veya Google Chrome (uygulama penceresi bununla çizilir). PC tarafı kurulumu **yönetici istemez** (kendi kullanıcı klasörünüze kurulur).

## 1. Tek komutla kurulum (önerilen)

Hiçbir dosyayı elle indirmeniz gerekmez: komut, exe'yi GitHub sürümünden geçici bir klasöre indirir, `SHA256SUMS.txt` ile **doğrular** (uyuşmazsa çalıştırmaz), kurucuyu başlatır ve işi bitince geçici klasörü siler.

**PC'de** (PowerShell):

```powershell
irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsctl.ps1 | iex
```

Kurulum penceresi açılır (bölüm 2). PowerShell penceresi, kurucu kapanana kadar bekler.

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

Belirli bir sürüme sabitlemek (önerilir; `main` değişebilir) için: `$env:VDSBRIDGE_VERSION = 'v0.3.1'` yazıp aynı komutu çalıştırın ve betik adresindeki `main` yerine `v0.3.1` koyun. Çalıştırmadan önce betiği okumak için komuttaki `| iex` kısmını silin: betik ekrana yazılır.

Neye güvendiğiniz ve sınırları: [GUVENLIK.md](GUVENLIK.md#tek-komutla-kurulum-neye-güveniyorsunuz).

Komut kullanmak istemezseniz [Releases](https://github.com/meko57/remote-bridge/releases/latest) sayfasından `vdsctl.exe` (PC) ve `vdsagent.exe` (VDS) dosyalarını indirip **çift tıklayın**; aynı kurucular açılır. İndirdiğiniz dosyayı `Get-FileHash .\vdsctl.exe` ile `SHA256SUMS.txt`'ye karşı denetleyebilirsiniz.

## 2. PC: grafik kurucu

Pencerede **Kur**'a basın. Üç seçenek işaretli gelir:

| Seçenek | Ne olur |
|---|---|
| (her zaman) | `vdsctl.exe` → `%LOCALAPPDATA%\Programs\VdsBridge\` |
| Başlat menüsüne ekle | "VdsBridge" kısayolu; arama kutusuna "VdsBridge" yazınca da çıkar |
| Masaüstüne kısayol koy | masaüstünde "VdsBridge" |
| Ayarlar › Uygulamalar listesinde göster | Windows'tan kaldırabilmek için girdi |

Yönetici yetkisi istenmez, PATH değiştirilmez. Kurulumdan sonra **Uygulamayı aç** düğmesi kurulu kopyayı başlatır. "Kurmadan kullan" ile indirdiğiniz dosyadan da çalıştırabilirsiniz (Claude'a eklemek için kurmak gerekir; geçici klasördeki dosya silinir).

## 3. VDS sihirbazı (`vdsagent.exe`)

Windows onayı (UAC) istenir, sonra yönetici penceresinde sihirbaz açılır. Kurulu değilse şunları sorar (varsayılanlar köşeli parantezde):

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

## 4. Eşleşme ve Claude'a bağlama (uygulamada)

**Eşleşme.** "VDS ile eşleş" bölümüne `vdsb1.…` dizesini yapıştırın (satır sonları sorun olmaz), isterseniz bir ad verin, **Eşleştir**'e basın. **Sına** düğmesi bağlantıyı, VDS'in sürümünü ve masaüstünün hazır olup olmadığını gösterir. Birden çok VDS ekleyebilirsiniz; **İzle** ekrandakini, **Varsayılan yap** Claude'un adsız çağrılarda kullandığını seçer.

Eşleşme sırasında PC'de bir anahtar çifti üretilir; VDS'e yalnızca sertifika isteği (CSR) gider, **özel anahtar PC'den çıkmaz** ve DPAPI ile bu Windows kullanıcısına bağlı saklanır. Profiller `%APPDATA%\VdsBridge` altındadır (`VDSBRIDGE_CLIENT_HOME` ile değiştirilebilir).

**Claude'a bağlama.** Bu adımı **siz** yaparsınız; uygulama hiçbir yapılandırmayı kendiliğinden değiştirmez. "Claude'a bağla" bölümünde ajanınızın sekmesini seçin:

* **Claude Code**: **Claude Code'a ekle** düğmesi çalıştırılacak komutu gösterir; **Çalıştır** demeden hiçbir şey olmaz. Elle yapmak isterseniz:

  ```powershell
  claude mcp add --scope user vdsbridge -- "$env:LOCALAPPDATA\Programs\VdsBridge\vdsctl.exe" mcp
  ```

* **Diğer ajanlar**: gösterilen ayarı **Kopyala** ile alıp ilgili dosyaya yapıştırın ([AJANLAR.md](AJANLAR.md)).
* **Beceri dosyasını kur**: Claude'a araçları nasıl kullanacağını öğreten dosyayı `~\.claude\skills\vds-bridge\SKILL.md` olarak yazar. Elinizle değiştirdiğiniz bir dosyanın üzerine sormadan yazmaz.

Kayıttan sonra Claude'u yeniden başlatın, **VdsBridge penceresini açık tutun** ve "VDS'imin durumuna bak" deyin.

Yerel dosya araçları (`vds_file_upload/download`) varsayılan olarak yalnızca çalışma klasörü, İndirilenler, Masaüstü, Belgeler ve geçici klasörle sınırlıdır. Genişletmek için ortam değişkeni: `VDS_LOCAL_ROOTS=D:\projeler;D:\paylaşım`.

## 5. Ekran kontrolü ve "uyandırma"

Ekran, fare ve klavye bir **oturum** ister. Uzak Masaüstü penceresini kapattığınızda oturum "kopuk" kalır; Windows kopuk oturumu çizmeyi bırakır ve ekran görüntüsü siyah gelir. VdsBridge bunu üç katmanla çözer:

1. **Kendiliğinden**: oturum **8 saniye kesintisiz kopuk kalırsa** ajan oturumu `tscon <id> /dest:console` ile konsola bağlar. (Bekleme, sizin Uzak Masaüstü'ne yeniden bağlanmanızı bozmamak içindir; bkz. [MIMARI.md](MIMARI.md).) Kapatmak: `vdsagent config set auto_attach_console false`.
2. **`vds_wake`** (Claude'un aracı): aynı işi isteğe bağlı yapar. Hiç oturum yoksa (VDS yeni açıldı) PC'de `mstsc` ile Uzak Masaüstü oturumu açar, ajan oturumu konsola alır, mstsc kapanır.
3. **Otomatik**: masaüstü aracı "oturum yok" hatası alırsa MCP sunucusu `vds_wake`'i bir kez dener (en çok 90 sn'de bir). Kapatmak: `VDS_AUTO_WAKE=0` ortam değişkeni.

Uyandırmanın oturum açabilmesi için Windows'ta **kayıtlı kimlik bilgisi** gerekir. Uygulamada VDS'in yanındaki **RDP girişi** düğmesi Windows'un kendi Uzak Masaüstü penceresini açar; giriş yaparken **"Kimlik bilgilerimi anımsa"**yı işaretleyin. Parolayı Windows saklar; VdsBridge parolayı görmez, MCP araçlarında parola parametresi yoktur. Bağımsız oturum kullanıyorsanız (bölüm 7) kaydedilecek kimlik Claude'un hesabıdır.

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
| Uzak Masaüstü'ne girince | Aynı masaüstüne bağlanırsınız; Claude'un açtığı pencereleri görürsünüz | Kendi ayrı masaüstünüze girersiniz, Claude'unkine dokunmazsınız (onu VdsBridge uygulamasından izlersiniz) |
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
3. 8–10 saniye sonra ajan bu oturumu VDS konsoluna taşır; Claude orada çalışır. `vdsagent agentuser` (VDS'te) ve uygulamadaki **Sına** doğrular.

Sonrasında kendi hesabınızla istediğiniz zaman girip çıkabilirsiniz. VDS yeniden başlarsa Claude'un oturumu kapanır; `vds_wake` (Claude'un hesabının kimliği Windows'ta kayıtlıysa, bölüm 5) onu yeniden açar, yoksa yukarıdaki iki adımı yineleyin.

Bilmeniz gerekenler:

* Oturum sayısı: Windows Server varsayılanı **2 eşzamanlı Uzak Masaüstü** oturumudur (yönetim amaçlı). Claude'unkine konsol olarak taşındığı için kendi oturumunuz + bir tane daha rahatça sığar.
* Claude'un hesabı **Yöneticiler grubundadır** (tam yönetim için; `--standard` ile vermezsiniz) ve Uzak Masaüstü Kullanıcıları grubundadır. Parola uzun ve rastgeledir; yine de bu, VDS'te Uzak Masaüstü ile girilebilen **ikinci bir yönetici hesabı** demektir: RDP portunu IP ile kısıtlayın ([GUVENLIK.md](GUVENLIK.md)).
* Claude başka bir kullanıcı profilinde çalıştığı için sizin masaüstünüz ve açık programlarınız onun değildir; yönetici olduğundan `C:\Users\<siz>\…` dosyalarına `vds_exec`/dosya araçlarıyla erişebilir.
* Parolayı unutursanız: `net user VdsClaude *` (yeni parola sorar).
* Geri almak: `vdsagent agentuser off`; hesabı silmek için `net user VdsClaude /delete`.

## 8. VDS'te günlük komutlar ve yapılandırma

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

PC'de komut yoktur; her şey uygulamadadır.

Yapılandırma anahtarları (`vdsagent config set …`): `listen`, `allowed_ips`, `features.exec|files|desktop|clipboard` (`false` ile o özelliği tamamen kapatır), `file_roots` (dosya araçlarını klasörlerle sınırlar), `max_exec_output`, `default_run_as` (`user`|`system`), `auto_attach_console`, `agent_user` (bağımsız oturum hesabı; `vdsagent agentuser` ile yönetin), `helper_elevated`, `pair_ttl_minutes`, `public_host`. `listen` ve `public_host` için servisi yeniden başlatın; diğerleri birkaç saniye içinde uygulanır.

## 9. Uygulama: canlı izleme, Durdur ve uygulama kilidi

**VdsBridge**, Windows'ta sıradan bir uygulama gibi çalışır: Başlat menüsünden veya masaüstünden açarsınız. Kurulu ve eşleşmişse doğrudan **canlı izlemeyle** açılır; **Ayarlar** düğmesi eşleşme, Claude bağlantısı, kilit, kayıtlar ve kaldırma sayfasına götürür. İkinci kez açmaya çalışırsanız "zaten açık" der. Pencereyi **kapatınca program da biter**.

### Uygulama kilidi: uygulama kapalıyken Claude bağlanamaz

Varsayılan ayar budur ve bilerek böyle seçilmiştir:

| Durum | Claude (MCP) |
|---|---|
| VdsBridge penceresi **açık** | VDS'e normal bağlanır; her şeyi pencerede izlersiniz |
| VdsBridge penceresi **kapalı** | VDS'e **hiç bağlanmaz**: bağlantı bile açılmaz. Claude "VDS APP CLOSED" görür ve size uygulamayı açmanızı söyler, tekrar denemez |

Yani izlemediğiniz sırada Claude VDS'te bir şey yapamaz; pencereyi kapatmak anahtarı kapatmaktır. Uygulamanın kendisi (Durdur düğmesi dahil) her zaman bağlanabilir.

* Kilidi kaldırmak için: **Ayarlar > Uygulama kilidi > Kilidi kapat…**. Sayfadaki sorudan sonra ayrıca bir **Windows onay kutusu** çıkar. Aynı yerden yeniden açılır. Ayar `%APPDATA%\VdsBridge\settings.json` dosyasındadır.
* Başsız makinelerde ve testlerde ortam değişkeni `VDS_GATE=0` kilidi o süreç için kapatır.
* Yetim süreç kalmasın diye ek önlem: sayfa kapandıktan 20 sn sonra (ya da hiç açılmadıysa 2 dk sonra) program kendiliğinden çıkar.
* **Dürüst sınır**: bu, Durdur düğmesi gibi bir **emniyet kilididir**, güvenlik duvarı değildir. Aynı Windows kullanıcısı olarak çalışan kötü niyetli bir program kilidi taklit edebilir ya da ayar dosyasını değiştirebilir. Amaç, ajan (Claude veya başkası) siz izlemezken çalışmasın ve kapatma düğmesi basit olsun. Gerçek yetki kesmek için VDS'te `vdsagent revoke <ad>` ya da `vdsagent pause` kullanın.
* Eşleştirme kilide takılmaz.

### Canlı izleme ekranında

* **VDS ekranı** ve üzerinde **Claude'un fare imleci**: tıklamada halka, sürüklemede iz, kaydırmada ok; yazılan tuşlar ve "Claude şunu yapıyor" kutusu. İmleç, Claude'un gönderdiği eylemlere göre çizilir; VDS'in gerçek imleci değildir.
* **İşlem günlüğü** (sağ panel): ekran görüntüsü, tıklama, yazma, komut, dosya aktarımı, pencere işlemleri; kim istedi, ne kadar sürdü, hata var mı. "ekran görüntüleri" kutusu sık görüntü satırlarını gizler.
* **Durum çipleri**: bağlantı, masaüstü oturumu, Claude'un erişimi (açık/durduruldu).
* **Durdur** (kırmızı): Claude'un VDS'teki tüm işlemlerini hemen durdurur. Çalışan çağrılar iptal edilir, yeniler reddedilir; Claude bunu "kullanıcı durdurdu, tekrar deneme" olarak görür ve size sorar. **Devam et** düğmesi yeniden açar. VDS'in kendisinden de yapılabilir: `vdsagent pause [--reason "metin"]` / `vdsagent resume`.
* **Kayıt**: oturumu `…\VdsBridge\recordings\<profil>-<tarih>\` klasörüne yazar (`session.json`, `events.jsonl`, `frames\*.jpg`; en çok saniyede bir kare, 2 GiB sınırı). Yazılan metinler kayda **girmez** (yalnızca "[12 karakter]"); ekran görüntüleri girer, bu yüzden varsayılan olarak kapalıdır. Kayıtlar **Ayarlar > Kayıtlar > Oynat** ile izlenir; kaydı silmek klasörü silmektir.
* **Kalite** ve **Kare/sn** ayarları: ağ kullanımını belirler. Etkinlik yokken görüntü seyrek (1,5 sn) çekilir; ekran değişmediyse görüntü yeniden gönderilmez. Pencere kapalıyken, simge durumundayken veya tamamen örtülüyken (kayıt da yoksa) VDS'ten hiç ekran görüntüsü istenmez; pencere yeniden görününce hemen tazelenir.

İzleme ekranı **yalnızca izler**: fare veya klavye göndermez, VDS'e dosya veya komut yollamaz. Tek yazma işlemi Durdur/Devam et'tir.

VDS'e bağlanılamıyorsa pencere hata nedenini ve "yeniden deneniyor…" bilgisini gösterir, bağlantı gelince kendiliğinden devam eder.

## 10. Güncelleme ve kaldırma

* **Güncelleme (PC)**: önce VdsBridge penceresini kapatın, sonra bölüm 1'deki PC komutunu yeniden çalıştırıp **Güncelle**'ye basın. Eşleşmeler korunur. 0.2 sürümünün PATH girdisi ve eski kısayolları temizlenir. Claude açıksa yeni sürümü kullanması için yeniden başlatın.
* **Güncelleme (VDS)**: bölüm 1'deki VDS komutunu yeniden çalıştırın; sihirbazda "Bu exe ile güncelle". Sertifikalar, eşleşmeler ve yapılandırma korunur. Canlı izleme ve Durdur düğmesi ajanın da güncel olmasını ister; eski ajana bağlanınca pencere bunu yazar. İkisini birlikte güncellemek en sorunsuzudur.
* **Kaldırma (VDS)**: sihirbazda "Kaldır" veya `vdsagent uninstall` (servis ve güvenlik duvarı kuralı gider, durum klasörü kalır) / `vdsagent uninstall --purge --yes` (sertifikalar ve günlükler dahil her şey). Bağımsız oturum hesabı silinmez: `net user VdsClaude /delete`.
* **Kaldırma (PC)**: Windows **Ayarlar > Uygulamalar > VdsBridge** ya da uygulamada **Ayarlar > Kaldır**. İsterseniz eşleşmeler ve özel anahtarlar da silinir. Claude'a eklediyseniz ayrıca `claude mcp remove vdsbridge`.

## 11. Sorun giderme

| Belirti | Çözüm |
|---|---|
| **Sına** zaman aşımı / bağlanamıyor | VDS'te `vdsagent doctor`. Servis çalışıyor mu? Windows güvenlik duvarı kuralı var mı? **Sağlayıcı panelindeki güvenlik duvarında** TCP 47443 açık mı? `allowed_ips` kullanıyorsanız PC'nizin IP'si listede mi? |
| `eşleştirme dizesindeki … uyuşmuyor` / `jeton geçersiz` | Dize eksik kopyalanmış, süresi dolmuş (10 dk) veya kullanılmış: VDS'te `vdsagent pair` ile yenisini alın |
| Çok sayıda hatalı eşleşme denemesi | Aynı IP'den 10 dakikada 5 hata sonrası eşleşme geçici engellenir; bekleyin |
| Ekran görüntüsü siyah / "oturum yok" | Claude'a "masaüstünü uyandır" deyin (`vds_wake`). Kayıtlı kimlik bilgisi yoksa **RDP girişi** ile kaydedin (bölüm 5). Bağımsız oturumdaysanız VDS'te `vdsagent agentuser`: Claude'un hesabıyla bir kez girip pencereyi kapatmış olmalısınız |
| Uzak Masaüstü "uzak bilgisayarda başka bir bağlantı var" diyor veya bağlanır bağlanmaz düşüyor | Ajan 0.1.0'da kısa bir yarış vardı (oturumu tam siz bağlanırken konsola geri alıp bağlantınızı düşürüyordu); 0.2.0 ve sonrası oturumu 8 sn kesintisiz kopuk kalmadan almaz. Güncel `vdsagent.exe`'yi kurun (bölüm 10). Kesin çözüm: bağımsız oturum (bölüm 7) |
| Komutlar `ran_as: system` çıkıyor | Masaüstü yardımcısı hazır değil, ajan SYSTEM'e düştü. `vdsagent doctor` yardımcı durumunu gösterir; önce masaüstünü uyandırın |
| Kilit ekranı / UAC penceresi | Güvenli masaüstü uzaktan kontrol edilemez; makinede elle açın |
| Claude "PAUSED BY THE USER" diyor | Durdur'a basılmış (veya `vdsagent pause`). Pencerede **Devam et** ya da VDS'te `vdsagent resume` |
| Claude "VDS APP CLOSED" diyor | Uygulama kilidi (bölüm 9): Başlat menüsünden ya da masaüstünden **VdsBridge**'i açın |
| Uygulama penceresi açılmıyor | Microsoft Edge veya Google Chrome gerekir |
| İzleme penceresinde "oturum yok" / siyah ekran | Uyandırma kuralları geçerli (bölüm 5); pencere uyandırmaz, yalnızca durumu gösterir |
| Windows Defender veya SmartScreen dosyayı işaretledi | Exe'ler henüz **kod imzalı değil** ve servis kurup güvenlik duvarını değiştiren imzasız Go ikilileri sezgisel taramalara takılabilir. `irm`/`curl` ile inen dosya SmartScreen işareti taşımaz; tarayıcıdan inen taşır ("Yine de çalıştır"). Dosyanın SHA-256'sını `SHA256SUMS.txt` ile karşılaştırın; gerekirse VDS'te `Add-MpPreference -ExclusionPath "C:\Program Files\VdsBridge"` |
| Port başka bir programda | VDS'te `vdsagent config set listen 0.0.0.0:50443`, `vdsagent restart`, güvenlik duvarı için `vdsagent harden`, yeni dize için `vdsagent pair`; uygulamada yeni dizeyi **aynı adla** eşleştirin, eski istemci kaydını da VDS'te `vdsagent clients` / `vdsagent revoke <ad>` ile silin |
| Saat farkı | TLS sertifika geçerliliği saate bağlıdır; VDS ve PC saatleri doğru olmalı |

## 12. Kaynaktan derleme

Derleme için ek bir şey kurmanız gerekmez; proje kendi taşınabilir Go'sunu `.tools\go` içinde taşır (yoksa PATH'teki Go 1.22+ kullanılır).

```powershell
.\scripts\build.ps1 -Test          # go vet + go test, sonra dist\vdsagent.exe, dist\vdsctl.exe, dist\SHA256SUMS.txt
.\scripts\build.ps1 -Version 0.3.1 # sürüm dizesini exe'lere yazar
.\scripts\build.ps1 -Out dist\deneme   # başka klasöre derler (dist\vdsctl.exe çalışırken)
```

Derleme ayrıca `dist\dev\vdsctl-dev.exe` üretir: yalnızca testler ve sorun giderme için konsol aracıdır, yayınlanmaz.

Uçtan uca duman testi (yönetici gerekmez, servis kurmaz): `.\tests\smoke.ps1`; tek komut betiklerinin testi (yerel bir sunucuyla, hiçbir şey kurmaz): `.\tests\oneliner.ps1`.
