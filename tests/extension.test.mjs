import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";

function loadBackground({ devices = [], nativeResponse, fakeTimers = false } = {}) {
  const connectListeners = [];
  const messageListeners = [];
  const removedListeners = [];
  const nativeMessages = [];
  const nativeConnections = [];
  const timers = new Map();
  let nextTimer = 1;
  const setTimer = (callback, delay) => { const id = nextTimer++; timers.set(id, { callback, delay }); return id; };
  const clearTimer = id => timers.delete(id);
  function fireTimers(delay) {
    for (const [id, timer] of timers) if (timer.delay === delay) { timers.delete(id); timer.callback(); }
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
          for (const listener of nativeMessageListeners) listener({ id: message.id, result: { version: 1 } });
        } else if (message.op === "scan") {
          for (const listener of nativeMessageListeners) listener({ id: message.id, result: { devices } });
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
    crypto: { getRandomValues(bytes) { bytes.fill(0x11); return bytes; } },
    browser: {
      runtime: {
        connectNative() { return makeNative(); },
        getURL(path) { return `moz-extension://test/${path}`; },
        onConnect: { addListener(fn) { connectListeners.push(fn); } },
        onMessage: { addListener(fn) { messageListeners.push(fn); } },
      },
      tabs: {
        async create() { return { id: 41 }; },
        async remove(id) { removedListeners.push(id); },
        onRemoved: { addListener(fn) { removedListeners.push(fn); } },
        onUpdated: { addListener() {} },
      },
    },
  };
  vm.createContext(context);
  vm.runInContext(fs.readFileSync("extension/background.js", "utf8"), context, { filename: "background.js" });
  return {
    api: context.__foxWebUSBBackground,
    nativeMessages,
    get native() { return nativeConnections.at(-1); },
    fireTimers,
    connect(port, sender = { id: "fox-webusb@all-the-shit-hub.github", tab: { id: 7, incognito: false }, frameId: 0, url: "https://example.test/", origin: "https://example.test" }) {
      port.sender = sender;
      for (const listener of connectListeners) listener(port);
    },
    chooserMessage(message, sender = { id: "fox-webusb@all-the-shit-hub.github", tab: { id: 41, incognito: false }, frameId: 0, url: "moz-extension://test/chooser.html?token=11111111111111111111111111111111" }) {
      return messageListeners[0](message, sender);
    },
  };
}

function responseFor(message) {
  if (message.op === "open" || message.op === "reset") return { configurationValue: 1 };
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
    fixture.fireTimers(5000);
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
