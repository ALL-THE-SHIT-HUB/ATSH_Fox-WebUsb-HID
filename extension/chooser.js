import { setTheme, showStatus } from "./ui.mjs";

const token = new URLSearchParams(location.search).get("token");
const origin = document.getElementById("request-origin");
const devices = document.getElementById("devices");
const empty = document.getElementById("empty");
const cancel = document.getElementById("cancel");
const refresh = document.getElementById("refresh");
const status = document.getElementById("status");
const send = (action, params) => browser.runtime.sendMessage({ type: "fox-webusb-chooser-v1", token, action, ...params });
const hex = value => value.toString(16).padStart(4, "0");
let busy = true;
let available = false;

function render(response) {
  origin.textContent = response.origin;
  document.getElementById("chooser-title").textContent = response.kind === "hid" ? "选择 HID 设备" : "选择 USB 设备";
  empty.hidden = response.devices.length !== 0;
  devices.replaceChildren(...response.devices.map(({ device, descriptor: d }) => {
    const item = document.createElement("li");
    item.className = "row";
    const label = document.createElement("div");
    label.className = "device-name";
    const title = document.createElement("strong");
    title.textContent = d.productName || d.manufacturerName || "未命名 USB 设备";
    title.dir = "auto";
    const detail = document.createElement("small");
    const extra = d.serialNumber || d.collections?.map(entry => `${hex(entry.usagePage)}:${hex(entry.usage)}`).join(", ");
    detail.textContent = `${hex(d.vendorId)}:${hex(d.productId)}${extra ? ` · ${extra}` : ""}`;
    label.append(title, detail);
    const button = document.createElement("button");
    button.type = "button";
    button.className = "filled";
    button.textContent = "连接";
    button.setAttribute("aria-label", `连接 ${title.textContent}`);
    button.addEventListener("click", event => { if (event.isTrusted) update("select", { device }); });
    item.append(label, button);
    return item;
  }));
}

function disableControls(disabled) {
  refresh.disabled = disabled;
  for (const button of devices.querySelectorAll("button")) button.disabled = disabled;
}
function expired() {
  available = false;
  origin.textContent = "请求已结束";
  empty.hidden = true;
  devices.replaceChildren();
  showStatus(status, "请关闭此窗口，回到原网页重新发起请求。", true);
}
async function update(action, params) {
  if (busy || !available) return;
  busy = true;
  disableControls(true);
  showStatus(status, action === "select" ? "正在授权…" : "正在查找设备…");
  try {
    const response = await send(action, params);
    if (response?.ok) return;
    if (!Array.isArray(response?.devices)) { expired(); return; }
    render(response);
    showStatus(status, response.changed ? "设备已断开，请重新选择。" : "", response.changed);
    refresh.focus();
  } catch { expired(); }
  finally { busy = false; disableControls(!available); }
}

cancel.addEventListener("click", async event => {
  if (!event.isTrusted) return;
  try { await send("cancel"); } catch {} finally { window.close(); }
});
refresh.addEventListener("click", event => { if (event.isTrusted) update("refresh"); });
window.addEventListener("keydown", event => {
  if (event.isTrusted && event.key === "Escape") window.close();
});
browser.storage.local.get({ theme: "system" }).then(({ theme }) => setTheme(theme), () => {});
(async () => {
  try {
    const response = token && await send("init");
    if (!Array.isArray(response?.devices)) { expired(); return; }
    available = true;
    render(response);
    showStatus(status, "");
  } catch { expired(); }
  finally { busy = false; disableControls(!available); }
})();
