import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";
import { checkLatestRelease } from "../extension/releases.mjs";

function loadBackground({ devices = [], hidDevices, nativeResponse, fakeTimers = false, acceptRequests = true, windowReady, extensionVersion } = {}) {
  const connectListeners = [];
  const messageListeners = [];
  const removedListeners = [];
  const windows = [];
  const nativeMessages = [];
  const nativeConnections = [];
  const timers = new Map();
  let nextTimer = 1;
  let now = 0;
  const setTimer = (callback, delay) => { const id = nextTimer++; timers.set(id, { callback, due: now + delay }); return id; };
  const clearTimer = id => timers.delete(id);
  function advanceTime(ms) {
    now += ms;
    for (const [id, timer] of timers) if (timer.due <= now) { timers.delete(id); timer.callback(); }
  }
  function makeNative() {
    const nativeMessageListeners = [];
    const nativeDisconnectListeners = [];
    const connection = {
      onMessage: { addListener(fn) { nativeMessageListeners.push(fn); } },
      onDisconnect: { addListener(fn) { nativeDisconnectListeners.push(fn); } },
      postMessage(message) {
        nativeMessages.push(message);
        if (nativeResponse) {
          nativeResponse(message, nativeMessageListeners);
        } else if (message.op === "hello") {
          for (const listener of nativeMessageListeners) listener({ id: message.id, result: { version: 1, hid: !!hidDevices } });
        } else if (message.op === "scan" || message.op === "hid_scan") {
          for (const listener of nativeMessageListeners) listener({ id: message.id, result: { devices: message.op === "scan" ? devices : hidDevices } });
        } else {
          for (const listener of nativeMessageListeners) listener({ id: message.id, result: responseFor(message) });
        }
      },
      disconnect() { for (const listener of nativeDisconnectListeners) listener(); },
    };
    nativeConnections.push(connection);
    return connection;
  }
  const context = {
    console,
    URL,
    URLSearchParams,
    Uint8Array,
    setTimeout: fakeTimers ? setTimer : setTimeout,
    clearTimeout: fakeTimers ? clearTimer : clearTimeout,
    setInterval,
    clearInterval,
    crypto: globalThis.crypto,
    browser: {
      runtime: {
        connectNative() { return makeNative(); },
        getURL(path) { return `moz-extension://test/${path}`; },
        ...(extensionVersion !== undefined && { getManifest() { return { version: extensionVersion }; } }),
        onConnect: { addListener(fn) { connectListeners.push(fn); } },
        onMessage: { addListener(fn) { messageListeners.push(fn); } },
      },
      storage: { local: { async get() { return { acceptRequests }; } } },
      windows: {
        async create({ url }) {
          const id = windows.length + 1;
          const win = { id, tabs: [{ windowId: id, id: 40 + id, incognito: false }], url };
          windows.push(win);
          if (windowReady) await windowReady;
          return win;
        },
        async remove(id) { for (const listener of removedListeners) listener(id); },
        onRemoved: { addListener(fn) { removedListeners.push(fn); } },
      },
      tabs: { onUpdated: { addListener() {} } },
    },
  };
  vm.createContext(context);
  vm.runInContext(fs.readFileSync("extension/background.js", "utf8"), context, { filename: "background.js" });
  return {
    api: context.__foxWebUSBBackground,
    nativeMessages,
    get native() { return nativeConnections.at(-1); },
    advanceTime,
    probe() {
      return messageListeners[0]({ type: "fox-webusb-settings-v1", action: "probe" }, {
        id: "fox-webusb@all-the-shit-hub.github", url: context.browser.runtime.getURL("settings.html"),
      });
    },
    connect(port, sender = { id: "fox-webusb@all-the-shit-hub.github", tab: { id: 7, incognito: false }, frameId: 0, url: "https://example.test/", origin: "https://example.test" }) {
      port.sender = sender;
      for (const listener of connectListeners) listener(port);
    },
    closeWindow() { return context.browser.windows.remove(windows.at(-1).id); },
    chooserMessage(message, overrides = {}) {
      const win = windows.at(-1);
      return messageListeners[0](message, { id: "fox-webusb@all-the-shit-hub.github", tab: win.tabs[0], frameId: 0, url: win.url, ...overrides });
    },
  };
}

