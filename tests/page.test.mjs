import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { createContext, runInContext } from "node:vm";

const source = (path) => readFileSync(new URL(`../extension/${path}`, import.meta.url), "utf8");
const bridge = source("content-bridge.js");
const facade = source("page-api.js");

function signal() {
  const listeners = [];
  return {
    addListener(listener) { listeners.push(listener); },
    emit(...args) { for (const listener of listeners) listener(...args); },
  };
}

function windowFixture({ content = true, page = true, native = false } = {}) {
  const ports = [];
  const browser = {
    extension: { inIncognitoContext: false },
    runtime: {
      connect({ name }) {
        assert.equal(name, "fox-webusb-document-v1");
        const port = {
          onMessage: signal(), onDisconnect: signal(), sent: [], disconnected: false,
          postMessage(message) { this.sent.push(structuredClone(message)); },
          disconnect() { this.disconnected = true; },
          reply(request, result) { this.onMessage.emit({ id: request.id, result }); },
          reject(request, name, code) { this.onMessage.emit({ id: request.id, error: { name, code } }); },
          event(event, device) { this.onMessage.emit({ event, device }); },
        };
        ports.push(port);
        return port;
      },
    },
  };
  class CustomEvent extends Event {
    constructor(type, { detail }) { super(type); this.detail = detail; }
  }
  const windowEvents = new EventTarget();
  const context = createContext({
    EventTarget, Event, CustomEvent, DOMException, browser,
    addEventListener: windowEvents.addEventListener.bind(windowEvents),
    dispatchEvent: windowEvents.dispatchEvent.bind(windowEvents),
    isSecureContext: true,
    origin: "http://localhost:8765",
    location: { protocol: "http:", hostname: "localhost" },
    document: { visibilityState: "visible" },
    cloneInto: (value) => structuredClone(value),
    exportFunction: (fn, target, options) => {
      if (options) {
        assert.equal(options.allowCrossOriginArguments, false);
        target[options.defineAs] = fn;
      }
      return fn;
    },
    encodeBase64: (bytes) => Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64"),
    decodeBase64: (encoded) => Buffer.from(encoded, "base64"),
  });
  const run = (script) => runInContext(script, context);
  run(`
    globalThis.window = globalThis.top = globalThis;
    globalThis.Navigator = class Navigator {};
    globalThis.navigator = new Navigator();
    navigator.userActivation = { isActive: false };
    Uint8Array.fromBase64 ??= (encoded) => Uint8Array.from(decodeBase64(encoded));
    Uint8Array.prototype.toBase64 ??= function () { return encodeBase64(this); };
    ${native ? 'Object.defineProperty(Navigator.prototype, "usb", { value: "native WebUSB" });' : ""}
  `);
  if (content) run(bridge);
  if (page) run(facade);
  return {
    ports, run, context,
    lifecycle(type, { persisted = true, trusted = true } = {}) {
      const event = new Event(type);
      Object.defineProperties(event, { isTrusted: { value: trusted }, persisted: { value: persisted } });
      windowEvents.dispatchEvent(event);
    },
    activate() { run("navigator.userActivation.isActive = true"); },
  };
}

const configurations = [1, 2].map((configurationValue) => ({
  configurationValue, configurationName: null,
  interfaces: [{
    interfaceNumber: 2,
    alternates: [0, 1].map((alternateSetting) => ({
      alternateSetting, interfaceClass: 255, interfaceSubclass: 2, interfaceProtocol: 4, interfaceName: null,
      endpoints: [{ endpointNumber: alternateSetting + 1, direction: "in", type: "bulk", packetSize: 64 }],
    })),
  }],
}));
const descriptor = {
  vendorId: 0xcafe, productId: 0x4011, bcdUSB: 0x0210, bcdDevice: 0x1299,
  deviceClass: 0, deviceSubclass: 0, deviceProtocol: 0,
  manufacturerName: null, productName: "Test Fixture", serialNumber: null, configurations,
};
const record = { device: "granted-alias", descriptor, configurationValue: 1 };
const isError = (name, message) => (error) => error.name === name && (message === undefined || error.message === message);

