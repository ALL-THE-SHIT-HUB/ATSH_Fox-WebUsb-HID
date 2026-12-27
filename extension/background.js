/* ATSH_Fox-WebUsb-HID background coordinator. Native IDs and sessions stay here; pages only see aliases. */
(() => {
  "use strict";

  const EXTENSION_ID = "fox-webusb@all-the-shit-hub.github";
  const PORT_NAME = "fox-webusb-document-v1";
  const CHOOSER_PREFIX = "fox-webusb-chooser-v1";
  const SETTINGS_PREFIX = "fox-webusb-settings-v1";
  const MAX_FILTERS = 32;
  const MAX_HID_FILTERS = 512;
  const ALLOWED_METHODS = new Set([
    "getDevices", "requestDevice", "open", "close", "forget", "selectConfiguration", "claimInterface",
    "releaseInterface", "selectAlternateInterface", "controlTransferIn", "controlTransferOut", "clearHalt",
    "transferIn", "transferOut", "reset", "isochronousTransferIn", "isochronousTransferOut",
  ]);
  const HID_OPS = new Map([
    ["hidOpen", "hid_open"], ["hidClose", "hid_close"], ["hidForget", "hid_revoke"],
    ["hidSendReport", "hid_send"], ["hidSendFeatureReport", "hid_send_feature"], ["hidReceiveFeatureReport", "hid_receive_feature"],
  ]);
  const HID_NATIVE = new Set(["hid_scan", "hid_authorize", "hid_read", ...HID_OPS.values()]);
  const NATIVE_OPS = new Set([
    "open", "close", "reset", "select_configuration", "claim_interface", "release_interface",
    "select_alternate", "control_in", "control_out", "clear_halt", "transfer_in", "transfer_out",
  ]);
  const browserAPI = typeof browser !== "undefined" ? browser : null;
  const sessions = new Map();
  let native = null;
  let nativeNextID = 1;
  let nativeGeneration = 0;
  let nativePending = new Map();
  let nativeHello = null;
  let pollTimer = null;
  let pollBusy = false;
  let reportsTimer = null;
  let reportsBusy = false;
  let chooser = null;
  let authorizing = null;
  let hostProbe = null;

  const token = () => {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
  };
  const isObject = value => value !== null && typeof value === "object" && !Array.isArray(value);
  const own = (value, key) => Object.prototype.hasOwnProperty.call(value, key);
  const uint = (value, max, min = 0) => Number.isInteger(value) && value >= min && value <= max;
  const err = (name, code) => ({ name, code });

  function validateSender(sender) {
    if (!sender || sender.id !== EXTENSION_ID || !sender.tab || sender.frameId !== 0 || sender.tab.incognito) return false;
    if (typeof sender.url !== "string" || typeof sender.origin !== "string") return false;
    try {
      const url = new URL(sender.url);
      return url.origin === sender.origin && (url.protocol === "https:" || (url.protocol === "http:" && (url.hostname === "localhost" || url.hostname === "127.0.0.1")));
    } catch (_) { return false; }
  }
  function validateFilter(filter) {
    if (!isObject(filter)) return false;
    const allowed = ["vendorId", "productId", "classCode", "subclassCode", "protocolCode", "serialNumber"];
    if (Object.keys(filter).some(key => !allowed.includes(key))) return false;
    for (const key of ["vendorId", "productId", "classCode", "subclassCode", "protocolCode"]) {
      if (own(filter, key) && !uint(filter[key], key === "vendorId" || key === "productId" ? 0xffff : 0xff)) return false;
    }
    if (own(filter, "serialNumber") && typeof filter.serialNumber !== "string") return false;
    return (!own(filter, "productId") || own(filter, "vendorId")) &&
      (!own(filter, "subclassCode") || own(filter, "classCode")) &&
      (!own(filter, "protocolCode") || own(filter, "subclassCode"));
  }
  function validateSetup(setup) {
    return isObject(setup) && Object.keys(setup).every(k => ["requestType", "recipient", "request", "value", "index"].includes(k)) &&
      ["standard", "class", "vendor"].includes(setup.requestType) && ["device", "interface", "endpoint", "other"].includes(setup.recipient) &&
      uint(setup.request, 0xff) && uint(setup.value, 0xffff) && uint(setup.index, 0xffff);
  }
  function validateArgs(method, args) {
    if (!isObject(args)) return false;
    const fields = {
      getDevices: [], requestDevice: ["filters", "exclusionFilters"], open: [], close: [], forget: [], reset: [],
      selectConfiguration: ["configurationValue"], claimInterface: ["interfaceNumber"], releaseInterface: ["interfaceNumber"],
      selectAlternateInterface: ["interfaceNumber", "alternateSetting"], controlTransferIn: ["setup", "length"],
      controlTransferOut: ["setup", "data"], clearHalt: ["direction", "endpointNumber"],
      transferIn: ["endpointNumber", "length"], transferOut: ["endpointNumber", "data"],
      isochronousTransferIn: ["endpointNumber", "packetLengths"], isochronousTransferOut: ["endpointNumber", "data", "packetLengths"],
    }[method];
    if (!fields || Object.keys(args).some(key => !fields.includes(key))) return false;
    const encoded = data => typeof data === "string" && data.length % 4 === 0 && data.length <= 87384 && /^[A-Za-z0-9+/]*={0,2}$/.test(data);
    switch (method) {
      case "requestDevice": return Array.isArray(args.filters) && args.filters.length <= MAX_FILTERS && args.filters.every(validateFilter) &&
        (args.exclusionFilters === undefined || (Array.isArray(args.exclusionFilters) && args.exclusionFilters.length <= MAX_FILTERS && args.exclusionFilters.every(validateFilter)));
      case "selectConfiguration": return uint(args.configurationValue, 0xff);
      case "claimInterface": case "releaseInterface": return uint(args.interfaceNumber, 0xff);
      case "selectAlternateInterface": return uint(args.interfaceNumber, 0xff) && uint(args.alternateSetting, 0xff);
      case "clearHalt": return ["in", "out"].includes(args.direction) && uint(args.endpointNumber, 15, 1);
      case "transferIn": return uint(args.endpointNumber, 15, 1) && uint(args.length, 65536);
      case "transferOut": return uint(args.endpointNumber, 15, 1) && encoded(args.data) && args.data.length <= 87384;
      case "controlTransferIn": return validateSetup(args.setup) && uint(args.length, 4088);
      case "controlTransferOut": return validateSetup(args.setup) && encoded(args.data) && args.data.length <= 5460;
      case "isochronousTransferIn": return uint(args.endpointNumber, 15, 1) && Array.isArray(args.packetLengths) && args.packetLengths.length <= 1024 && args.packetLengths.every(n => uint(n, 65536));
      case "isochronousTransferOut": return uint(args.endpointNumber, 15, 1) && encoded(args.data) && Array.isArray(args.packetLengths) && args.packetLengths.length <= 1024 && args.packetLengths.every(n => uint(n, 65536));
      default: return true;
    }
  }
  function validateHIDFilters(filters) {
    return Array.isArray(filters) && filters.length <= MAX_HID_FILTERS && filters.every(filter => isObject(filter) &&
      Object.keys(filter).length > 0 && Object.entries(filter).every(([key, value]) =>
        ["vendorId", "productId", "usagePage", "usage"].includes(key) && uint(value, 65535)) &&
      (!own(filter, "productId") || own(filter, "vendorId")) && (!own(filter, "usage") || own(filter, "usagePage")));
  }
  function matchesHID(record, filter) {
    const d = record.descriptor;
    return (!own(filter, "vendorId") || d.vendorId === filter.vendorId) &&
      (!own(filter, "productId") || d.productId === filter.productId) &&
      (!own(filter, "usagePage") || d.collections.some(collection => collection.usagePage === filter.usagePage &&
        (!own(filter, "usage") || collection.usage === filter.usage)));
  }
  function chooserMatches(record, pending) {
    if (pending.kind === "usb") return matchesFilters(record, pending.filters, pending.exclusions);
    return (!pending.filters.length || pending.filters.some(filter => matchesHID(record, filter))) &&
      !pending.exclusions.some(filter => matchesHID(record, filter));
  }
  function classTriples(record) {
    const d = record.descriptor || {};
    const triples = [[d.deviceClass, d.deviceSubclass, d.deviceProtocol]];
    for (const cfg of d.configurations || []) for (const intf of cfg.interfaces || []) for (const alt of intf.alternates || []) triples.push([alt.interfaceClass, alt.interfaceSubclass, alt.interfaceProtocol]);
    return triples;
  }
  function matchesFilter(record, filter) {
    const d = record.descriptor || {};
    if (own(filter, "vendorId") && d.vendorId !== filter.vendorId) return false;
    if (own(filter, "productId") && d.productId !== filter.productId) return false;
    if (own(filter, "serialNumber") && d.serialNumber !== filter.serialNumber) return false;
    const classKeys = ["classCode", "subclassCode", "protocolCode"];
    return !classKeys.some(key => own(filter, key)) || classTriples(record).some(triple => classKeys.every((key, i) => !own(filter, key) || triple[i] === filter[key]));
  }
  function matchesFilters(record, filters, exclusions) {
    return (filters.length === 0 || filters.some(filter => matchesFilter(record, filter))) && !exclusions.some(filter => matchesFilter(record, filter));
  }

  function disconnectNative() {
    if (!native) return;
    const old = native;
    native = null;
    nativeHello = null;
    nativeGeneration++;
    const pending = nativePending;
    nativePending = new Map();
    for (const request of pending.values()) request.reject(err("NetworkError", "HOST_UNAVAILABLE"));
    try { old.disconnect(); } catch (_) {}
    for (const session of sessions.values()) clearDevices(session, true);
    if (chooser?.connection === old) finishChooser(null, err("NetworkError", "HOST_UNAVAILABLE"));
    stopIdle();
  }
  function reportedVersion(version) {
    return typeof version === "string" && /^(?:0|[1-9]\d{0,8})(?:\.(?:0|[1-9]\d{0,8})){2}$/.exec(version)?.[0] === version ? version : null;
  }
  function ensureNative() {
    if (nativeHello) return nativeHello;
    if (!browserAPI?.runtime?.connectNative) return Promise.reject(err("NetworkError", "HOST_UNAVAILABLE"));
    let connection;
    try { connection = browserAPI.runtime.connectNative("fox_webusb"); }
    catch (_) { return Promise.reject(err("NetworkError", "HOST_UNAVAILABLE")); }
    native = connection;
    const generation = ++nativeGeneration;
    nativeNextID = 1;
    connection.onMessage.addListener(message => {
      if (native !== connection || generation !== nativeGeneration || !message || !uint(message.id, Number.MAX_SAFE_INTEGER, 1)) return;
      const request = nativePending.get(message.id);
      if (!request) return;
      nativePending.delete(message.id);
      if (message.error) {
        if (message.error.code === "HOST_UNAVAILABLE") disconnectNative();
        request.reject(message.error);
      } else request.resolve(message.result);
    });
    connection.onDisconnect.addListener(() => { if (native === connection && generation === nativeGeneration) disconnectNative(); });
    const hello = new Promise((resolve, reject) => {
      let id;
      const timer = setTimeout(() => {
        if (native === connection && generation === nativeGeneration && nativePending.delete(id)) {
          reject(err("NetworkError", "TIMEOUT")); disconnectNative();
        }
      }, 5000);
      function sendHello(extensionVersion) {
        id = nativeNextID++;
        nativePending.set(id, {
          resolve: result => {
            clearTimeout(timer);
            if (!result || result.version !== 1) { reject(err("NotSupportedError", "VERSION")); disconnectNative(); }
            else resolve(result);
          },
          reject: failure => {
            // Strict v1 hosts reject the new field without completing the handshake.
            if (extensionVersion && failure.code === "INVALID_PARAMS") sendHello();
            else { clearTimeout(timer); reject(failure); }
          },
        });
        const params = extensionVersion ? { extensionVersion } : {};
        try { connection.postMessage({ v: 1, id, op: "hello", params }); }
        catch (_) { nativePending.delete(id); clearTimeout(timer); reject(err("NetworkError", "HOST_UNAVAILABLE")); disconnectNative(); }
      }
      sendHello(reportedVersion(browserAPI.runtime.getManifest?.()?.version));
    });
    if (native === connection) nativeHello = hello;
    return hello.catch(failure => {
      if (native === connection && generation === nativeGeneration) disconnectNative();
      throw failure;
    });
  }
  async function nativeCall(op, params, expected) {
    if (!(NATIVE_OPS.has(op) || HID_NATIVE.has(op) || ["scan", "authorize", "revoke", "end_session"].includes(op))) throw err("NotSupportedError", "UNSUPPORTED");
    if (expected !== undefined && (expected === null || native !== expected)) throw err("NetworkError", "HOST_UNAVAILABLE");
    const hello = ensureNative();
    const connection = native;
    const generation = nativeGeneration;
    await hello;
    if (!connection || native !== connection || generation !== nativeGeneration) throw err("NetworkError", "HOST_UNAVAILABLE");
    if (nativeNextID > Number.MAX_SAFE_INTEGER) {
      disconnectNative();
      throw err("NetworkError", "HOST_UNAVAILABLE");
    }
    if (nativePending.size >= 32) throw err("NetworkError", "RESOURCE_LIMIT");
    const id = nativeNextID++;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        if (native === connection && generation === nativeGeneration && nativePending.has(id)) {
          nativePending.delete(id); reject(err("NetworkError", "TIMEOUT")); disconnectNative();
        }
      }, 5000);
      nativePending.set(id, {
        resolve: result => { clearTimeout(timer); resolve(result); },
        reject: failure => { clearTimeout(timer); reject(failure); },
      });
      try { connection.postMessage({ v: 1, id, op, params }); }
      catch (_) { nativePending.delete(id); clearTimeout(timer); reject(err("NetworkError", "HOST_UNAVAILABLE")); disconnectNative(); }
    });
  }

  function clearDevices(session, emit) {
    for (const [alias, record] of session.devices) {
      session.devices.delete(alias);
      if (emit) sendEvent(session, "disconnect", alias, record);
    }
    session.aliasToNative.clear();
    session.nativeToAlias.clear();
  }
  function pageRecord(record) {
    const { device, descriptor, kind, configurationValue } = record;
    return kind === "hid" ? { device, descriptor } : { device, descriptor, configurationValue };
  }
  function sendEvent(session, event, alias, record = session.devices.get(alias)) {
    try { session.port.postMessage({ event, kind: record.kind, device: pageRecord(record) }); } catch (_) {}
  }
  function makeRecord(device, alias, kind) {
    return { device: alias, kind, descriptor: device.descriptor, configurationValue: device.configurationValue ?? null, opened: false };
  }
  const nativeOp = (kind, op) => kind === "hid" ? `hid_${op}` : op;
  async function scan(expected, kind = "usb") {
    const result = await nativeCall(nativeOp(kind, "scan"), {}, expected);
    if (!result || !Array.isArray(result.devices)) throw err("NetworkError", "IO");
    return result.devices;
  }
  const attachmentKey = (kind, id) => `${kind}:${id}`;
  function removeDevice(session, alias, record) {
    session.nativeToAlias.delete(attachmentKey(record.kind, session.aliasToNative.get(alias)));
    session.aliasToNative.delete(alias);
    session.devices.delete(alias);
    sendEvent(session, "disconnect", alias, record);
  }
  function hasDevice(session, kind, opened = false) {
    for (const record of session.devices.values()) if (record.kind === kind && (!opened || record.opened)) return true;
    return false;
  }
  function refresh(session, devices, kind) {
    const current = new Map(devices.map(device => [device.device, device]));
    for (const [alias, record] of session.devices) {
      if (record.kind !== kind) continue;
      const nativeID = session.aliasToNative.get(alias);
      const fresh = current.get(nativeID);
      if (!fresh) {
        removeDevice(session, alias, record);
      } else {
        record.descriptor = fresh.descriptor;
        if (fresh.configurationValue != null) record.configurationValue = fresh.configurationValue;
      }
    }
  }
  function stopIdle() {
    const active = chooser || hostProbe || Array.from(sessions.values()).some(session => session.devices.size || session.pending > 0);
    if (!active && pollTimer) { clearInterval(pollTimer); pollTimer = null; }
    if (reportsTimer && !Array.from(sessions.values()).some(session => hasDevice(session, "hid", true))) {
      clearInterval(reportsTimer); reportsTimer = null;
    }
    if (!active && native && nativePending.size === 0) disconnectNative();
  }
  function startPolling() {
    if (pollTimer) return;
    pollTimer = setInterval(async () => {
      const connection = native;
      if (pollBusy || !connection || !Array.from(sessions.values()).some(session => session.devices.size)) return;
      pollBusy = true;
      try {
        for (const kind of ["usb", "hid"]) {
          if (native !== connection || !Array.from(sessions.values()).some(session => hasDevice(session, kind))) continue;
          try {
            const devices = await scan(connection, kind);
            if (native === connection) for (const session of sessions.values()) if (hasDevice(session, kind)) refresh(session, devices, kind);
          } catch (_) {}
        }
      } finally { pollBusy = false; stopIdle(); }
    }, 1000);
  }

  function collectionHasInput(collection) {
    return collection.inputReports.length > 0 || collection.children.some(collectionHasInput);
  }
  function startHIDReports() {
    if (reportsTimer) return;
    reportsTimer = setInterval(async () => {
      const connection = native;
      if (reportsBusy || !connection) return;
      reportsBusy = true;
      try {
        for (const session of sessions.values()) {
          for (const [alias, record] of session.devices) {
            if (native !== connection || record.kind !== "hid" || !record.opened || !record.descriptor.collections.some(collectionHasInput)) continue;
            try {
              const report = await nativeCall("hid_read", { session: session.id, device: session.aliasToNative.get(alias) }, connection);
              if (report && record.opened && session.devices.get(alias) === record) {
                session.port.postMessage({ kind: "hid", event: "inputreport", device: { device: alias }, reportId: report.reportId, data: report.data });
              }
            } catch (failure) {
              if (failure.code === "NOT_FOUND" && session.devices.get(alias) === record) removeDevice(session, alias, record);
            }
          }
        }
      } finally { reportsBusy = false; stopIdle(); }
    }, 16);
  }
  function finishChooser(result, failure, windowClosed = false) {
    const pending = chooser;
    if (!pending) return;
    chooser = null;
    clearTimeout(pending.timer);
    if (pending.window && !windowClosed) {
      pending.window.then(({ id }) => browserAPI.windows.remove(id)).catch(() => {});
    }
    if (pending.kind === "hid" && (!failure || failure.name === "NotFoundError")) pending.resolve(result ? [result] : []);
    else if (failure) pending.reject(failure);
    else pending.resolve(result);
    stopIdle();
  }
  const chooserDevices = pending => ({
    origin: pending.session.origin,
    kind: pending.kind,
    devices: pending.devices.map(({ device, descriptor }) => ({ device, descriptor })),
  });
  async function scanForChooser(pending) {
    const records = await scan(pending.connection, pending.kind);
    pending.devices = records.filter(device => chooserMatches(device, pending));
  }
  async function prepareChooser(pending) {
    const { acceptRequests } = await browserAPI.storage.local.get({ acceptRequests: true });
    if (chooser !== pending) return;
    if (!acceptRequests) throw err("SecurityError", "USB_REQUESTS_PAUSED");
    if (authorizing) await authorizing;
    if (chooser !== pending) return;
    const hello = ensureNative();
    pending.connection = native;
    const capabilities = await hello;
    if (chooser !== pending) return;
    if (pending.kind === "hid" && capabilities.hid !== true) throw err("NotSupportedError", "HID_HOST_UPDATE_REQUIRED");
    // Open even when the filter returned no matches, so the user can retry after plugging in a device.
    await scanForChooser(pending);
    if (chooser !== pending) return;
    pending.window = browserAPI.windows.create({ url: pending.requestedURL, type: "popup", width: 492, height: 570, focused: true });
    await pending.window;
  }
  async function chooseDevice(session, filters, exclusions, kind = "usb") {
    if (chooser) throw err("AbortError", "REQUEST_IN_PROGRESS");
    let resolveChoice;
    let rejectChoice;
    const choice = new Promise((resolve, reject) => { resolveChoice = resolve; rejectChoice = reject; });
    const secret = token();
    const pending = { token: secret, session, kind, devices: [], filters, exclusions, connection: null, window: null,
      requestedURL: browserAPI.runtime.getURL("chooser.html") + "?token=" + secret,
      confirming: false, resolve: resolveChoice, reject: rejectChoice };
    chooser = pending;
    pending.timer = setTimeout(() => finishChooser(null, err("NotFoundError", "NOT_FOUND")), 60000);
    prepareChooser(pending).catch(failure => {
      if (chooser === pending) finishChooser(null, failure?.code ? failure : err("NetworkError", "CHOOSER_UNAVAILABLE"));
    }).finally(stopIdle);
    return choice;
  }
  async function getDevices(session, kind) {
    if (!hasDevice(session, kind)) return [];
    const connection = native;
    const devices = await scan(connection, kind);
    if (native !== connection) return [];
    refresh(session, devices, kind);
    const result = [];
    for (const record of session.devices.values()) if (record.kind === kind) result.push(pageRecord(record));
    return result;
  }
  async function dispatchHID(session, method, args, alias) {
    if (!isObject(args)) throw err("TypeError", "INVALID_PARAMS");
    const keys = Object.keys(args);
    if (method === "hidGetDevices" && keys.length === 0) return getDevices(session, "hid");
    if (method === "hidRequestDevice" && keys.length === 2 && validateHIDFilters(args.filters) && validateHIDFilters(args.exclusionFilters)) {
      return chooseDevice(session, args.filters, args.exclusionFilters, "hid");
    }
    const op = HID_OPS.get(method);
    const sending = op === "hid_send" || op === "hid_send_feature";
    const report = sending || op === "hid_receive_feature";
    if (!op || keys.length !== (sending ? 2 : report ? 1 : 0) || (report && !uint(args.reportId, 255)) ||
        (sending && !(typeof args.data === "string" && args.data.length <= 5464 && args.data.length % 4 === 0 && /^[A-Za-z0-9+/]*={0,2}$/.test(args.data))) ||
        typeof alias !== "string" || !alias || alias.length > 128) throw err("TypeError", "INVALID_PARAMS");
    const record = session.devices.get(alias);
    if (record?.kind !== "hid") throw err("SecurityError", "ACCESS_DENIED");
    const params = { session: session.id, device: session.aliasToNative.get(alias) };
    if (report) params.reportId = args.reportId;
    if (sending) params.data = args.data;
    const connection = native;
    if (op === "hid_revoke") removeDevice(session, alias, record);
    try {
      const result = await nativeCall(op, params, connection);
      if (op === "hid_open" && session.devices.get(alias) === record) {
        record.opened = true;
        if (record.descriptor.collections.some(collectionHasInput)) startHIDReports();
      }
      if (op === "hid_close") record.opened = false;
      return result ?? null;
    } catch (failure) {
      if (op === "hid_revoke" && native === connection) disconnectNative();
      if (failure.code === "NOT_FOUND" && session.devices.get(alias) === record) removeDevice(session, alias, record);
      throw failure;
    }
  }
  async function dispatch(session, message) {
    const method = message.method;
    const args = message.args ?? {};
    if (typeof method !== "string") throw err("TypeError", "INVALID_PARAMS");
    if (method.startsWith("hid")) return dispatchHID(session, method, args, message.device);
    if (!ALLOWED_METHODS.has(method) || !validateArgs(method, args)) throw err("TypeError", "INVALID_PARAMS");
    if (method === "isochronousTransferIn" || method === "isochronousTransferOut") throw err("NotSupportedError", "UNSUPPORTED");
    if (method === "getDevices") return getDevices(session, "usb");
    if (method === "requestDevice") return chooseDevice(session, args.filters, args.exclusionFilters || []);
    const alias = message.device;
    if (typeof alias !== "string" || alias.length < 1 || alias.length > 128) throw err("TypeError", "INVALID_PARAMS");
    const record = session.devices.get(alias);
    if (record?.kind !== "usb") throw err("SecurityError", "ACCESS_DENIED");
    const base = { session: session.id, device: session.aliasToNative.get(alias) };
    const connection = native;
    let op = method;
    let params = base;
    switch (method) {
      case "forget":
        removeDevice(session, alias, record);
        try { await nativeCall("revoke", base, connection); }
        catch (failure) { if (native === connection) disconnectNative(); throw failure; }
        return null;
      case "selectConfiguration": op = "select_configuration"; params = { ...base, configurationValue: args.configurationValue }; break;
      case "claimInterface": op = "claim_interface"; params = { ...base, interfaceNumber: args.interfaceNumber }; break;
      case "releaseInterface": op = "release_interface"; params = { ...base, interfaceNumber: args.interfaceNumber }; break;
      case "selectAlternateInterface": op = "select_alternate"; params = { ...base, interfaceNumber: args.interfaceNumber, alternateSetting: args.alternateSetting }; break;
      case "controlTransferIn": op = "control_in"; params = { ...base, setup: args.setup, length: args.length }; break;
      case "controlTransferOut": op = "control_out"; params = { ...base, setup: args.setup, data: args.data }; break;
      case "clearHalt": op = "clear_halt"; params = { ...base, direction: args.direction, endpointNumber: args.endpointNumber }; break;
      case "transferIn": op = "transfer_in"; params = { ...base, endpointNumber: args.endpointNumber, length: args.length }; break;
      case "transferOut": op = "transfer_out"; params = { ...base, endpointNumber: args.endpointNumber, data: args.data }; break;
    }
    const result = await nativeCall(op, params, connection);
    if ((method === "open" || method === "reset") && result && own(result, "configurationValue")) record.configurationValue = result.configurationValue;
    if (method === "open") record.opened = true;
    if (method === "close") record.opened = false;
    return result ?? null;
  }
  function onPort(port) {
    const sender = port.sender;
    if (port.name !== PORT_NAME || !validateSender(sender)) { try { port.disconnect(); } catch (_) {} return; }
    const session = { port, id: token(), origin: sender.origin, devices: new Map(), aliasToNative: new Map(), nativeToAlias: new Map(), pending: 0 };
    sessions.set(port, session);
    port.onMessage.addListener(message => {
      if (!isObject(message) || !own(message, "id") || typeof message.method !== "string") return;
      session.pending++;
      dispatch(session, message).then(result => {
        try { port.postMessage({ id: message.id, result }); } catch (_) {}
      }, failure => {
        try { port.postMessage({ id: message.id, error: failure?.name ? failure : err("NetworkError", "IO") }); } catch (_) {}
      }).finally(() => { session.pending--; stopIdle(); });
    });
    port.onDisconnect.addListener(() => {
      sessions.delete(port);
      if (chooser?.session === session) finishChooser(null, err("AbortError", "CANCELLED"));
      const connection = native;
      if (connection) nativeCall("end_session", { session: session.id }, connection).catch(() => {
        if (native === connection) disconnectNative();
      }).finally(stopIdle);
      session.devices.clear(); session.aliasToNative.clear(); session.nativeToAlias.clear();
      stopIdle();
    });
  }
  async function chooserMessage(message, sender) {
    const pending = chooser;
    if (!pending?.window || message.token !== pending.token || sender.url !== pending.requestedURL ||
        !sender.tab || sender.frameId !== 0 || sender.tab.incognito) return undefined;
    const win = await pending.window;
    if (chooser !== pending || sender.tab.windowId !== win.id || sender.tab.id !== win.tabs[0].id) return undefined;
    if (message.action === "init") return chooserDevices(pending);
    if (message.action === "cancel") { finishChooser(null, err("NotFoundError", "NOT_FOUND")); return { ok: true }; }
    if (pending.confirming || !(message.action === "refresh" ||
        (message.action === "select" && pending.devices.some(device => device.device === message.device)))) return { ok: false };
    pending.confirming = true;
    let settleAuthorization;
    try {
      await scanForChooser(pending);
      if (chooser !== pending) return { ok: false };
      if (message.action === "refresh") return chooserDevices(pending);
      const fresh = pending.devices.find(device => device.device === message.device);
      if (!fresh) return { ...chooserDevices(pending), changed: true };
      const { session, connection } = pending;
      const key = attachmentKey(pending.kind, fresh.device);
      const existing = session.nativeToAlias.get(key);
      if (existing) {
        const record = session.devices.get(existing);
        record.descriptor = fresh.descriptor;
        if (fresh.configurationValue != null) record.configurationValue = fresh.configurationValue;
        finishChooser(pageRecord(record), null);
        return { ok: true };
      }
      const params = { session: session.id, device: fresh.device };
      authorizing = new Promise(resolve => { settleAuthorization = resolve; });
      await nativeCall(nativeOp(pending.kind, "authorize"), params, connection);
      if (chooser !== pending) {
        if (native === connection) {
          try { await nativeCall(nativeOp(pending.kind, "revoke"), params, connection); }
          catch (_) { if (native === connection) disconnectNative(); }
        }
        return { ok: false };
      }
      const alias = token();
      const record = makeRecord(fresh, alias, pending.kind);
      session.devices.set(alias, record);
      session.aliasToNative.set(alias, fresh.device);
      session.nativeToAlias.set(key, alias);
      startPolling();
      finishChooser(pageRecord(record), null);
      sendEvent(session, "connect", alias, record);
      return { ok: true };
    } catch (failure) {
      if (chooser === pending) finishChooser(null, failure?.name ? failure : err("NetworkError", "IO"));
      return { ok: false };
    } finally {
      if (settleAuthorization) { authorizing = null; settleAuthorization(); }
      pending.confirming = false;
      stopIdle();
    }
  }

  function probeHost() {
    return hostProbe ??= ensureNative().then(info => ({
      ok: true,
      hid: info.hid === true,
      hostVersion: reportedVersion(info.hostVersion),
    }), error => ({ ok: false, code: error.code }))
      .finally(() => { hostProbe = null; stopIdle(); });
  }
  function onMessage(message, sender) {
    if (!isObject(message) || sender?.id !== EXTENSION_ID) return undefined;
    if (message.type === CHOOSER_PREFIX) return chooserMessage(message, sender);
    if (message.type === SETTINGS_PREFIX && message.action === "probe" &&
        sender.url === browserAPI.runtime.getURL("settings.html")) return probeHost();
    return undefined;
  }
  function watchChooserWindow(check, windowClosed = false) {
    const pending = chooser;
    pending?.window?.then(win => {
      if (chooser === pending && check(win, pending)) finishChooser(null, err("NotFoundError", "NOT_FOUND"), windowClosed);
    }, () => {});
  }
  browserAPI?.runtime?.onConnect?.addListener(onPort);
  browserAPI?.runtime?.onMessage?.addListener(onMessage);
  browserAPI?.windows?.onRemoved?.addListener(id => watchChooserWindow(win => win.id === id, true));
  browserAPI?.tabs?.onUpdated?.addListener((id, { url }) => {
    if (url) watchChooserWindow((win, pending) => win.tabs[0].id === id && pending.requestedURL !== url);
  });
  if (typeof globalThis !== "undefined") globalThis.__foxWebUSBBackground = { validateFilter, matchesFilter, matchesFilters, dispatch, onPort, _state: () => ({ sessions, chooser }) };
})();
