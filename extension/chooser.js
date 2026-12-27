(() => {
  "use strict";
  const PREFIX = "fox-webusb-chooser-v1";
  const params = new URLSearchParams(location.search);
  const token = params.get("token");
  const originNode = document.getElementById("request-origin");
  const list = document.getElementById("devices");
  const empty = document.getElementById("empty");
  const cancel = document.getElementById("cancel");
  const text = value => typeof value === "string" && value ? value : "Unknown USB device";
  const send = message => browser.runtime.sendMessage({ type: PREFIX, token, ...message });
  const displayDevice = (device, index) => {
    const descriptor = device.descriptor || {};
    const item = document.createElement("li");
    const label = document.createElement("span");
    const product = text(descriptor.productName || descriptor.manufacturerName);
    label.textContent = `${product} (VID ${Number(descriptor.vendorId || 0).toString(16).padStart(4, "0")}, PID ${Number(descriptor.productId || 0).toString(16).padStart(4, "0")})`;
    if (descriptor.serialNumber) label.textContent += ` — ${text(descriptor.serialNumber)}`;
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = "Connect";
    button.addEventListener("click", async event => {
      if (!event.isTrusted) return;
      button.disabled = true;
      try {
        const response = await send({ action: "select", device: device.device });
        if (!response?.ok) button.disabled = false;
      } catch (_) { button.disabled = false; }
    });
    item.append(label, button);
    list.appendChild(item);
  };
  async function init() {
    if (!token) return;
    const response = await send({ action: "init" });
    if (!response || !Array.isArray(response.devices)) return;
    originNode.textContent = `Requested by ${text(response.origin)}`;
    list.replaceChildren();
    response.devices.forEach(displayDevice);
    empty.hidden = response.devices.length !== 0;
  }
  cancel.addEventListener("click", event => {
    if (!event.isTrusted) return;
    send({ action: "cancel" }).catch(() => {});
  });
  init().catch(() => { empty.hidden = false; });
})();