async function selection(fixture, attachment = record) {
  fixture.activate();
  const result = fixture.run("navigator.usb.requestDevice({ filters: [] })");
  const port = fixture.ports.at(-1);
  const request = port.sent.at(-1);
  assert.equal(request.method, "requestDevice");
  port.reply(request, attachment);
  port.event("connect", attachment);
  return result;
}

async function complete(port, promise, method, result, args) {
  const request = port.sent.at(-1);
  assert.equal(request.method, method);
  if (args) assert.deepEqual(request.args, args);
  port.reply(request, result);
  return promise;
}

test("the navigator getter preserves native support and resolves a bridge loaded later", async () => {
  assert.equal(windowFixture({ native: true }).run("navigator.usb"), "native WebUSB");
  const fixture = windowFixture({ content: false });
  const { run, ports } = fixture;
  assert.equal(run("navigator.usb === navigator.usb"), true);
  assert.equal(run("Object.getOwnPropertyDescriptor(Navigator.prototype, 'usb').set"), undefined);
  await assert.rejects(run("navigator.usb.getDevices()"), isError("NetworkError", "HOST_UNAVAILABLE"));
  run(bridge);
  const list = run("navigator.usb.getDevices()");
  assert.equal((await complete(ports[0], list, "getDevices", [], {})).length, 0);
});

test("website feature checks recognize WebUSB and receive the exposed device and event types", async () => {
  const fixture = windowFixture();
  const { run, context } = fixture;
  assert.equal(run("navigator.usb instanceof USB && typeof window.USBDevice === 'function'"), true);
  assert.throws(() => run("new USBDevice()"), { name: "TypeError" });
  assert.throws(() => run("new USB()"), { name: "TypeError" });
  run("navigator.usb.onconnect = event => globalThis.connected = event");
  context.selected = await selection(fixture);
  assert.equal(run("selected instanceof USBDevice && connected instanceof USBConnectionEvent && connected.device === selected"), true);
  assert.equal(run("const data = new DataView(new ArrayBuffer(2)); new USBInTransferResult('ok', data).data === data"), true);
  assert.equal(run("new USBOutTransferResult('ok').bytesWritten"), 0);
});

test("the isolated bridge rejects invalid activation, methods, aliases, lengths, and encodings before connecting", async () => {
  const fixture = windowFixture({ page: false });
  const { run, ports } = fixture;
  const call = (method, alias, args) => run(`__foxWebUSBRequestV1(${JSON.stringify(method)}, ${JSON.stringify(alias)}, ${JSON.stringify(args)})`);
  assert.equal((await call("requestDevice", "", '{"filters":[]}')).error.name, "SecurityError");
  fixture.activate();
  run('document.visibilityState = "hidden"');
  assert.equal((await call("requestDevice", "", '{"filters":[]}')).error.name, "SecurityError");
  run('document.visibilityState = "visible"');
  const invalid = [
    ["requestDevice", "", '{"filters":[],"userActivation":true}'],
    ["requestDevice", "", '{"filters":[{"productId":1}]}'],
    ["requestDevice", "", JSON.stringify({ filters: Array.from({ length: 33 }, () => ({})) })],
    ["requestDevice", "", `{${" ".repeat(256 * 1024)}}`],
    ["requestDevice", "", '{"filters":[{"serialNumber":"' + "🙂".repeat(70_000) + '"}]}'],
    ["getDevices", "other-document", "{}"],
    ["open", "", "{}"],
    ["scan", "", "{}"],
    ["transferIn", record.device, '{"endpointNumber":0,"length":1}'],
    ["transferIn", record.device, '{"endpointNumber":1,"length":65537}'],
    ["transferOut", record.device, '{"endpointNumber":1,"data":"Zg"}'],
    ["transferOut", record.device, '{"endpointNumber":1,"data":"Zh=="}'],
    ["transferOut", record.device, '{"endpointNumber":1,"data":"Zg\u005cn="}'],
    ["controlTransferOut", record.device, '{"setup":{"requestType":"vendor","recipient":"device","request":256,"value":0,"index":0},"data":""}'],
  ];
  for (const request of invalid) assert.equal((await call(...request)).error.code, "INVALID_PARAMS", request[0]);
  const callback = await run('__foxWebUSBRequestV1("getDevices", "", () => "{}")');
  assert.equal(callback.error.code, "INVALID_PARAMS");
  assert.equal(ports.length, 0);
});

