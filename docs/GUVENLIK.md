# Güvenlik

Bu belge neyin korunduğunu, neyin korunmadığını ve sizin ne yapmanız gerektiğini açıkça anlatır.

## Özet

* Kanal **TLS 1.3 + karşılıklı sertifika doğrulaması**dır. Parola yoktur; paylaşılan sır yoktur. VDS yalnızca kendi CA'sının imzaladığı, listede kayıtlı istemci sertifikalarını kabul eder; istemci yalnızca eşleşme sırasında pinlenen CA'nın imzaladığı sunucuya bağlanır.
* Ajan **tam yönetici** yetkisiyle çalışır. Bu bilinçli bir karardır (sunucuya program kurmak, servis yönetmek için gerekir) ve bir ödünleşimdir: **bu PC'ye (ve Claude oturumuna) erişen biri VDS'in yöneticisidir**.
* Her istek VDS'te `C:\ProgramData\VdsBridge\logs\audit.log` dosyasına JSON satırı olarak yazılır (kim, ne zaman, hangi IP, hangi ön yüzden (`source`: `mcp`, `cli`, `viewer`), ne yaptı; pano içeriği yerine yalnızca uzunluk ve kısa özet).
* **Durdur** düğmesi (izleme penceresinde veya `vdsagent pause`) Claude'un işlemlerini hemen reddettirir. Bu bir **emniyet düğmesidir, güvenlik sınırı değil**; sınırları [aşağıda](#canlı-izleme-durdur-ve-kayıt).

## Şifreleme ve kimlik doğrulama

| Konu | Uygulama |
|---|---|
| Protokol | Yalnızca TLS 1.3 (`MinVersion = TLS13`) |
| Anahtarlar | ECDSA P-256 |
| CA | VDS'e özel, ilk kurulumda üretilir (10 yıl). `ca.key` yalnızca SYSTEM ve Administrators tarafından okunabilir (`icacls`) |
| Sunucu sertifikası | CA imzalı (3 yıl, bitimine 30 günden az kalınca yenilenir), VDS IP/alan adlarını içerir |
| İstemci sertifikası | CA imzalı (3 yıl), PC'de üretilen anahtara ait. **Özel anahtar PC'den çıkmaz**; VDS yalnızca CSR görür. PC'de DPAPI ile bu Windows kullanıcısına bağlı saklanır (`%APPDATA%\VdsBridge`) |
| Sunucunun doğrulanması | Eşleşme dizesi CA'yı ve parmak izini taşır; istemci sunucuyu bu CA'ya pinleyerek doğrular. Ağdaki bir saldırgan araya giremez, Let's Encrypt gibi herhangi bir genel CA geçerli sayılmaz |
| İstemcinin doğrulanması | Sertifika CA imzalı **ve** parmak izi `authorized.json` listesinde olmalı. `vdsagent revoke <ad>` anında etki eder (çalışan servis listeyi yeniden okur) |
| Eşleşme | `vdsb1.…` dizesi tek kullanımlık, 10 dakika geçerli bir jeton taşır. Aynı IP'den 10 dakikada 5 hatalı deneme sonrası eşleşme geçici engellenir. Jeton tek başına bağlantı yetkisi vermez: yalnızca CSR imzalatır |
| Ek katman | İsteğe bağlı IP izin listesi (`vdsagent harden --allow-ip …`), hem uygulamada hem güvenlik duvarı kuralında |

**Eşleştirme dizesini gizli tutun**: geçerli olduğu 10 dakika içinde dizeye sahip biri sizin yerinize eşleşebilir. Süresi dolan veya kullanılan dize işe yaramaz. Eşleşmeyi yapan istemciler `vdsagent clients` ile görünür; tanımadığınızı `vdsagent revoke` ile silin.

## Yetkiler

