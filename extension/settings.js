import { setTheme, showStatus } from "./ui.mjs";
import { checkLatestRelease } from "./releases.mjs";

const accept = document.getElementById("accept");
const theme = document.getElementById("theme");
const probe = document.getElementById("probe");
const hostStatus = document.getElementById("host-status");
const settingsStatus = document.getElementById("settings-status");
const checkUpdate = document.getElementById("check-update");
const updateStatus = document.getElementById("update-status");
const releaseLink = document.getElementById("release-link");
const extensionVersion = browser.runtime.getManifest().version;
document.getElementById("extension-version").textContent = extensionVersion;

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
    if (response?.ok) {
      const version = response.hostVersion ? `宿主版本：${response.hostVersion}。` : "宿主未报告版本。";
      const support = response.hid ? "支持 WebUSB 和 WebHID。" : "使用 WebHID 前，请更新原生宿主。";
      showStatus(hostStatus, `宿主连接正常。${version}${support}`, !response.hid);
    } else if (response?.code === "VERSION") showStatus(hostStatus, "宿主与扩展的协议版本不匹配。", true);
    else showStatus(hostStatus, "无法连接原生宿主。请检查是否已安装。", true);
  } catch {
    showStatus(hostStatus, "无法完成宿主检测。", true);
  } finally { probe.disabled = false; }
});

checkUpdate.addEventListener("click", async () => {
  checkUpdate.disabled = true;
  releaseLink.hidden = true;
  releaseLink.removeAttribute("href");
  showStatus(updateStatus, "正在检查扩展更新…");
  try {
    const release = await checkLatestRelease(extensionVersion);
    if (release.state === "newer") {
      releaseLink.href = release.url;
      releaseLink.hidden = false;
      showStatus(updateStatus, `发现新版本 ${release.version}。`);
    } else if (release.state === "no-release") showStatus(updateStatus, "GitHub 暂无正式版本。");
    else showStatus(updateStatus, "没有比当前扩展更新的正式版本。");
  } catch {
    showStatus(updateStatus, "无法检查更新，请稍后重试。", true);
  } finally { checkUpdate.disabled = false; }
});
