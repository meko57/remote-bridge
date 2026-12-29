# VdsBridge

**EN:** an end-to-end encrypted bridge that lets Claude (and other MCP agents) operate a remote Windows Server VDS like "computer use": screenshots, mouse and keyboard, shell commands, background jobs and file transfer. Two small Go executables: `vdsagent.exe`, a console program that runs on the VDS as a Windows service, and `vdsctl.exe`, a windowed app on your PC (graphical installer, pairing, live viewer with a Stop button, and the MCP server). Mutual TLS 1.3 with a private CA and one-command installs. While the app is closed, Claude cannot reach the VDS at all (an interlock you can turn off). Documentation is in Turkish; the tool descriptions the model sees are in English.

---

Windows Server VDS'inizi Claude'un (ve MCP destekleyen diğer ajanların) "computer use" gibi kontrol edebilmesi için uçtan uca şifreli köprü: **ekran görüntüsü, fare/klavye, komut çalıştırma, arka plan işleri ve dosya transferi**.

```
Claude / Codex / Cursor …  ──stdio MCP──>  vdsctl.exe (PC)  ══ mTLS 1.3 (özel CA) ══>  vdsagent.exe (VDS, Windows servisi)
                                                                                          └─ oturum yardımcısı (ekran, fare, klavye)
```