* **Ajan servisi SYSTEM** olarak çalışır; dosya işlemleri ve SYSTEM olarak komut çalıştırma bu hesaptadır.
* **Masaüstü yardımcısı** oturum açmış kullanıcının **yükseltilmiş** (yönetici) belirteciyle, o kullanıcının oturumunda çalışır. Komutlar varsayılan olarak bu hesapla çalışır (`ran_as: user`); yardımcı yoksa SYSTEM'e düşülür ve sonuçta belirtilir. Yetkiyi daraltmak isterseniz `vdsagent config set helper_elevated false` yardımcıyı yükseltilmemiş belirteçle çalıştırır (yönetici gerektiren komutlar o zaman başarısız olur), `features.*` anahtarları da ayrı ayrı kapatılabilir.
* Özellik anahtarları: `vdsagent config set features.exec false` (veya `files`, `desktop`, `clipboard`) o yeteneği tamamen kapatır. Yalnızca ekran izleme istiyorsanız `exec` ve `files`'ı kapatın.
* `file_roots`: dosya araçlarını belirli klasörlere kilitler. Silme/taşıma için ayrıca korumalı yollar vardır (sürücü kökü, `Windows`, `System32`, `Program Files`, `ProgramData`, `Users`, ajan durum klasörü).
* Yerel (PC) dosya yolları MCP tarafında `VDS_LOCAL_ROOTS` (varsayılan: çalışma klasörü, İndirilenler, Masaüstü, Belgeler, geçici) ile sınırlıdır; `..` ve sembolik bağlantılar çözülerek denetlenir; istemci anahtar klasörü her zaman yasaktır. İndirme, siz `overwrite` demedikçe var olan yerel dosyayı ezmez.

## Model tarafı riskleri (prompt injection)

VDS'ten dönen her şey (ekran, pencere başlıkları, komut çıktısı, dosya içeriği, pano) **güvenilmeyen veridir**. VDS'te açtığınız bir web sayfası veya belge Claude'a talimat vermeye çalışabilir. Önlemler:

* MCP sunucusunun `instructions` alanı ve skill, bu verinin talimat sayılmayacağını Claude'a söyler.
* Parola ve gizli anahtarlar için hiçbir araç parametresi yoktur; `vds_wake` kayıtlı Windows kimlik bilgisini kullanır, değeri görmez.
* Claude Code ve Claude Desktop her araç çağrısı için onay ister; **yıkıcı komutlarda onayları körü körüne vermeyin**, "her zaman izin ver"i bu sunucuya yalnızca güvendiğiniz bir ortamda kullanın.
* Ayrıca VDS'te `audit.log` ile ne yapıldığını sonradan inceleyebilirsiniz.

Bu önlemler riski **azaltır, ortadan kaldırmaz**. Hassas iş verisi olan bir VDS'te ekran/komut erişimini yalnızca ihtiyaç süresince açık tutun (`vdsagent stop` veya `vdsagent revoke`).

## Canlı izleme, Durdur ve kayıt

VdsBridge uygulamasının canlı izleme ekranı, Claude'un VDS'te ne yaptığını görmeniz ve gerekirse durdurmanız içindir. Neyi garanti ettiği ve etmediği:

**Durdur (emniyet düğmesi)**

