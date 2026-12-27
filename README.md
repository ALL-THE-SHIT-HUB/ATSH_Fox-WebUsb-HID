# Fox WebUSB

为桌面 Firefox 140+ 提供 `navigator.usb`。扩展通过用户选择授权，Go 原生宿主通过 libusb 访问设备。

## 从源码构建

需要 Go 1.25+、C 工具链、`pkg-config` 和 libusb 1.0 开发文件。使用与目标平台同架构的工具链：

| 平台 | 依赖 |
| --- | --- |
| Windows 11 x64 | MSYS2 UCRT64 的 GCC、pkgconf、libusb；在 UCRT64 shell 中运行 Go 构建 |
| Ubuntu 24.04 x64 | `build-essential pkg-config libusb-1.0-0-dev python3`；使用 Mozilla 非沙盒版 Firefox |
| macOS 14+ | Xcode Command Line Tools、同架构 `brew install libusb pkgconf`、Python 3 |

```sh
mkdir -p dist
pkg-config --modversion libusb-1.0
CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -o dist/fox-webusb-host ./cmd/fox-webusb-host
```

Windows 将 `-o` 目标改成 `dist/fox-webusb-host.exe`，安装时使用同一 UCRT64 工具链的 `libusb-1.0.dll`。保留构建所用的 Go 和 libusb 版本信息。

## 测试账号安装与卸载

在独立测试账号下运行对应脚本。安装只注册当前用户的宿主；USB 访问仍由操作系统和已有驱动决定。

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

在 Firefox 测试配置文件打开 `about:debugging#/runtime/this-firefox`，点 **Load Temporary Add-on**，选择 `extension/manifest.json`。关闭 Firefox 后临时扩展需重新加载。

```sh
python3 -m http.server 8765 --bind 127.0.0.1 --directory tests/manual
```

打开 `http://localhost:8765/`，按页面步骤操作。夹具运行 [TinyUSB 0.18.0 `webusb_serial`](https://github.com/hathach/tinyusb/tree/0.18.0/examples/device/webusb_serial)（VID/PID `cafe:4011`）。已实测的板型是微雪 RP2350-One：使用 Pico SDK 2.1.1，以 `-DFAMILY=rp2040 -DBOARD=pico_sdk -DPICO_BOARD=waveshare_rp2350_one` 配置该示例，构建 `webusb_serial.uf2`。仅在获准的专用测试板上刷写。Windows 需要其 WinUSB 接口，Linux 需要测试账号已有此设备的访问权限。完成后退出测试 Firefox，再运行卸载命令。

Windows 不支持 `reset()` 或切换到其他 USB 配置。Linux 重置前须释放已声明的接口；macOS 重置导致设备重新枚举时，旧授权失效，网页需重新选择设备。

## 记录实机验收

每个平台记录所用源码版本、Firefox 版本、系统版本与架构。用同一个宿主构建连续验证：

1. 重复安装一次。在测试账号中准备一个指向其他路径的同名注册，确认脚本拒绝覆盖，并保留原注册。
2. 打开测试页确认启动时看得到 `navigator.usb`，未授权列表为空。选择设备前取消一次，预期 `NotFoundError`。再次授权后，在另一个标签、另一个 loopback 来源或刷新后的页面读取列表，预期为空。
3. 选择、打开、配置并声明接口后，按 **Connect serial and read greeting**，再按 **Echo three bytes**。输出应同时显示 IN 和 OUT 各 3 字节 `46 6f 78`。重插后旧对象关闭，新设备需要重新选择。
4. 设备选择器打开、静置 3 秒后测同一个宿主 PID 的内存，目标 ≤20 MiB。按 **Echo once per second for 10 seconds** 每秒采一次，峰值目标 ≤40 MiB。Windows 用 `(Get-Process -Id <PID>).WorkingSet64`（字节），Linux/macOS 用 `ps -o rss= -p <PID>`（KiB）。关闭最后一个已授权页面后，确认该 PID 在 5 秒内退出。
5. 退出测试 Firefox，运行卸载命令两次。重新打开 Firefox 测试配置并加载扩展，点击选择设备，预期得到 `NetworkError`。