function responseFor(message) {
  if (message.op === "open" || message.op === "reset") return { configurationValue: 1 };
  if (message.op === "hid_receive_feature") return "AQI=";
  if (message.op === "control_in" || message.op === "transfer_in") return { status: "ok", data: "AQI=" };
  if (message.op === "control_out" || message.op === "transfer_out") return { status: "ok", bytesWritten: 2 };
  return null;
}
function port() {
  const messages = [];
  const msgListeners = [];
  const disconnectListeners = [];
  return {
    name: "fox-webusb-document-v1", sender: null, messages,
    onMessage: { addListener(fn) { msgListeners.push(fn); } },
    onDisconnect: { addListener(fn) { disconnectListeners.push(fn); } },
    postMessage(message) { messages.push(message); },
    send(message) { for (const fn of msgListeners) fn(message); },
    disconnect() { for (const fn of disconnectListeners) fn(); },
  };
}
const descriptor = {
  vendorId: 0xcafe, productId: 0x4011, deviceClass: 0, deviceSubclass: 0, deviceProtocol: 0,
  configurations: [{ configurationValue: 1, interfaces: [{ interfaceNumber: 2, alternates: [{ alternateSetting: 0, interfaceClass: 0xff, interfaceSubclass: 0, interfaceProtocol: 0, endpoints: [] }] }] }],
};
const nativeDevice = (id = "attachment-1") => ({ device: id, descriptor, configurationValue: null });
const tick = () => new Promise(resolve => setImmediate(resolve));
async function authorize(fixture, page, id) {
  page.send({ id, method: "requestDevice", args: { filters: [] } });
  await tick();
  const pending = fixture.api._state().chooser;
  assert.ok(pending);
  const outcome = await fixture.chooserMessage({ type: "fox-webusb-chooser-v1", token: pending.token, action: "select", device: "attachment-1" });
  assert.equal(outcome.ok, true);
  await tick();
  return page.messages.find(message => message.id === id).result.device;
}

const request = (page, id) => page.send({ id, method: "requestDevice", args: { filters: [] } });
const answer = (fixture, action, extra) => fixture.chooserMessage({
  type: "fox-webusb-chooser-v1", token: fixture.api._state().chooser.token, action, ...extra,
});

test("closing the chooser before its creation reply ends only that request and allows a new one", async () => {
  let created;
  const fixture = loadBackground({ devices: [nativeDevice()], windowReady: new Promise(resolve => { created = resolve; }) });
  const page = port(); fixture.connect(page);
  try {
    request(page, 1);
    await tick();
    await fixture.closeWindow();
    created();
    await tick();
    assert.equal(page.messages.find(message => message.id === 1).error.name, "NotFoundError");
    assert.equal(typeof await authorize(fixture, page, 2), "string");
  } finally { page.disconnect(); }
});

test("a chooser can refresh an empty scan but cannot select from another tab", async () => {
  const devices = [];
  const fixture = loadBackground({ devices });
  const page = port(); fixture.connect(page);
  try {
    request(page, 1);
    await tick();
    assert.equal((await answer(fixture, "init")).devices.length, 0);
    devices.push(nativeDevice());
    assert.equal((await answer(fixture, "refresh")).devices[0].device, "attachment-1");
    const selection = { type: "fox-webusb-chooser-v1", token: fixture.api._state().chooser.token, action: "select", device: "attachment-1" };
    assert.equal(await fixture.chooserMessage(selection, { tab: { id: 41, windowId: 2 } }), undefined);
    assert.equal(fixture.nativeMessages.some(message => message.op === "authorize"), false);
    assert.equal((await fixture.chooserMessage(selection)).ok, true);
  } finally { page.disconnect(); }
});

test("closing during authorization rolls back only the selected device and allows retry", async () => {
  let delayed;
  const fixture = loadBackground({ nativeResponse(message, listeners) {
    if (message.op === "authorize" && !delayed) delayed = () => respond(message, listeners);
    else respond(message, listeners);
  } });
  const page = port(); fixture.connect(page);
  try {
    request(page, 1);
    await tick();
    const selection = answer(fixture, "select", { device: "attachment-1" });
    await tick();
    assert.equal(typeof delayed, "function");
    await fixture.closeWindow();
    delayed();
    assert.equal((await selection).ok, false);
    await tick();
    assert.equal(page.messages.find(message => message.id === 1).error.name, "NotFoundError");
    assert.equal(page.messages.some(message => message.event === "connect"), false);
    assert.deepEqual(fixture.nativeMessages.filter(message => message.op === "revoke").map(message => message.params.device), ["attachment-1"]);
    assert.equal(typeof await authorize(fixture, page, 2), "string");
  } finally { page.disconnect(); }
});

test("pausing requests rejects new grants before starting the host", async () => {
  const fixture = loadBackground({ acceptRequests: false });
  const page = port(); fixture.connect(page);
  try {
    request(page, 1);
    await tick();
    assert.equal(page.messages.find(message => message.id === 1).error.code, "USB_REQUESTS_PAUSED");
    assert.equal(fixture.nativeMessages.length, 0);
  } finally { page.disconnect(); }
});