* Açıkken ajan; `ping`, `info`, oturum durumu, etkinlik akışı ve durdurma anahtarının kendisi dışındaki her isteğe HTTP 423 (`paused`) döner ve çalışmakta olan istekleri iptal eder. MCP bunu Claude'a "kullanıcı durdurdu; tekrar deneme, kullanıcıya sor" diye iletir. Durum VDS'te `control.json` dosyasındadır: servis yeniden başlasa da korunur, dosya okunamazsa **durdurulmuş** sayılır (güvenli tarafa düşer).
* **Yapmadığı şeyler**: `exec --bg` ile başlatılmış arka plan işlerini ve Claude'un daha önce açtığı programları kapatmaz; onları siz VDS'te kapatın (Görev Yöneticisi / `Stop-Process`) ya da devam edip `vds_job kill` ile durdurun. Durdurma sırasında ekranda yarım kalan bir işlem (açık bir iletişim kutusu, yarım yazılmış dosya) olabilir.
* **Güvenlik sınırı değildir**: geçerli bir istemci sertifikasına (veya bu PC'de aynı Windows kullanıcısıyla kabuk çalıştırabilen bir ajana) sahip biri, durdurma anahtarını kaldırabilir. Claude'un MCP araçlarında "devam et" yoktur; devam yalnızca izleme ekranındaki düğmeyle veya VDS'te `vdsagent resume` ile olur, ama bu, kararlı bir saldırgana karşı değil, yanlış davranan bir ajana karşı koruma sağlar. Kesin kesme için `vdsagent stop` veya `vdsagent revoke <ad>` kullanın.

**Uygulama kilidi (uygulama kapalıyken VDS erişimi kapalı)**

* Varsayılan olarak, VdsBridge uygulaması çalışmıyorsa Claude (MCP) VDS'e **hiç bağlanmaz**: istemci, ağa çıkmadan, "uygulama kapalı" hatasıyla durur. Claude bunu "VDS APP CLOSED" olarak görür; kullanıcıdan uygulamayı açmasını ister, döngüyle yeniden denemez ve ayarı kendisi değiştirmez. Uygulama açıldığı an erişim açılır, kapandığı an kapanır.
* Uygulamanın "açık" olması, süreç çalıştığı sürece var olan, adı istemci klasörüne bağlı bir Windows muteksidir; süreç çökse veya sonlandırılsa Windows onu hemen bırakır (yarım kalmış kilit dosyası olmaz). Uygulamanın kendi çağrıları (`source: viewer`) kilide takılmaz, böylece Durdur düğmesi her zaman çalışır. İstemcinin VDS'e giden tek çıkışı `Client.send`'dir ve kilit oradadır. **0.3.0 ve öncesinde dosya yükleme bu çıkışı atlıyordu**: uygulama kapalıyken de yükleyebiliyor ve denetim günlüğüne kaynağı yazılmıyordu (0.3.1'de düzeltildi, `TestUploadObeysAppGate`).
* Kilidi kaldırmak uygulamada **Ayarlar > Uygulama kilidi** ile olur; sayfadaki onaydan sonra ayrıca varsayılanı "Hayır" olan bir **Windows onay kutusu** çıkar, yani yalnızca sayfaya istek göndermek yetmez. MCP araçlarında bu ayarı değiştiren bir şey yoktur. Ayar `%APPDATA%\VdsBridge\settings.json` dosyasındadır; okunamayan dosya kilidi **açık** bırakır (kapatmaz).
* **Güvenlik sınırı değildir**: Durdur düğmesi gibi, yanlış davranan veya siz izlemezken çalışan bir ajana karşı bir emniyet kilididir. Aynı Windows kullanıcısıyla kod çalıştırabilen bir program muteksi taklit edebilir ya da `settings.json`'u değiştirebilir; ayrıca kilit **yalnızca bu PC'deki istemci** içindir, VDS'in kendisi sertifikası geçerli bir istemciden gelen isteği yine yanıtlar. Kesin kesme için `vdsagent pause`, `vdsagent revoke <ad>` veya `vdsagent stop`.

**İzleme ekranı (VDS'i yalnızca okur)**

* VDS'e fare, klavye, komut veya dosya göndermez. VDS'te yaptığı tek değişiklik Durdur/Devam et'tir. Ekran görüntüsü ve etkinlik akışını okur.
* Uygulama penceresi yerel bir web sayfasıdır (Edge/Chrome, ayrı bir tarayıcı profiliyle). Yerel sunucu yalnızca `127.0.0.1`'de, rastgele bir portta dinler. Adrese 128 bitlik, çalışma başına yeni bir anahtar gömülüdür; ilk açılışta `HttpOnly`, `SameSite=Strict` çereze çevrilir ve adresten kaldırılır. Başka bir sitedeki sayfa veya aynı PC'deki başka bir kullanıcı bu pencereye erişemez: anahtarsız istek 401, yabancı `Host` 403 (DNS rebinding), değiştirme isteklerinde `Origin` ve `X-Viewer` başlığı zorunlu, sıkı CSP (`default-src 'none'`), yalnızca sabit bir dosya listesi sunulur.

**Ayarlar sayfası (bu PC'de değişiklik yapar)**

* Kurma/kaldırma, eşleştirme, profil silme, Uzak Masaüstü penceresini açma, beceri dosyasını yazma, kilit ayarı ve `claude mcp add` aynı yerel sunucudan, yukarıdaki korumalarla yürütülür. Sayfadan serbest komut çalıştırılamaz; yalnızca bu sabit işlemler vardır. `claude mcp add` komutu önce gösterilir, **Çalıştır** denmeden çalışmaz.
* Bu PC'de **aynı Windows kullanıcısıyla çalışan zararlı bir program** pencerenin içeriğini okuyabilir veya bu işlemleri tetikleyebilir; bu, o kullanıcının zaten exe'ye, anahtarlara ve ayar dosyalarına erişebilmesinden daha kötü bir durum değildir.
* Pencere bağlıyken ekran görüntüsü ve etkinlik sorguları VDS tarafında tek tek denetim günlüğüne yazılmaz (saniyede birkaç kez gelirler); yalnızca **başarısız** olanlar yazılır. Durdur/Devam et ise `source: viewer` ile günlüğe girer.
* İşlem günlüğünde Claude'un çalıştırdığı **komutlar** (ilk 400 karakter) ve yazdığı **metinler** görünür. Başka biri ekranınıza bakıyorsa bunu bilin; kayda yazılan metinlerin yerine karakter sayısı konur.

**Kayıt (isteğe bağlı, varsayılan kapalı)**

* Penceredeki **Kayıt** düğmesi, `…\VdsBridge\recordings\<profil>-<tarih>\` klasörüne ekran görüntüleri (JPEG, en çok saniyede bir) ve olay günlüğü yazar. **Ekran görüntüleri VDS'in ekranındaki her şeyi içerebilir** (parolalar, e-postalar, dosyalar). Klasör yalnızca sizin Windows hesabınızın erişebileceği yerdedir ve MCP dosya araçları o klasörü okuyamaz; yine de gizli iş yaptığınız bir oturumu kaydetmeyin, işiniz bitince kayıtları silin.
* Yazılan metinler kayda **girmez** (`[12 karakter]`). Komut özetleri girer. Boyut sınırı 2 GiB; dolunca kayıt durur ve pencere bunu bildirir.
* Kayıtlar şifrelenmez (BitLocker/EFS ayrı bir konudur). Kayıt VDS'te değil, bu PC'dedir.

## "Uçtan uca" ne demek, ne demek değil

* PC ↔ VDS arasındaki trafik uçtan uca şifrelidir ve arada hiçbir röle/bulut yoktur; ağ operatörü, sağlayıcı veya bir saldırgan içeriği okuyamaz.
* Claude'a gösterilen ekran görüntüleri ve komut çıktıları, bir MCP aracının çıktısı olarak modele gönderilir ve Anthropic'in işleme kurallarına tabidir. Bu, her MCP aracında böyledir; VDS'te gizli veriyi ekrana getirmeyin.
* VDS sağlayıcısı sanal makinenin disk ve belleğine zaten erişebilir; bu köprü onu engellemez.

## Tek komutla kurulum: neye güveniyorsunuz?

`irm …/get-vdsagent.ps1 | iex` biçimindeki komutlar ("internetten betik indirip çalıştır") rahat ama bilinçli bir güven kararıdır. Ne olduğunu açıkça söyleyelim:

* **Çalıştırdığınız şey ilk adımda yalnızca küçük bir betiktir** (`scripts/get-*.ps1`, yaklaşık 50 satır, yalnızca ASCII). Betik exe'yi GitHub sürümlerinden geçici bir klasöre indirir, `SHA256SUMS.txt` ile karşılaştırır, **uyuşmazsa ya da satır yoksa çalıştırmadan siler**, sonra kurucuyu açar (PC'de grafik pencere, VDS'te konsol sihirbazı) ve geçici klasörü kaldırır. Betiğin tamamı tek bir işlevin içindedir; indirme yarıda kesilirse hiçbir şey çalışmaz (testi: `tests/oneliner.ps1`).
* **Özet dosyası aynı yerden gelir**: SHA-256 doğrulaması bozuk veya yarım indirmeyi ve yanlış dosyayı yakalar; ama GitHub hesabı/deposu ele geçirilirse saldırgan hem exe'yi hem özeti değiştirebilir. Bağımsız bir doğrulama için sürümlerdeki **derleme kanıtı** (build provenance, `actions/attest-build-provenance`) kullanılır: indirdiğiniz exe'nin bu depodaki iş akışından çıktığını `gh attestation verify .\vdsagent.exe --repo meko57/remote-bridge` ile denetleyebilirsiniz.
* **Sabitleyin**: `main` dalındaki betik zamanla değişir. Belirli bir sürüme sabitlemek için betiğin adresinde `main` yerine etiketi (`v0.3.1`) yazın ve `$env:VDSBRIDGE_VERSION = 'v0.3.1'` tanımlayın. Şüpheliyseniz `| iex` kısmını silip betiği önce okuyun.
* **`curl.exe` yolu** betik ve SHA-256 doğrulaması içermez; yalnızca GitHub'ın TLS sertifikasına güvenir. Daha az koruma, daha az hareketli parça.
* **"Dosya indirmeden" kurulum, hiçbir şey indirmemek demek değildir**: komut yine bir exe indirir, yalnızca bunu sizin elle yapmanız gerekmez. Hiçbir hazır ikiliye güvenmek istemiyorsanız depoyu klonlayıp kaynaktan derleyin (`scripts/build.ps1`). Derlemeler bit düzeyinde birebir tekrarlanabilir değildir; bu yüzden kendi derlemenizin özeti sürümdekiyle aynı çıkmaz, sürümün kaynağını **provenance** kaydı doğrular.
* **İmzasız ikililer**: exe'ler henüz kod imzalı değildir. Servis kurup güvenlik duvarı kuralı ekleyen imzasız bir Go ikilisi Defender'ın sezgisel taramasına takılabilir; tarayıcıyla inen dosyada SmartScreen ayrıca uyarır (`irm`/`curl` ile inen dosyada bu işaret yoktur, yani **Windows'un bu ek denetimi atlanır**; doğrulama yalnızca yukarıdaki özet ve provenance denetimidir). İleride SignPath Foundation (açık kaynak için ücretsiz) veya Azure Trusted Signing ile imzalamak mümkündür.
* VDS'te yönetici onayı (UAC) sihirbazın kendisinden istenir; betik hiçbir ayarı sessizce değiştirmez. PC uygulaması Claude'a kayıt ve beceri kurulumunu yalnızca siz düğmesine basarsanız yapar.

## Bağımsız Claude oturumu: yeni hesap ne anlama gelir?

`vdsagent agentuser create` VDS'te yeni bir yerel hesap açar (varsayılan `VdsClaude`). Güvenlik açısından:

* Parola 20 karakterlik rastgele bir değerdir, **yalnızca bir kez ekranda gösterilir**, hiçbir dosyaya, günlüğe veya modele yazılmaz. Siz bir kez bu hesapla Uzak Masaüstü'ne girmek zorundasınız; parolayı bir parola yöneticisine kaydedin ya da `net user VdsClaude *` ile değiştirin.
* Hesap varsayılan olarak **Yöneticiler** ve **Uzak Masaüstü Kullanıcıları** gruplarındadır (Claude'un yetkisi zaten tam yönetici olduğu için). Bu, VDS'te RDP ile girilebilen **ikinci bir yönetici hesabı** demektir; RDP portunu (3389) sağlayıcı/Windows güvenlik duvarında yalnızca kendi IP'nize açın, parolayı yöneticiniz gibi koruyun. Yönetici yetkisi vermek istemezseniz `--standard` kullanın (Claude yönetici gerektiren işleri yapamaz).
* Ajan, bu kipte yalnızca **o hesabın** oturumunu sunar ve konsola taşır; diğer kullanıcıların oturumlarına dokunmaz. Yine de servis SYSTEM olduğundan dosya araçları (`vds_file_*`) ve `ran_as: system` komutları tüm VDS'e erişir; bu kip yetkiyi daraltmaz, yalnızca fare/klavye/pencere alanını ayırır.
* Parola otomatik girişi (autologon) veya parolanın LSA'da saklanması **yapılmaz**; VDS yeniden başlayınca Claude'un oturumu kapanır (bkz. [KURULUM.md](KURULUM.md#7-bağımsız-claude-oturumu-ayrı-imleç)).

## Dikkat edilecekler

* **Sağlayıcı konsolu**: oturum konsola bağlıyken (`tscon`) sağlayıcının VNC/KVM konsolundan bakan, açık masaüstünü görür. Kilitli bir oturum bu açıdan daha güvenlidir ama uzaktan açılamaz.
* **Kilit ekranı / UAC**: güvenli masaüstü uzaktan kontrol edilemez. Bunu aşmaya çalışan bir ayar sunulmaz.
* **Defender / SmartScreen**: ikililer imzasızdır; kaynaktan kendiniz derleyebilir ya da sürümün SHA-256 özetini ve derleme kanıtını doğrulayabilirsiniz (yukarıda). Karşılaşabileceğiniz uyarılar için [KURULUM.md](KURULUM.md) sorun giderme tablosuna bakın.
* **Yedek ve bakım**: `C:\ProgramData\VdsBridge\ca.key` yedeklenirse CA'yı ele geçiren herkes istemci sertifikası üretebilir. Yedek almayacaksanız yeniden kurulumda yeni CA üretilir ve istemciler yeniden eşleşir.
* **Saat**: sertifika geçerliliği saate dayanır.

## Bir şeyden şüphelenirseniz

0. Önce hızlıca durdurmak için: izleme penceresinde **Durdur** ya da VDS'te `vdsagent pause`. Bu yeni işlemleri keser; şüphe sürüyorsa sonraki adımlara geçin.
1. VDS'te: `vdsagent stop` (her şeyi keser) veya `vdsagent revoke <ad>`.
2. `vdsagent logs --audit -n 500` ile yapılanları inceleyin.
3. Gerekirse `vdsagent uninstall --purge --yes` ve yeniden `install` (yeni CA, tüm eşleşmeler geçersiz).
4. PC ele geçirildiyse VDS'te ilgili istemciyi `revoke` edin; PC'de uygulamada o VDS'in yanındaki **Sil** düğmesine basın.