* **PC'de yalnızca pencere, VDS'te yalnızca konsol** (Go, çalışma zamanı kurulumu yok). `vdsctl.exe` grafik kurucusu ve uygulaması olan pencereli bir programdır: komut satırı yoktur, konsol açmaz. `vdsagent.exe` hafif kalsın diye konsol programıdır; kurulum sihirbazını kendi içinde taşır ve servisi doğrudan exe kurar.
* **Tek komutla kurulum**: dosya indirmeden, PowerShell veya cmd'ye tek satır yapıştırarak. Komut exe'yi GitHub sürümünden indirir, **SHA-256'sını doğrular** ve kurucuyu açar. Ayrıntı ve güven modeli: [KURULUM.md](docs/KURULUM.md#1-tek-komutla-kurulum-önerilen), [GUVENLIK.md](docs/GUVENLIK.md#tek-komutla-kurulum-neye-güveniyorsunuz).
* **Claude'un imleci sizinkinden bağımsız**: isteğe bağlı "bağımsız oturum" kipinde Claude ayrı bir Windows hesabının oturumunda çalışır; siz Uzak Masaüstü'nde başka işle uğraşırken fare ve klavye çakışmaz ([KURULUM.md](docs/KURULUM.md#7-bağımsız-claude-oturumu-ayrı-imleç)).
* **Uçtan uca şifreli ve karşılıklı doğrulamalı**: yalnızca TLS 1.3, VDS'e özel CA, istemci özel anahtarı PC'den hiç çıkmaz (DPAPI). Ayrıntı: [GUVENLIK.md](docs/GUVENLIK.md).
* **Uyandırma**: Uzak Masaüstü penceresini kapatınca oturum "kopuk" kalır ve ekran görüntüsü siyah olur. Ajan kopuk oturumu konsola bağlar (`tscon`); hiç oturum yoksa `vds_wake` Windows'un **kayıtlı** kimlik bilgileriyle Uzak Masaüstü oturumu açıp konsola alır. Parola hiçbir zaman araçlardan, modelden veya VDS diskinden geçmez.
* **Canlı izleme ve Durdur düğmesi**: uygulama VDS ekranını, **Claude'un fare imlecini** (tıklama halkaları, sürükleme izi, yazılan tuşlar) ve o an ne yaptığını bir işlem günlüğü olarak gösterir. Kırmızı **Durdur** düğmesi Claude'un erişimini anında keser. İsteğe bağlı oturum kaydı ve kayıttan oynatma vardır. İzleme ekranı yalnızca izler; fare veya klavye göndermez.
* **Uygulama kapalıyken bağlantı da kapalı**: VdsBridge penceresi açık değilse Claude VDS'e hiç bağlanmaz; pencereyi kapatmak bağlantıyı kapatır. Bu kilit uygulamanın ayarlarından, onay vererek kaldırılabilir. Ayrıntı: [KURULUM.md](docs/KURULUM.md#9-uygulama-canlı-izleme-durdur-ve-uygulama-kilidi).
* **Dosya transferi**: devam edilebilir, SHA-256 doğrulamalı, klasörler zip olarak akar, zip-slip korumalı.
* **Çoklu ajan**: standart stdio MCP. Uygulama Claude Code, Claude Desktop, Cursor, VS Code, Gemini CLI ve Codex için hazır ayarı gösterir. Ayrıntı: [docs/AJANLAR.md](docs/AJANLAR.md).

## Hızlı başlangıç

> Komutları çalıştırmadan önce betiği okumak isterseniz `| iex` kısmını silin: betik ekrana yazılır.

1. **PC'nizde** (PowerShell; yönetici gerekmez):

   ```powershell
   irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsctl.ps1 | iex
   ```

   Kurulum **penceresi** açılır: **Kur**'a basın. Program kullanıcı klasörünüze kurulur; Başlat menüsüne ve masaüstüne "VdsBridge" kısayolu gelir.

2. **VDS'te** (Uzak Masaüstü ile bağlanıp PowerShell açın; Windows onayını (UAC) sihirbaz kendisi ister). Aynı komut uygulamada **Kopyala** düğmesiyle de hazırdır:

   ```powershell
   irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsagent.ps1 | iex
   ```

   cmd'den: `powershell -NoProfile -ExecutionPolicy Bypass -Command "irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsagent.ps1 | iex"`

   Sihirbaz servisi kurar, güvenlik duvarını açar ve 10 dakika geçerli, tek kullanımlık bir `vdsb1.…` eşleştirme dizesi yazar. İsterseniz Claude için ayrı bir oturum hesabı da kurar.

3. **Uygulamada**: dizeyi yapıştırıp **Eşleştir**'e basın, sonra "Claude'a bağla" bölümünden ajanınızı seçin. Claude Code için **Claude Code'a ekle** düğmesi komutu önce gösterir; siz onaylamadan çalışmaz.

Claude'un bağlanabilmesi için VdsBridge penceresi açık olmalıdır.

Betik istemeyenler için exe'ler [Releases](https://github.com/meko57/remote-bridge/releases/latest) sayfasından indirilip çift tıklanabilir (ayrıntı: [KURULUM.md](docs/KURULUM.md)). Kaynaktan derlemek için:

```powershell
.\scripts\build.ps1 -Test        # dist\vdsagent.exe, dist\vdsctl.exe, dist\SHA256SUMS.txt
```

```powershell
.\tests\smoke.ps1                # isteğe bağlı uçtan uca duman testi (servis kurmaz; -NoDesktop ile ekran testi atlanır)
```

## Araçlar (MCP)

`vds_servers` `vds_status` `vds_wake` · `vds_screenshot` `vds_click` `vds_mouse_move` `vds_drag` `vds_scroll` `vds_type` `vds_key` `vds_wait` `vds_windows` `vds_clipboard` · `vds_exec` `vds_job` · `vds_file_list` `vds_file_read` `vds_file_write` `vds_file_upload` `vds_file_download` `vds_file_ops`

## Belgeler

| Belge | İçerik |
|---|---|
| [docs/KURULUM.md](docs/KURULUM.md) | Tek komutla kurulum, grafik kurucu ve VDS sihirbazı, bağımsız Claude oturumu, uyandırma, uygulama ve Durdur, güncelleme, kaldırma, sorun giderme |
| [docs/GUVENLIK.md](docs/GUVENLIK.md) | Tehdit modeli, şifreleme, tek komutla kurulumun güven modeli, yetkiler, sertleştirme |
| [docs/MIMARI.md](docs/MIMARI.md) | Bileşenler, protokol, oturum yardımcısı, uygulama ve kurucu, doğrulama durumu |
| [docs/AJANLAR.md](docs/AJANLAR.md) | Claude Code/Desktop, Codex, Gemini, Cursor, VS Code |
| [skill/vds-bridge/SKILL.md](skill/vds-bridge/SKILL.md) | Claude'a VDS'te güvenli ve verimli çalışmayı öğreten skill |

## Önemli sınırlar

* Kilit ekranı ve UAC (güvenli masaüstü) uzaktan kontrol edilemez.
* Uygulama penceresi için Microsoft Edge veya Google Chrome gerekir (Windows 10/11'de Edge hazır gelir).
* **Uygulama kilidi** (uygulama kapalıyken erişim kapalı) bir güvenlik sınırı değil, bir **emniyet kilididir**: aynı Windows kullanıcısıyla çalışan bir program onu taklit edebilir; yalnızca bu PC'deki istemciyi bağlar, VDS'in kendisini değil. Bkz. [GUVENLIK.md](docs/GUVENLIK.md).
* **Durdur** bir güvenlik sınırı değil, bir **emniyet düğmesidir**: Claude'un yeni işlemlerini reddeder ve çalışanları iptal eder; ama arka plan işlerini öldürmez ve istemci sertifikası olan biri onu kaldırabilir. Kesin kesme için VDS'te `vdsagent stop` / `vdsagent revoke`. Bkz. [GUVENLIK.md](docs/GUVENLIK.md).
* Ajan **tam yönetici** yetkisiyle çalışır: ele geçirilmiş bir PC, VDS'in tamamı demektir. Bkz. [GUVENLIK.md](docs/GUVENLIK.md).
* Exe'ler **kod imzalı değildir**: Windows SmartScreen veya Defender uyarabilir. Doğrulama yolları: [GUVENLIK.md](docs/GUVENLIK.md#tek-komutla-kurulum-neye-güveniyorsunuz).
* "Uçtan uca" PC ↔ VDS kanalıdır; Claude'a gösterilen ekran görüntüleri ve komut çıktıları her MCP aracında olduğu gibi modele gider.

## Lisans

[PolyForm Noncommercial License 1.0.0](LICENSE): kişisel kullanım, öğrenme, araştırma, hobi projeleri ve kâr amacı gütmeyen kuruluşlar için ücretsiz; **ticari kullanım için izin gerekir** (depo sahibine bir issue açın). Kaynak kod herkese açıktır ama bu lisans OSI tanımına göre "açık kaynak" değil, "kaynağı görülebilir"dir.