test("HID filters select a separate capability and cancel resolves an empty array", async () => {
  const hid = { device: "attachment-1", descriptor: { vendorId: 0xcafe, productId: 0x4011,
    collections: [{ usagePage: 0xff00, usage: 2, inputReports: [], children: [] }] } };
  const fixture = loadBackground({ devices: [nativeDevice()], hidDevices: [hid] });
  const page = port(); fixture.connect(page);
  const requestHID = (id, usage) => {
    const filters = Array.from({ length: 219 }, (_, vendorId) => ({ vendorId }));
    filters.push({ usagePage: 0xff00, usage });
    page.send({ id, method: "hidRequestDevice", args: { filters, exclusionFilters: [] } });
  };
  try {
    const usbAlias = await authorize(fixture, page, 1);
    requestHID(2, 3);
    await tick();
    assert.equal((await answer(fixture, "init")).devices.length, 0);
    await fixture.closeWindow();
    await tick();
    assert.equal(page.messages.find(m => m.id === 2).result.length, 0);
    requestHID(3, 2);
    await tick();
    assert.equal((await answer(fixture, "select", { device: "attachment-1" })).ok, true);
    await tick();
    const hidAlias = page.messages.find(m => m.id === 3).result[0].device;
    assert.notEqual(usbAlias, hidAlias);
    page.send({ id: 4, method: "hidOpen", device: usbAlias, args: {} });
    page.send({ id: 5, method: "open", device: hidAlias, args: {} });
    page.send({ id: 6, method: "hidReceiveFeatureReport", device: hidAlias, args: { reportId: 2 } });
    await tick();
    assert.equal(page.messages.find(m => m.id === 4).error.code, "ACCESS_DENIED");
    assert.equal(page.messages.find(m => m.id === 5).error.code, "ACCESS_DENIED");
    assert.equal(page.messages.find(m => m.id === 6).result, "AQI=");
    page.send({ id: 7, method: "hidForget", device: hidAlias, args: {} });
    await tick();
    page.send({ id: 8, method: "getDevices", args: {} });
    page.send({ id: 9, method: "hidGetDevices", args: {} });
    await tick();
    assert.equal(page.messages.find(m => m.id === 8).result[0].device, usbAlias);
    assert.equal(page.messages.find(m => m.id === 9).result.length, 0);
  } finally { page.disconnect(); }
});

test("a USB-only host reports that HID needs an update without dropping USB", async () => {
  const fixture = loadBackground({ devices: [nativeDevice()] });
  const page = port(); fixture.connect(page);
  try {
    const usbAlias = await authorize(fixture, page, 1);
    page.send({ id: 2, method: "hidRequestDevice", args: { filters: [], exclusionFilters: [] } });
    await tick();
    assert.equal(page.messages.find(m => m.id === 2).error.code, "HID_HOST_UPDATE_REQUIRED");
    page.send({ id: 3, method: "getDevices", args: {} });
    await tick();
    assert.equal(page.messages.find(m => m.id === 3).result[0].device, usbAlias);
  } finally { page.disconnect(); }
});

test("the settings probe exchanges versions without scanning or keeping an idle connection", async () => {
  const fixture = loadBackground({ extensionVersion: "0.4.0", nativeResponse(message, listeners) {
    for (const listener of listeners) listener({ v: 1, id: message.id, ok: true, result: { version: 1, hid: true, hostVersion: "0.5.0" } });
  } });
  assert.deepEqual({ ...await fixture.probe() }, { ok: true, hid: true, hostVersion: "0.5.0" });
  const firstPort = fixture.native;
  assert.deepEqual(fixture.nativeMessages.map(({ op, params }) => [op, params.extensionVersion]), [["hello", "0.4.0"]]);
  await fixture.probe();
  assert.notEqual(fixture.native, firstPort);
});

test("a strict v1 host accepts the legacy hello on the same port with the next ID", async () => {
  let firstPort;
  const fixture = loadBackground({ extensionVersion: "0.4.0", nativeResponse(message, listeners) {
    if ("extensionVersion" in message.params) {
      firstPort = fixture.native;
      for (const listener of listeners) listener({ v: 1, id: message.id, ok: false, error: { name: "TypeError", code: "INVALID_PARAMS" } });
    } else {
      respond(message, listeners);
    }
  } });
  assert.deepEqual({ ...await fixture.probe() }, { ok: true, hid: false, hostVersion: null });
  assert.ok(firstPort);
  assert.equal(fixture.native, firstPort);
  assert.deepEqual(fixture.nativeMessages.map(({ id, op, params }) => [id, op, { ...params }]), [
    [1, "hello", { extensionVersion: "0.4.0" }], [2, "hello", {}],
  ]);
});

