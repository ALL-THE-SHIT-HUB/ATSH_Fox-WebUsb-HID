(() => {
  "use strict";

  const earlyUSB = navigator.usb;
  const startup = earlyUSB?.getDevices().then(
    (devices) => `Startup getDevices: ${devices.length} device(s)`,
    (error) => `Startup getDevices: ${error.name}: ${error.message}`,
  );
  const vendorId = 0xcafe;
  const productId = 0x4011;
  const interfaceNumber = 2;
  const payload = Uint8Array.of(0x46, 0x6f, 0x78);
  let device;
  let busy = false;

  const log = (message) => { document.querySelector("#results").textContent += `${message}\n`; };
  const hex = (bytes) => Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join(" ");
  const description = (entry) => `${entry.productName ?? "Unnamed"} (${entry.vendorId.toString(16).padStart(4, "0")}:${entry.productId.toString(16).padStart(4, "0")})`;
  const current = () => {
    if (!device) throw new Error("Choose the fixture first");
    return device;
  };

  function endpoint(direction) {
    const iface = current().configuration?.interfaces.find((entry) => entry.interfaceNumber === interfaceNumber);
    const selected = iface?.alternate.endpoints.find((entry) => entry.direction === direction && entry.type === "bulk");
    if (!selected) throw new Error(`No bulk ${direction.toUpperCase()} endpoint in the selected alternate`);
    return selected;
  }

  async function read(length) {
    const result = await current().transferIn(endpoint("in").endpointNumber, length);
    if (result.status !== "ok" || !result.data) throw new Error(`IN: ${result.status}`);
    return new Uint8Array(result.data.buffer, result.data.byteOffset, result.data.byteLength);
  }

  async function echo() {
    const result = await current().transferOut(endpoint("out").endpointNumber, payload);
    log(`OUT: ${result.status}, ${result.bytesWritten} byte(s), ${hex(payload)}`);
    if (result.status !== "ok" || result.bytesWritten !== payload.length) throw new Error("Did not write three bytes");
    const reply = await read(payload.length);
    log(`IN: ok, ${reply.length} byte(s), ${hex(reply)}`);
    if (reply.length !== payload.length || !reply.every((byte, index) => byte === payload[index])) {
      throw new Error("Echo differs from the sent bytes");
    }
  }

  document.addEventListener("DOMContentLoaded", () => {
    log(`navigator.usb in the first script: ${!!earlyUSB}; same object: ${!!earlyUSB && earlyUSB === navigator.usb}`);
    if (!earlyUSB) return;
    startup.then(log);

    earlyUSB.addEventListener("connect", (event) => log(`connect: ${description(event.device)}`));
    earlyUSB.addEventListener("disconnect", (event) => {
      log(`disconnect: ${description(event.device)}; opened: ${event.device.opened}`);
      if (event.device === device) device = undefined;
    });
    window.addEventListener("pageshow", async (event) => {
      if (!event.persisted) return;
      try { log(`BFCache restore getDevices: ${(await earlyUSB.getDevices()).length} device(s)`); }
      catch (error) { log(`BFCache restore getDevices: ${error.name}: ${error.message}`); }
    });

    const actions = {
      list: async () => {
        const devices = await earlyUSB.getDevices();
        log(`${devices.length} device(s)${devices.length ? `: ${devices.map(description).join(", ")}` : ""}`);
        if (device) log(`getDevices includes the same object: ${devices.includes(device)}`);
      },
      choose: async () => {
        const selected = await earlyUSB.requestDevice({ filters: [{ vendorId, productId }] });
        if (device) log(`Same object on repeat selection: ${device === selected}`);
        device = selected;
        log(`Selected: ${description(device)}`);
      },
      "wrong-filter": () => earlyUSB.requestDevice({ filters: [{ vendorId, productId: productId + 1 }] }),
      excluded: () => earlyUSB.requestDevice({ filters: [{ vendorId, productId }], exclusionFilters: [{ vendorId, productId }] }),
      open: async () => {
        await current().open();
        log(`Opened: ${current().opened}; active configuration: ${current().configuration?.configurationValue ?? "none"}`);
      },
      configure: async () => {
        await current().selectConfiguration(1);
        await current().claimInterface(interfaceNumber);
        await current().selectAlternateInterface(interfaceNumber, 0);
        const iface = current().configuration.interfaces.find((entry) => entry.interfaceNumber === interfaceNumber);
        log(`Configuration ${current().configuration.configurationValue}, interface ${interfaceNumber} claimed: ${iface.claimed}, alternate ${iface.alternate.alternateSetting}`);
        log(`Bulk endpoints: IN ${endpoint("in").endpointNumber}, OUT ${endpoint("out").endpointNumber}`);
      },
      connect: async () => {
        const result = await current().controlTransferOut({ requestType: "class", recipient: "interface", request: 0x22, value: 1, index: interfaceNumber });
        log(`Control OUT: ${result.status}, ${result.bytesWritten} byte(s)`);
        if (result.status !== "ok") throw new Error("Fixture did not accept the line state");
        log(`Greeting IN: ${hex(await read(endpoint("in").packetSize))}`);
      },
      echo,
      "echo-loop": async () => {
        for (let iteration = 0; iteration < 10; iteration++) {
          const started = performance.now();
          await echo();
          await new Promise((resolve) => setTimeout(resolve, Math.max(0, 1000 - (performance.now() - started))));
        }
      },
      release: () => current().releaseInterface(interfaceNumber),
      close: async () => {
        await current().close();
        log(`Opened after close: ${current().opened}`);
      },
      forget: async () => {
        const forgotten = current();
        await forgotten.forget();
        if (device === forgotten) device = undefined;
        log(`Forgotten device is absent from getDevices: ${!(await earlyUSB.getDevices()).includes(forgotten)}`);
      },
      reset: () => current().reset(),
    };
    for (const [id, action] of Object.entries(actions)) {
      document.getElementById(id).addEventListener("click", async () => {
        if (busy) return;
        busy = true;
        try {
          await action();
          log(`${id}: complete`);
        } catch (error) {
          log(`${id}: ${error.name}: ${error.message}`);
        } finally {
          busy = false;
        }
      });
    }
  });
})();