test("document enumeration and events reuse a device, and only confirmed state transitions update nested getters", async () => {
  const fixture = windowFixture();
  const events = [];
  fixture.context.events = events;
  fixture.run('navigator.usb.onconnect = (event) => events.push(event)');
  const device = await selection(fixture);
  const port = fixture.ports[0];
  assert.equal(events.length, 1);
  assert.equal(events[0].device, device);
  assert.equal(await selection(fixture), device);
  assert.equal(events.length, 1);
  const list = await complete(port, fixture.run("navigator.usb.getDevices()"), "getDevices", [record]);
  assert.equal(list[0], device);
  assert.equal(device.usbVersionMajor, 2);
  assert.equal(device.usbVersionMinor, 1);
  assert.equal(device.usbVersionSubminor, 0);
  assert.equal(device.deviceVersionMajor, 12);
  const iface = device.configuration.interfaces[0];
  for (const array of [device.configurations, device.configuration.interfaces, iface.alternates, iface.alternate.endpoints]) {
    assert.equal(Object.isFrozen(array), true);
  }

  const opening = device.open();
  assert.equal(device.opened, false);
  await complete(port, opening, "open", { configurationValue: 1 });
  assert.equal(device.opened, true);
  const claiming = device.claimInterface(2);
  assert.equal(iface.claimed, false);
  await complete(port, claiming, "claimInterface", null, { interfaceNumber: 2 });
  assert.equal(iface.claimed, true);
  await complete(port, device.selectAlternateInterface(2, 1), "selectAlternateInterface", null, { interfaceNumber: 2, alternateSetting: 1 });
  assert.equal(iface.alternate.endpoints[0].endpointNumber, 2);

  const failure = device.selectConfiguration(2);
  port.reject(port.sent.at(-1), "InvalidStateError", "STATE");
  await assert.rejects(failure, isError("InvalidStateError", "STATE"));
  assert.equal(device.configuration.configurationValue, 1);
  assert.equal(iface.claimed, true);
  await complete(port, device.reset(), "reset", { configurationValue: 1 });
  assert.equal(iface.alternate.alternateSetting, 1);
  await complete(port, device.selectConfiguration(1), "selectConfiguration", null);
  assert.equal(iface.claimed, true);
  await complete(port, device.releaseInterface(2), "releaseInterface", null);
  assert.equal(iface.claimed, false);
  assert.equal(iface.alternate.alternateSetting, 0);
  await complete(port, device.selectConfiguration(2), "selectConfiguration", null);
  assert.equal(device.configuration.configurationValue, 2);
  await complete(port, device.close(), "close", null);
  assert.equal(device.opened, false);
});