test("an invalid legacy hello is not retried again", async () => {
  const fixture = loadBackground({ extensionVersion: "0.4.0", nativeResponse(message, listeners) {
    for (const listener of listeners) listener({ v: 1, id: message.id, ok: false, error: { name: "TypeError", code: "INVALID_PARAMS" } });
  } });
  assert.deepEqual({ ...await fixture.probe() }, { ok: false, code: "INVALID_PARAMS" });
  assert.deepEqual(fixture.nativeMessages.map(({ id }) => id), [1, 2]);
});

test("the legacy fallback shares the original five-second hello deadline", async () => {
  let rejectFirst;
  const fixture = loadBackground({ extensionVersion: "0.4.0", fakeTimers: true, nativeResponse(message, listeners) {
    if (message.id === 1) rejectFirst = () => {
      for (const listener of listeners) listener({ v: 1, id: message.id, ok: false, error: { name: "TypeError", code: "INVALID_PARAMS" } });
    };
  } });
  const probe = fixture.probe();
  fixture.advanceTime(4999);
  rejectFirst();
  await tick();
  assert.deepEqual(fixture.nativeMessages.map(({ id }) => id), [1, 2]);
  fixture.advanceTime(1);
  // Also release the future timer in a regression that resets the deadline.
  const unresolved = {};
  const result = await Promise.race([probe, tick().then(() => unresolved)]);
  fixture.advanceTime(5000);
  assert.deepEqual({ ...result }, { ok: false, code: "TIMEOUT" });
});

test("invalid or missing manifest versions use only the legacy hello", async () => {
  for (const extensionVersion of [undefined, "0.4.0\n", "0.4.1000000000", "v0.4.0", "0.04.0"]) {
    const fixture = loadBackground({ extensionVersion });
    assert.equal((await fixture.probe()).ok, true);
    assert.deepEqual(fixture.nativeMessages.map(({ params }) => ({ ...params })), [{}]);
  }
});

test("update lookup compares stable versions numerically and derives the canonical release URL", async () => {
  const result = await checkLatestRelease("0.9.99", async (url, options) => {
    assert.equal(url, "https://api.github.com/repos/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/releases/latest");
    assert.equal(options.credentials, "omit");
    assert.equal(options.redirect, "error");
    assert.ok(options.signal instanceof AbortSignal);
    return new Response(JSON.stringify({ tag_name: "v0.10.0", draft: false, prerelease: false, html_url: "https://untrusted.example/" }));
  });
  assert.deepEqual(result, { state: "newer", version: "0.10.0", url: "https://github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/releases/tag/v0.10.0" });
  const unprefixed = await checkLatestRelease("0.4.0", async () => new Response(JSON.stringify({ tag_name: "0.4.1" })));
  assert.equal(unprefixed.url, "https://github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/releases/tag/0.4.1");
});

test("update lookup exposes no link for current, missing, malformed or failed responses", async () => {
  for (const tag of ["v0.4.0", "0.3.99"]) {
    assert.deepEqual(await checkLatestRelease("0.4.0", async () => new Response(JSON.stringify({ tag_name: tag }))), { state: "current" });
  }
  assert.deepEqual(await checkLatestRelease("0.4.0", async () => new Response(null, { status: 404 })), { state: "no-release" });
  for (const tag_name of ["v9.0.0/../custom", "v9.0.0%2Fcustom", "v9.0.0-rc.1", "v9.0.0\n", "v09.0.0", "v1000000000.0.0"]) {
    await assert.rejects(checkLatestRelease("0.4.0", async () => new Response(JSON.stringify({ tag_name }))));
  }
  await assert.rejects(checkLatestRelease("0.4.0", async () => new Response(null, { status: 429 })));
  await assert.rejects(checkLatestRelease("0.4.0", async () => new Response(JSON.stringify({ tag_name: "v9.0.0", prerelease: true }))));
});

function respond(message, listeners) {
  const result = message.op === "hello" ? { version: 1 } : message.op === "scan" ? { devices: [nativeDevice()] } : responseFor(message);
  for (const listener of listeners) listener({ v: 1, id: message.id, ok: true, result });
}

