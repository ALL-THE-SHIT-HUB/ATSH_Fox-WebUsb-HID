# ATSH_Fox-WebUsb-HID

为桌面 Firefox 140+ 提供 `navigator.usb` 和 `navigator.hid`。扩展通过用户选择授权，Go 原生宿主使用 libusb 或 HIDAPI 访问设备。

## 从源码构建

需要 Go 1.27.3+、C 工具链、`pkg-config`、libusb 1.0 和 HIDAPI 0.14+ 开发文件。桌面界面使用 MyGo 和 mygo-md3e，SQLite 随宿主编译。使用与目标平台同架构的工具链：

| 平台 | 依赖 |
| --- | --- |
| Windows 11 x64 | MSYS2 UCRT64 的 GCC、pkgconf、libusb、hidapi；在 UCRT64 shell 中运行 Go 构建 |
| Ubuntu 24.04 x64 | `build-essential pkg-config libusb-1.0-0-dev libhidapi-dev python3`；使用 Mozilla 非沙盒版 Firefox |
| macOS 14+ | Xcode Command Line Tools、同架构 `brew install libusb hidapi pkgconf`、Python 3 |

```sh
mkdir -p dist
pkg-config --modversion libusb-1.0
CGO_ENABLED=1 go build -trimpath -tags mygo_noinspector,mygo_nodownload -ldflags='-s -w -X github.com/egoist/mygo.production=1' -o dist/fox-webusb-host ./cmd/fox-webusb-host
```

Windows 在 `-ldflags` 中加 `-H=windowsgui`，输出 `dist/fox-webusb-host.exe`，并将同一 UCRT64 工具链的 `libusb-1.0.dll` 放在 EXE 旁。

## 管理原生宿主

1. Windows 双击 `fox-webusb-host.exe`。Linux/macOS 从桌面环境或终端运行 `fox-webusb-host`（不带参数）。
2. 点击 **注册到 Firefox**，然后加载扩展。在 Firefox 扩展设置里点击 **检查连接**，可查看宿主版本。桌面窗口分别显示注册状态、当前连接和扩展版本；连接结束后可查看上次报告的版本。关闭桌面管理窗口不会结束 Firefox 的设备连接。
3. **调用记录**显示累计次数和成功数。可翻页、选中记录查看操作参数、结果及耗时，也可确认后清空次数和详情。记录不含网页来源、网页会话标识、设备路径或传输内容。**取消注册**阻止新连接，现有连接由 Firefox 断开。

Windows 只注册当前用户。程序将注册清单、`fox-webusb.sqlite3`、SQLite 辅助文件和原生界面崩溃日志放在可执行文件旁；请选择有写入权限的目录。若显示「已有其他注册」，先用原安装的取消注册入口移除它，再注册当前版本。Mozilla Firefox 在 Linux/macOS 只在固定位置读取清单：要使用程序内注册，请先把可执行文件放到 `~/.mozilla/native-messaging-hosts/`（Linux）或 `~/Library/Application Support/Mozilla/NativeMessagingHosts/`（macOS）。

## 获取更新

