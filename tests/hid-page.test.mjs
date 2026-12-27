import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { createContext, runInContext } from "node:vm";

const source = readFileSync(new URL("../extension/hid-api.js", import.meta.url), "utf8");

function fixture({ secure = true, top = true, native = false, bridge = true } = {}) {
  const listeners = new EventTarget();
  const context = createContext({
    windowEvents: listeners,
    EventTarget, Event, DOMException, CustomEvent: class CustomEvent extends Event {
      constructor(type, init = {}) { super(type, init); this.detail = init.detail; }
    },
    isSecureContext: secure, origin: "https://example.test", document: { visibilityState: "visible" },
    addEventListener: listeners.addEventListener.bind(listeners),
    dispatchEvent: listeners.dispatchEvent.bind(listeners),
    Uint8Array,
  });
  runInContext(`
    globalThis.window = globalThis;
    globalThis.addEventListener = (...args) => windowEvents.addEventListener(...args);
    globalThis.top = ${top ? "globalThis" : "{}"};
    globalThis.Navigator = class Navigator {};
    globalThis.navigator = new Navigator();
    navigator.userActivation = { isActive: false };
    Uint8Array.fromBase64 ??= (encoded) => Uint8Array.from(decodeBase64(encoded));
    Uint8Array.prototype.toBase64 ??= function () { return encodeBase64(this); };
    ${native ? 'Object.defineProperty(Navigator.prototype, "hid", { value: "native WebHID" });' : ""}
  `, context);
  const ports = [];
  context.encodeBase64 = (bytes) => Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64");
  context.decodeBase64 = (value) => Buffer.from(value, "base64");
  context.__foxWebUSBRequestV1 = bridge ? (method, alias, args) => new Promise((resolve) => {
    ports.push({ method, alias, args: JSON.parse(args), resolve });
  }) : undefined;
  const run = (script) => runInContext(script, context);
  run(source);
  return { context, ports, run, emit(detail) { listeners.dispatchEvent(Object.assign(new Event("fox-webusb-event-v1"), { detail })); } };
}

const descriptor = {
  vendorId: 0x1234, productId: 0xabcd, productName: "AULA keyboard", collections: [
    { usagePage: 0xff00, usage: 1, type: 1, children: [], inputReports: [], outputReports: [{ reportId: 2, items: [] }], featureReports: [{ reportId: 3, items: [] }] },
  ],
};
const record = { device: "hid-alias", descriptor };
const isError = (name) => (error) => error.name === name;
function reply(port, value) { port.resolve({ ok: true, result: value }); }

async function request(f, method, result) {
  const promise = f.run("navigator.hid.getDevices()");
  reply(f.ports.at(-1), result);
  assert.equal(f.ports.at(-1).method, method);
  return promise;
}

 test("navigator HID detection is secure, top-level, stable, and preserves native support", async () => {
  assert.equal(fixture({ native: true }).run("navigator.hid"), "native WebHID");
  assert.equal(fixture({ secure: false }).run("\"hid\" in navigator"), false);
  assert.equal(fixture({ top: false }).run("\"hid\" in navigator"), false);
  const f = fixture();
  assert.equal(f.run("navigator.hid === navigator.hid && navigator.hid instanceof HID"), true);
  assert.equal(f.run("[HIDDevice, HIDConnectionEvent, HIDInputReportEvent].every(x => typeof x === 'function')"), true);
  assert.throws(() => f.run("new HID()"), { name: "TypeError" });
  const missingBridge = fixture({ bridge: false });
  assert.equal(missingBridge.run("navigator.hid instanceof HID"), true);
  await assert.rejects(missingBridge.run("navigator.hid.getDevices()"), isError("NetworkError"));
});