test("transfer results preserve short data, status, and narrow BufferSource views", async () => {
  const fixture = windowFixture();
  const device = await selection(fixture);
  const port = fixture.ports[0];
  const setup = { requestType: "class", recipient: "interface", request: 0x22, value: 1, index: 2 };
  const view = fixture.run("new DataView(Uint8Array.of(0, 0x46, 0x6f, 0x78, 0xff).buffer, 1, 3)");
  const short = await complete(port, device.transferIn(1, 64), "transferIn", { status: "ok", data: "Rm94" }, { endpointNumber: 1, length: 64 });
  assert.equal(short.data.constructor, fixture.run("DataView"));
  assert.deepEqual(Array.from(new Uint8Array(short.data.buffer)), [0x46, 0x6f, 0x78]);
  const stalled = await complete(port, device.transferOut(1, view), "transferOut", { status: "stall", bytesWritten: 1 }, { endpointNumber: 1, data: "Rm94" });
  assert.equal(stalled.status, "stall");
  assert.equal(stalled.bytesWritten, 1);
  const slice = new Uint16Array(Uint8Array.of(0, 0, 0x46, 0x6f, 0xff, 0xff).buffer, 2, 1);
  await complete(port, device.controlTransferOut(setup, slice), "controlTransferOut", { status: "ok", bytesWritten: 2 }, { setup, data: "Rm8=" });
  await complete(port, device.controlTransferOut(setup), "controlTransferOut", { status: "ok", bytesWritten: 0 }, { setup, data: "" });
  const empty = await complete(port, device.controlTransferIn(setup, 0), "controlTransferIn", { status: "babble", data: null }, { setup, length: 0 });
  assert.equal(empty.data, null);
  assert.equal(empty.status, "babble");
  const max = new Uint8Array(64 * 1024);
  max[max.length - 1] = 255;
  await complete(port, device.transferOut(1, max), "transferOut", { status: "ok", bytesWritten: max.length }, { endpointNumber: 1, data: Buffer.from(max).toString("base64") });
  const before = port.sent.length;
  await assert.rejects(device.transferOut(1, new Uint8Array(max.length + 1)), isError("TypeError"));
  await assert.rejects(device.transferOut(1, null), isError("TypeError"));
  await assert.rejects(device.isochronousTransferOut(1, view, [3]), isError("NotSupportedError"));
  assert.equal(port.sent.length, before);
});

test("forget and a coincident disconnect do not resurrect a stale device or dispatch twice", async () => {
  const fixture = windowFixture();
  const device = await selection(fixture);
  const port = fixture.ports[0];
  await complete(port, device.open(), "open", { configurationValue: 1 });
  const seen = [];
  fixture.run("navigator.usb").ondisconnect = (event) => seen.push([event.device, event.device.opened]);
  const listing = fixture.run("navigator.usb.getDevices()");
  const oldList = port.sent.at(-1);
  const forgetting = device.forget();
  port.event("disconnect", record);
  await complete(port, forgetting, "forget", null);
  port.reply(oldList, [record]);
  assert.equal((await listing).length, 0);
  await assert.rejects(device.open(), isError("SecurityError"));
  assert.deepEqual(seen, [[device, false]]);
});

test("trusted pagehide cancels pending calls and BFCache restores through a different port", async () => {
  const fixture = windowFixture();
  const device = await selection(fixture);
  const port = fixture.ports[0];
  await complete(port, device.open(), "open", { configurationValue: 1 });
  const seen = [];
  fixture.run("navigator.usb").ondisconnect = (event) => seen.push(event.device);
  fixture.lifecycle("pagehide", { trusted: false });
  assert.equal(device.opened, true);
  const transfer = device.transferIn(1, 16);
  const transferRequest = port.sent.at(-1);
  const chooser = fixture.run("navigator.usb.requestDevice({ filters: [] })");
  const chooserRequest = port.sent.at(-1);
  const abortedTransfer = assert.rejects(transfer, isError("AbortError", "CANCELLED"));
  const abortedChooser = assert.rejects(chooser, isError("AbortError", "CANCELLED"));
  fixture.lifecycle("pagehide");
  await Promise.all([abortedTransfer, abortedChooser]);
  assert.equal(port.disconnected, true);
  assert.equal(device.opened, false);
  await assert.rejects(fixture.run("navigator.usb.getDevices()"), isError("AbortError"));
  fixture.lifecycle("pageshow", { trusted: false });
  await assert.rejects(fixture.run("navigator.usb.getDevices()"), isError("AbortError"));
  fixture.lifecycle("pageshow");

  const latest = fixture.run("navigator.usb.getDevices()");
  const freshPort = fixture.ports[1];
  assert.notEqual(freshPort, port);
  port.reply(transferRequest, { status: "ok", data: "AA==" });
  port.reply(chooserRequest, record);
  port.event("connect", record);
  port.onDisconnect.emit();
  assert.equal((await complete(freshPort, latest, "getDevices", [])).length, 0);
  const replacement = await selection(fixture, { ...record, device: "new-alias" });
  assert.notEqual(replacement, device);
  assert.deepEqual(seen, [device]);
});
