import { setTheme, showStatus } from "./ui.mjs";

const accept = document.getElementById("accept");
const theme = document.getElementById("theme");
const probe = document.getElementById("probe");
const hostStatus = document.getElementById("host-status");
const settingsStatus = document.getElementById("settings-status");

async function loadSettings() {
  const settings = await browser.storage.local.get({ acceptRequests: true, theme: "system" });
  accept.checked = settings.acceptRequests;
  theme.value = settings.theme;
  setTheme(settings.theme);
}
loadSettings().then(() => { accept.disabled = theme.disabled = false; }, () => {
  showStatus(settingsStatus, "无法读取扩展设置。", true);
});

async function save(control, values, restore) {
  control.disabled = true;
  try {
    await browser.storage.local.set(values);
    showStatus(settingsStatus, "设置已保存。");
  } catch {
    restore();
    showStatus(settingsStatus, "无法保存扩展设置。", true);
  } finally { control.disabled = false; }
}
accept.addEventListener("change", () => {
  const checked = accept.checked;
  save(accept, { acceptRequests: checked }, () => { accept.checked = !checked; });
});
theme.addEventListener("change", () => {
  const previous = document.documentElement.dataset.theme;
  setTheme(theme.value);
  save(theme, { theme: theme.value }, () => { theme.value = previous; setTheme(previous); });
});
probe.addEventListener("click", async () => {
  probe.disabled = true;
  showStatus(hostStatus, "正在检查宿主…");
  try {
    const response = await browser.runtime.sendMessage({ type: "fox-webusb-settings-v1", action: "probe" });
    if (response?.hid) showStatus(hostStatus, "宿主连接正常，支持 WebUSB 和 WebHID。");
    else if (response?.ok) showStatus(hostStatus, "宿主连接正常。使用 WebHID 前，请更新原生宿主。", true);
    else if (response?.code === "VERSION") showStatus(hostStatus, "宿主与扩展的协议版本不匹配。", true);
    else showStatus(hostStatus, "无法连接原生宿主。请检查是否已安装。", true);
  } catch {
    showStatus(hostStatus, "无法完成宿主检测。", true);
  } finally { probe.disabled = false; }
});