test("getDevices and requestDevice return stable array-shaped devices and honor WebHID filter validation", async () => {
  const f = fixture();
  const list = f.run("navigator.hid.getDevices()");
  assert.equal(f.ports[0].method, "hidGetDevices");
  assert.deepEqual(f.ports[0].args, {});
  reply(f.ports[0], [record]);
  const [device] = await list;
  assert.equal(device.vendorId, descriptor.vendorId);
  assert.equal(device.productName, descriptor.productName);
  assert.equal(device.collections[0].featureReports[0].reportId, 3);
  assert.equal(Object.isFrozen(device.collections), true);
  assert.equal((await request(f, "hidGetDevices", [record]))[0], device);

  f.run("navigator.userActivation.isActive = true");
  const selection = f.run("navigator.hid.requestDevice({ filters: [{ vendorId: 0x1234 }], exclusionFilters: [{ usagePage: 0xff00, usage: 1 }] })");
  const call = f.ports.at(-1);
  assert.equal(call.method, "hidRequestDevice");
  assert.deepEqual(call.args, { filters: [{ vendorId: 0x1234 }], exclusionFilters: [{ usagePage: 0xff00, usage: 1 }] });
  reply(call, [record]);
  assert.deepEqual(await selection, [device]);
  const cancelled = f.run("navigator.hid.requestDevice({ filters: [] })");
  reply(f.ports.at(-1), []);
  assert.deepEqual(await cancelled, []);
  const catalog = f.run("navigator.hid.requestDevice({ filters: [...Array(219).fill({vendorId: 1}), {vendorId: 2, productId: 3, usagePage: undefined, usage: undefined}] })");
  const catalogCall = f.ports.at(-1);
  assert.equal(catalogCall.args.filters.length, 220);
  assert.deepEqual(catalogCall.args.filters.at(-1), { vendorId: 2, productId: 3 });
  reply(catalogCall, []);
  assert.equal((await catalog).length, 0);
  for (const options of [undefined, {}, { filters: [{}] }, { filters: [{ productId: 1 }] }, { filters: [{ usage: 1 }] }, { filters: [{ usagePage: null, usage: null }] }, { filters: [], exclusionFilters: [] }, { filters: [{ vendorId: 65536 }] }, { filters: Array(513).fill({ vendorId: 1 }) }]) {
    await assert.rejects(Promise.resolve().then(() => f.run(`navigator.hid.requestDevice(${options === undefined ? "undefined" : JSON.stringify(options)})`)), isError("TypeError"));
  }
  f.run("navigator.userActivation.isActive = false");
  await assert.rejects(f.run("navigator.hid.requestDevice({ filters: [] })"), isError("SecurityError"));
});

test("open, reports, and feature report receive preserve typed array offsets and DataView", async () => {
  const f = fixture();
  const [device] = await request(f, "hidGetDevices", [record]);
  const opening = device.open();
  assert.equal(f.ports.at(-1).method, "hidOpen");
  reply(f.ports.at(-1), null);
  await opening;
  assert.equal(device.opened, true);
  const sending = device.sendFeatureReport(3, new DataView(Uint8Array.of(0, 0x12, 0x34, 0xff).buffer, 1, 2));
  assert.equal(f.ports.at(-1).method, "hidSendFeatureReport");
  assert.deepEqual(f.ports.at(-1).args, { reportId: 3, data: "EjQ=" });
  reply(f.ports.at(-1), null);
  await sending;
  const receiving = device.receiveFeatureReport(3);
  assert.deepEqual(f.ports.at(-1).args, { reportId: 3 });
  reply(f.ports.at(-1), "Rm94");
  const bytes = await receiving;
  assert.equal(bytes.constructor, f.run("DataView"));
  assert.deepEqual(Array.from(new Uint8Array(bytes.buffer, bytes.byteOffset, bytes.byteLength)), [70, 111, 120]);
  const reporting = device.sendReport(2, Uint8Array.of(1, 2));
  assert.equal(f.ports.at(-1).method, "hidSendReport");
  assert.equal(f.ports.at(-1).args.data, "AQI=");
  reply(f.ports.at(-1), null);
  await reporting;
  await assert.rejects(device.sendReport(0, new Uint8Array()), isError("TypeError"));
  await assert.rejects(device.sendFeatureReport(3, new Uint8Array(4097)), isError("TypeError"));
  const closing = device.close();
  reply(f.ports.at(-1), null);
  await closing;
  assert.equal(device.opened, false);
});

test("connect, inputreport, disconnect and forget maintain stable identity and revoke state", async () => {
  const f = fixture();
  const events = [];
  f.context.events = events;
  f.run("navigator.hid.onconnect = event => events.push(event); navigator.hid.ondisconnect = event => events.push(event)");
  f.emit({ kind: "hid", event: "connect", device: record });
  assert.equal(events.length, 1);
  const [device] = await request(f, "hidGetDevices", [record]);
  f.context.device = device;
  assert.equal(f.run("events[0] instanceof HIDConnectionEvent && events[0].device === device"), true);
  const opening = device.open();
  reply(f.ports.at(-1), null);
  await opening;
  device.oninputreport = (event) => events.push(event);
  f.emit({ kind: "hid", event: "inputreport", device: record, reportId: 3, data: "AQID" });
  assert.equal(events.at(-1).constructor, f.run("HIDInputReportEvent"));
  assert.equal(events.at(-1).device, device);
  assert.deepEqual(Array.from(new Uint8Array(events.at(-1).data.buffer)), [1, 2, 3]);
  const forgetting = device.forget();
  assert.equal(f.ports.at(-1).method, "hidForget");
  reply(f.ports.at(-1), null);
  await forgetting;
  assert.equal(device.opened, false);
  assert.equal(events.filter((event) => event.type === "disconnect").length, 1);
  assert.equal(events.at(-1).type, "disconnect");
  f.emit({ kind: "hid", event: "disconnect", device: record });
  assert.equal(events.filter((event) => event.type === "disconnect").length, 1);
});