在 Firefox 扩展设置或桌面窗口点击 **检查更新**。两端分别用当前安装版本与 [GitHub Releases](https://github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/releases) 的最新稳定版比较；有新版时可打开发行页，按其中的说明获取对应产物。更新检查不会自动安装。发布时使用 `v主版本.次版本.修订号`（例如 `v0.4.0`），并在同一发行中列出匹配的宿主和扩展产物。

## 开发验收（独立测试账号）

下列脚本仅用于开发和人工验收。它们只注册当前用户的宿主；USB 访问仍由操作系统和已有驱动决定。

```sh
# Linux（macOS 将 linux 替换成 macos）
sh installer/linux/install.sh "$PWD/dist/fox-webusb-host"
sh installer/linux/uninstall.sh
```

```powershell
# 将 DLL 路径调整为实际 MSYS2 安装位置
./installer/windows/install.ps1 -HostBinary (Resolve-Path './dist/fox-webusb-host.exe').Path -LibUSB (Resolve-Path 'C:/msys64/ucrt64/bin/libusb-1.0.dll').Path
./installer/windows/uninstall.ps1
```

在 Firefox 测试配置文件打开 `about:debugging#/runtime/this-firefox`，点 **Load Temporary Add-on**，选择 `extension/manifest.json`。重启 Firefox 后临时扩展需重新加载；加载后请刷新先前打开的网页。Firefox 工具栏的 **ATSH_Fox-WebUsb-HID** 图标可切换主题、暂停新的设备申请和检查宿主连接。

从网页点击连接后，在独立的设备选择窗口确认网站和设备。列表为空可刷新设备；取消或关闭窗口后，回原网页重新点击连接。支持桌面 Firefox 的顶层 HTTPS 页面及本机 HTTP 测试页；Web Serial、内嵌框架和网站自行限制浏览器品牌不属于这一兼容范围。

WebHID 需要支持该功能的原生宿主。用设置里的 **检查连接** 确认宿主能力。只列出能确认属于 USB 厂商自定义用途的集合；标准键鼠输入、认证设备和混合受保护集合不对网页开放。网页可使用已授权集合的输入、输出和特性报告，关闭网页或拔出后需要重新授权。

```sh
python3 -m http.server 0 --bind 127.0.0.1 --directory tests/manual
```

打开终端显示的 `http://127.0.0.1:<端口>/`，按页面步骤操作。由系统分配端口；测试来源隔离时，另开一个标签，把地址中的 `127.0.0.1` 换成 `localhost`，端口保持不变。夹具运行 [TinyUSB 0.18.0 `webusb_serial`](https://github.com/hathach/tinyusb/tree/0.18.0/examples/device/webusb_serial)（VID/PID `cafe:4011`）。已实测的板型是微雪 RP2350-One：使用 Pico SDK 2.1.1，以 `-DFAMILY=rp2040 -DBOARD=pico_sdk -DPICO_BOARD=waveshare_rp2350_one` 配置该示例，构建 `webusb_serial.uf2`。仅在获准的专用测试板上刷写。Windows 需要其 WinUSB 接口，Linux 需要测试账号已有此设备的访问权限。完成后退出测试 Firefox，再运行卸载命令。

Windows 不支持 `reset()` 或切换到其他 USB 配置。Linux 重置前须释放已声明的接口；macOS 重置导致设备重新枚举时，旧授权失效，网页需重新选择设备。

## 生产交付要求

Windows 用户通过标准安装包安装和卸载原生宿主；安装包负责部署宿主、libusb 和 Firefox 原生消息注册。扩展通过 Firefox 签名的 XPI 分发。当前提供的是开发验收包，正式安装包和签名扩展尚未交付。

## 记录实机验收

每个平台记录所用源码版本、Firefox 版本、系统版本与架构。用同一个宿主构建连续验证：

1. 重复安装一次。在测试账号中准备一个指向其他路径的同名注册，确认脚本拒绝覆盖，并保留原注册。
2. 打开测试页确认启动时看得到 `navigator.usb`，未授权列表为空。选择设备前取消一次，预期 `NotFoundError`。再次授权后，在另一个标签、另一个 loopback 来源或刷新后的页面读取列表，预期为空。
3. 选择、打开、配置并声明接口后，按 **Connect serial and read greeting**，再按 **Echo three bytes**。输出应同时显示 IN 和 OUT 各 3 字节 `46 6f 78`。重插后旧对象关闭，新设备需要重新选择。
4. 设备选择器打开、静置 3 秒后测同一个宿主 PID 的内存，目标 ≤20 MiB。按 **Echo once per second for 10 seconds** 每秒采一次，峰值目标 ≤40 MiB。Windows 用 `(Get-Process -Id <PID>).WorkingSet64`（字节），Linux/macOS 用 `ps -o rss= -p <PID>`（KiB）。关闭最后一个已授权页面后，确认该 PID 在 5 秒内退出。
5. 退出测试 Firefox，运行卸载命令两次。重新打开 Firefox 测试配置并加载扩展，点击选择设备，预期得到 `NetworkError`。
