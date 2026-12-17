<div align="center">
  <h1>dua</h1>
  <p><em>Linux 磁碟分析與系統狀態（macOS arm64 為次要支援），從終端機開始。</em></p>
  <p><a href="README.md">English</a> | 繁體中文</p>
</div>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-GPL_v3-blue.svg?style=flat-square" alt="License"></a>
</p>

dua 是一套終端機優先的 Linux 檢視工具，提供兩個唯讀命令，源自 macOS Mole CLI 的 `analyze` 與 `status`，並重新定位為獨立專案。Linux 是主要平台；macOS arm64 以次要、盡力支援的方式提供。它能從 CLI、腳本或精簡 TUI 查看磁碟空間用到哪去了、系統健康度如何。dua **絕不會刪除或修改使用者資料**：整個程式碼庫不存在任何清理（cleanup）功能。

## 安裝

### 二進制安裝（curl）

由 GitHub Actions 為 Linux 建置（amd64 與 arm64）。不需 sudo，安裝到 `~/.local/bin`：

```bash
curl -fsSL "https://raw.githubusercontent.com/Lawlietr/dua/main/scripts/install.sh" | bash
```

將 `~/.local/bin` 加入 `PATH`（通常加進 `~/.bashrc` 或 `~/.zshrc`）即可永久使用。

#### macOS（Apple Silicon）

Linux 是主要平台。macOS arm64 版本自 v0.2.0 起以次要支援的形式發布：

```bash
mkdir -p ~/.local/bin
curl -fsSL "https://github.com/Lawlietr/dua/releases/latest/download/dua-darwin-arm64.tar.gz" | tar -xz -C ~/.local/bin
```

注意：
- 僅支援 Apple Silicon；不提供 Intel Mac 版本。
- 使用 darwin tarball 內附的 router 時，macOS 上 `dua update` 可正常運作。
- 開啟檔案／資料夾（O / P / F 鍵）在 macOS 上使用 `open` 指令。
- insight 路徑以 XDG 快取為主，macOS 上的洞察清單會比 Linux 稀疏。

### 從原始碼建置

需要 Go 1.25+：

```bash
make build
./dua status --json        # 機器可讀的狀態
./dua analyze --json /some/path
./dua analyze              # 概覽 TUI（不帶 PATH 即掃描整機）
./dua status               # TUI 儀表板
```

把二進制放到 PATH 上的目錄：

```bash
cp bin/dua-analyze bin/dua-status /usr/local/bin/
```

`dua status --json` 具有韌性：只要有一個 collector 失敗，它仍會印出已收集到的指標，把失敗訊息回報到 stderr，並以 exit 0 結束——和 `--watch` 持續串流的方式相同。僅當 CPU、記憶體、磁碟或流程指標完全無法取得，或 JSON 編碼失敗時，才會以 exit 1 結束。

## 功能

- **`dua analyze`** — 視覺化磁碟瀏覽器：
  - 系統概覽（`/usr`、`/opt`、`/var`、`/home`）加上隱藏空間洞察（npm、Go build、pip、Gradle、JetBrains 快取、資源回收筒、舊的下載）
  - 逐層下鑽導覽，含目錄比例條與最近存取提示
  - Top-files（T）檢視、即時掃描回饋（可切換排序模式）、磁碟用量快取
  - 帶有涵蓋範圍標示的大小：跳過不可讀子樹的量測會被標為**下限**而非總值，TUI 與 `--json` 皆然
  - `--json` 輸出供自動化使用
- **`dua status`** — 精簡健康儀表板：
  - CPU、記憶體、磁碟、溫度（hwmon）、硬體型號、OS 資訊與 top 程序
  - 高 CPU 程序警示
  - `--json` 單次輸出、`--watch` NDJSON 串流

## 命令

### `dua analyze [PATH]`

- 不帶 PATH：系統概覽（系統根目錄 + 洞察目錄），Enter 下鑽。
- 帶 `PATH`：掃描該目錄。
- 按鍵：`↑↓←→` 導覽、`Enter` 下鑽、`Esc` 返回、`R` 重新整理、`/` 過濾、`T` Top 檔案、`O` 用 `xdg-open` 開啟、`P` 預覽、`F` 在檔案管理員中顯示、`Q`/`Ctrl+C` 離開。
- 旗標：`--json` 以 JSON 輸出掃描結果。
- 涵蓋範圍：JSON 輸出在文件層與每個條目都帶有 `scan_status`（`complete`、`partial`、`unavailable`），因此跳過不可讀子樹的 `total_size` 會被理解為下限，而非總值。TUI 中的下限大小會帶有 `+`（例如 `739.6 MB+`），而部分量測的條目原本顯示比例的位置會顯示 `--`，因為下限的百分比並不是百分比；完整量測到的條目仍顯示其確切數值與比例。互動式清單會顯示目前所在目錄的全部子項目，包括 dua 無法量測的條目——它原本應顯示佔比的位置會顯示 `--`，而總值仍會標示 `partial`；只有 dua 的遞迴摘要與寫在磁碟上的清單會保留最大的 30 筆；`--json` 則列出掃描看到的全部條目。恢復讀取權限後按 `R` 重新讀取該目錄，缺失的位元組就會出現。

環境變數：`DUA_ANALYZE_PATH` 在未指定 PATH 時設定掃描目標；`DUA_ANALYZE_LIVE_SORT` 選擇即時掃描排序模式。

### `dua version`

顯示版本與提交資訊。

### `dua update`

檢查 GitHub 是否有新版本，並就地更新（下載 tarball、驗證 SHA-256、替換二進位檔）。若安裝在系統目錄，需使用 `sudo` 執行。

dua v0.3.0 更改了 `analyze` 的快取格式，使已快取的量測會保留自己的涵蓋範圍標記；v0.4.0 又再更改一次（cache schema 5 → 6），使已儲存的目錄清單會說明自己是受限的清單，而不是聲稱自己完整；v0.4.2 又再更改一次（cache schema 6 → 7），使已儲存的量測尊重掛載點邊界。跨越這些變更中的任何一個更新後，每個目錄樹會多付出**一次**重新掃描：更新後第一次掃描該目錄會重新讀取，之後的掃描就又會由新的快取服務。

## 運作原理

- `dua` 是薄型 bash router，派發到兩個 Go 二進制（`dua-analyze`、`dua-status`）。
- 大小來自受限制的並行走訪，其掛載點邊界與 `du -x` 相同：總量會排除已掛載的檔案系統，每個掛載點則保留為可瀏覽的列、顯示 0。`du -skPx`（含平台感知的排除旗標）量測摺疊目錄，快取避免重複掃描未變更的樹。
- 狀態指標來自 `/proc`、`/sys/class/hwmon`、DMI 與 `/etc/os-release`；不需要特權存取。
- 分析在結構上就是唯讀：不存在任何刪除、截斷或修改的程式碼路徑。

## 開發

```bash
make build     # 建置 bin/dua-analyze 與 bin/dua-status
make check     # go vet ./... + go test ./...
go test ./...  # 完整測試套件
```

專案契約、熱點檔案與測試注意事項見 `AGENTS.md`。

## License

GPL v3。見 [LICENSE](LICENSE)。
