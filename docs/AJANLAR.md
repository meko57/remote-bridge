# Ajanlara bağlama

`vdsctl.exe mcp`, standart **stdio MCP sunucusudur**: ajan onu bir alt süreç olarak arka planda başlatır (konsol penceresi açmaz), stdin/stdout üzerinden JSON-RPC konuşur. Ağ bağlantısı, anahtarlar ve eşleşmeler `vdsctl`'in kendisinde durur; ajana yalnızca araçlar görünür.

Önce uygulamayı kurup VDS ile eşleşmiş olmalısınız ([KURULUM.md](KURULUM.md)). Sonra uygulamada **Ayarlar > Claude'a bağla** bölümünden ajanınızın sekmesini seçin: hazır ayar, kurulu exe'nin yoluyla birlikte gösterilir ve **Kopyala** ile alınır. Uygulama hiçbir ajanın ayar dosyasını kendisi değiştirmez.

| Ajan | Ayar nereye gider |
|---|---|
| Claude Code | **Claude Code'a ekle** düğmesi komutu gösterir, **Çalıştır** derseniz çalıştırır. Komut: `claude mcp add --scope user vdsbridge -- "<yol>\vdsctl.exe" mcp` |
| Claude Desktop | `%APPDATA%\Claude\claude_desktop_config.json` içindeki `mcpServers`'a ekleyin, uygulamayı yeniden başlatın |
| Codex CLI | `~/.codex/config.toml` |
| Gemini CLI | `~/.gemini/settings.json` |
| Cursor | `~/.cursor/mcp.json` (ya da proje için `.cursor/mcp.json`) |
| VS Code | `.vscode/mcp.json` |
| Diğer MCP istemcileri | Claude Desktop sekmesindeki genel `mcpServers` biçimi |

`<yol>` kurulumdan sonra `%LOCALAPPDATA%\Programs\VdsBridge` olur.

## Ayarlar (ortam değişkenleri)

Ajanın MCP yapılandırmasındaki `env` alanına yazılır:

| Değişken | Anlam |
|---|---|
| `VDS_LOCAL_ROOTS` | `;` ile ayrılmış klasörler: dosya araçlarının PC'de okuyup yazabileceği yerler (varsayılan: çalışma klasörü, İndirilenler, Masaüstü, Belgeler, geçici). `*` her yeri açar, önermeyiz |
| `VDS_AUTO_WAKE=0` | masaüstü yokken kendiliğinden uyandırmayı kapatır |
| `VDS_GATE=0` | uygulama kilidini o süreç için kapatır (başsız makineler, testler). Varsayılan: kilit açık, VdsBridge penceresi kapalıyken ajan VDS'e bağlanamaz |
| `VDSBRIDGE_CLIENT_HOME` | eşleşme/anahtar klasörü (varsayılan `%APPDATA%\VdsBridge`) |

İlk ikisi `mcp`'ye seçenek olarak da verilebilir (`args`): `["mcp", "--no-auto-wake", "--local-root", "D:\\projeler"]`.

## Araç listesi

| Araç | Ne yapar |
|---|---|
| `vds_servers`, `vds_status`, `vds_wake` | eşleşmiş VDS'ler; bağlantı + sistem + masaüstü durumu; masaüstünü uyandırma |
| `vds_screenshot` | ekran görüntüsü (monitör, `max_edge`, png/jpeg, `region` ile yakınlaştırma) |
| `vds_click`, `vds_mouse_move`, `vds_drag`, `vds_scroll` | fare; koordinat son ekran görüntüsünün pikselleridir |
| `vds_type`, `vds_key`, `vds_wait` | Unicode yazı; tuş/kombinasyon; bekleme |
| `vds_windows`, `vds_clipboard` | pencere listesi/odak/kapat; pano oku/yaz |
| `vds_exec`, `vds_job` | PowerShell/pwsh/cmd; arka plan işleri |
| `vds_file_list/read/write` | VDS'te dizin listesi, metin dosyası okuma/yazma |
| `vds_file_upload/download` | PC ↔ VDS dosya/klasör (devam edilebilir, SHA-256) |
| `vds_file_ops` | mkdir, delete, move, copy, hash |

Eylem araçları (tıklama, yazma, tuş, sürükleme, kaydırma, bekleme) varsayılan olarak işlemden sonra **yeni ekran görüntüsü** döndürür (`screenshot=false` ile kapatılır); `vds_mouse_move` döndürmez.

## Ajanı izlemek ve durdurmak

**Uygulama kilidi:** varsayılan olarak ajanlar yalnızca **VdsBridge uygulaması açıkken** VDS'e bağlanabilir; uygulama kapalıyken araçlar "VDS APP CLOSED" hatası verir. Ajanın yapacağı şey kullanıcıya uygulamayı açmasını söylemektir; yeniden denememeli ve kilidi aşmaya çalışmamalıdır.

Hangi ajanı bağlarsanız bağlayın, VDS'te yaptıkları aynı yoldan geçer; bu yüzden uygulamanın canlı izleme ekranı (VDS ekranı, ajanın fare imleci, işlem günlüğü) hepsinde çalışır. **Durdur** düğmesi (veya VDS'te `vdsagent pause`) ajanın tüm araçlarını hemen reddettirir. `vdsbridge` MCP araçları bu durumda `isError` ile şu anlama gelen bir metin döner: "kullanıcı durdurdu, tekrar deneme, kullanıcıya haber ver". Devam ettirmek için ajanın bir aracı yoktur; yalnızca siz (pencerede **Devam et** veya VDS'te `vdsagent resume`). Sınırları için [GUVENLIK.md](GUVENLIK.md#canlı-izleme-durdur-ve-kayıt).

İsteğin kaynağı denetim günlüğünde `source` alanında görünür: `mcp` (MCP sunucusu), `viewer` (VdsBridge penceresi), `cli` (yalnızca geliştirici derlemesi).

## MCP desteklemeyen ajanlar

Yayınlanan `vdsctl.exe` pencereli bir uygulamadır ve uzak komut çalıştıran bir komut satırı **sunmaz**; ajanın MCP desteklemesi gerekir.

## Skill (yalnızca Claude)

`skill/vds-bridge/SKILL.md`, Claude'a bu araçlarla VDS'te nasıl güvenli ve verimli çalışacağını, projeyi sunucuya kurma adımlarını ve sorun giderme tablosunu verir. Kurmak için uygulamada **Ayarlar > Claude'a bağla > Beceri dosyasını kur**. Skill exe'nin içinde gelir ve `~\.claude\skills\vds-bridge\SKILL.md` olarak yazılır; orada farklı bir dosya varsa onayınız olmadan üzerine yazılmaz.