test("filter validation enforces dependent fields and bounded arrays", () => {
  const { api } = loadBackground();
  assert.equal(api.validateFilter({ productId: 1 }), false);
  assert.equal(api.validateFilter({ classCode: 0xff, protocolCode: 1 }), false);
  assert.equal(api.validateFilter({ vendorId: 0xcafe, productId: 0x4011, classCode: 0xff }), true);
  assert.equal(api.validateFilter({ vendorId: 0x10000 }), false);
  assert.equal(api.matchesFilter({ descriptor }, { vendorId: 0xcafe, productId: 0x4011 }), true);
  assert.equal(api.matchesFilter({ descriptor }, { vendorId: 0xbeef }), false);
});

test("ungranted getDevices is empty and chooser request stays pending until selection", async () => {
  const fixture = loadBackground({ devices: [nativeDevice()] });
  const p = port(); fixture.connect(p);
  p.send({ id: 1, method: "getDevices", args: {} });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(Array.isArray(p.messages[0].result), true);
  assert.equal(p.messages[0].result.length, 0);
  p.send({ id: 2, method: "requestDevice", args: { filters: [{ vendorId: 0xcafe }] } });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(fixture.api._state().chooser.devices.length, 1);
  assert.equal(p.messages.some(message => message.id === 2), false);
  p.disconnect();
});

test("unknown aliases cannot reach native operations", async () => {
  const fixture = loadBackground({ devices: [nativeDevice()] });
  const p = port(); fixture.connect(p);
  p.send({ id: 1, method: "open", device: "forged", args: {} });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(p.messages[0].error.name, "SecurityError");
  assert.equal(fixture.nativeMessages.some(message => message.op === "open"), false);
  p.disconnect();
});

test("device operations send exact native parameter names and preserve result shapes", async () => {
  const fixture = loadBackground({ devices: [nativeDevice()] });
  const p = port(); fixture.connect(p);
  const session = fixture.api._state().sessions.get(p);
  const alias = await authorize(fixture, p, 1);
  const result = await fixture.api.dispatch(session, { method: "transferOut", device: alias, args: { endpointNumber: 3, data: "AQI=" } });
  const request = fixture.nativeMessages.find(message => message.op === "transfer_out");
  assert.equal(request.params.session, session.id);
  assert.equal(request.params.device, "attachment-1");
  assert.equal(request.params.endpointNumber, 3);
  assert.equal(request.params.data, "AQI=");
  assert.equal(result.status, "ok"); assert.equal(result.bytesWritten, 2);
  p.disconnect();
});

test("a five-second transfer RPC timeout invalidates the grant without replay", async () => {
  const fixture = loadBackground({ fakeTimers: true, nativeResponse(message, listeners) {
    if (message.op !== "transfer_out") respond(message, listeners);
  } });
  const p = port(); fixture.connect(p);
  try {
    const alias = await authorize(fixture, p, 1);
    p.send({ id: 2, method: "transferOut", device: alias, args: { endpointNumber: 3, data: "AQI=" } });
    await tick();
    fixture.advanceTime(5000);
    await tick();
    assert.equal(p.messages.find(message => message.id === 2).error.code, "TIMEOUT");
    assert.equal(p.messages.filter(message => message.event === "disconnect").length, 1);
    p.send({ id: 3, method: "getDevices", args: {} });
    await tick();
    assert.equal(p.messages.find(message => message.id === 3).result.length, 0);
    assert.equal(fixture.nativeMessages.filter(message => message.op === "transfer_out").length, 1);
  } finally { p.disconnect(); }
});

test("late native disconnect cannot invalidate a replacement grant", async () => {
  const fixture = loadBackground({ nativeResponse: respond });
  const p = port(); fixture.connect(p);
  try {
    await authorize(fixture, p, 1);
    const first = fixture.native;
    first.disconnect();
    await authorize(fixture, p, 2);
    assert.notEqual(fixture.native, first);
    first.disconnect();
    p.send({ id: 3, method: "getDevices", args: {} });
    await tick();
    assert.equal(p.messages.find(message => message.id === 3).result.length, 1);
    assert.equal(p.messages.filter(message => message.event === "disconnect").length, 1);
  } finally { p.disconnect(); }
});

test("forget invalidates the alias and emits one disconnect record", async () => {
  const fixture = loadBackground({ devices: [nativeDevice()] });
  const p = port(); fixture.connect(p);
  const session = fixture.api._state().sessions.get(p);
  const alias = await authorize(fixture, p, 1);
  p.send({ id: 2, method: "forget", device: alias, args: {} });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(session.devices.has(alias), false);
  const events = p.messages.filter(message => message.event === "disconnect");
  assert.equal(events.length, 1);
  assert.equal(events[0].device.device, alias);
  p.disconnect();
});
