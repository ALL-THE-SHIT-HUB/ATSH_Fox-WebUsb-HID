/* Fox WebUSB background coordinator. Native IDs and sessions stay here; pages only see aliases. */
(() => {
  "use strict";

  const EXTENSION_ID = "fox-webusb@all-the-shit-hub.github";
  const PORT_NAME = "fox-webusb-document-v1";
  const CHOOSER_PREFIX = "fox-webusb-chooser-v1";
  const MAX_FILTERS = 32;
  const ALLOWED_METHODS = new Set([
    "getDevices", "requestDevice", "open", "close", "forget", "selectConfiguration", "claimInterface",
    "releaseInterface", "selectAlternateInterface", "controlTransferIn", "controlTransferOut", "clearHalt",
    "transferIn", "transferOut", "reset", "isochronousTransferIn", "isochronousTransferOut",
  ]);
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
  let chooser = null;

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
      const id = nativeNextID++;
      const timer = setTimeout(() => {
        if (native === connection && generation === nativeGeneration && nativePending.has(id)) {
          nativePending.delete(id); reject(err("NetworkError", "TIMEOUT")); disconnectNative();
        }
      }, 5000);
      nativePending.set(id, {
        resolve: result => {
          clearTimeout(timer);
          if (!result || result.version !== 1) { reject(err("NotSupportedError", "VERSION")); disconnectNative(); }
          else resolve(result);
        },
        reject: failure => { clearTimeout(timer); reject(failure); },
      });
      try { connection.postMessage({ v: 1, id, op: "hello", params: {} }); }
      catch (_) { nativePending.delete(id); clearTimeout(timer); reject(err("NetworkError", "HOST_UNAVAILABLE")); disconnectNative(); }
    });
    if (native === connection) nativeHello = hello;
    return hello.catch(failure => {
      if (native === connection && generation === nativeGeneration) disconnectNative();
      throw failure;
    });
  }
  async function nativeCall(op, params, expected) {
    if (!(NATIVE_OPS.has(op) || ["scan", "authorize", "revoke", "end_session"].includes(op))) throw err("NotSupportedError", "UNSUPPORTED");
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
  function sendEvent(session, event, alias, record = session.devices.get(alias)) {
    try { session.port.postMessage({ event, device: record ? { device: alias, descriptor: record.descriptor, configurationValue: record.configurationValue } : { device: alias } }); } catch (_) {}
  }
  function makeRecord(device, alias) {
    return { device: alias, descriptor: device.descriptor, configurationValue: device.configurationValue ?? null, opened: false };
  }
  async function scan(expected) {
    const result = await nativeCall("scan", {}, expected);
    if (!result || !Array.isArray(result.devices)) throw err("NetworkError", "IO");
    return result.devices;
  }
  function refresh(session, devices) {
    const current = new Map(devices.map(device => [device.device, device]));
    for (const [alias, record] of Array.from(session.devices)) {
      const nativeID = session.aliasToNative.get(alias);
      const fresh = current.get(nativeID);
      if (!fresh) {
        session.devices.delete(alias); session.aliasToNative.delete(alias); session.nativeToAlias.delete(nativeID);
        sendEvent(session, "disconnect", alias, record);
      } else {
        record.descriptor = fresh.descriptor;
        if (fresh.configurationValue !== null && fresh.configurationValue !== undefined) record.configurationValue = fresh.configurationValue;
      }
    }
    return Array.from(session.devices.values(), record => ({ device: record.device, descriptor: record.descriptor, configurationValue: record.configurationValue }));
  }
  function stopIdle() {
    const active = chooser || Array.from(sessions.values()).some(session => session.devices.size || session.pending > 0);
    if (!active && pollTimer) { clearInterval(pollTimer); pollTimer = null; }
    if (!active && native && nativePending.size === 0) disconnectNative();
  }
  function startPolling() {
    if (pollTimer) return;
    pollTimer = setInterval(async () => {
      const connection = native;
      if (pollBusy || !connection || !Array.from(sessions.values()).some(session => session.devices.size)) return;
      pollBusy = true;
      try {
        const devices = await scan(connection);
        if (native !== connection) return;
        for (const session of sessions.values()) if (session.devices.size) refresh(session, devices);
      } catch (_) {} finally { pollBusy = false; stopIdle(); }
    }, 1000);
  }

  function removeChooserTab(pending) {
    const remove = id => { if (browserAPI?.tabs?.remove) browserAPI.tabs.remove(id).catch(() => {}); };
    if (pending.tabId !== null) remove(pending.tabId);
    else if (pending.tabPromise) pending.tabPromise.then(tab => remove(tab.id), () => {});
  }
  function finishChooser(result, failure) {
    const pending = chooser;
    if (!pending) return;
    chooser = null;
    clearTimeout(pending.timer);
    if (failure) pending.reject(failure); else pending.resolve(result);
    removeChooserTab(pending);
    stopIdle();
  }
  async function chooseDevice(session, filters, exclusions) {
    if (chooser) throw err("AbortError", "CANCELLED");
    let resolveChoice;
    let rejectChoice;
    const choice = new Promise((resolve, reject) => { resolveChoice = resolve; rejectChoice = reject; });
    const pending = { token: token(), session, devices: [], filters, exclusions, connection: null,
      tabId: null, tabPromise: null, requestedURL: null, timer: null, confirming: false,
      resolve: resolveChoice, reject: rejectChoice };
    chooser = pending;
    pending.timer = setTimeout(() => finishChooser(null, err("NotFoundError", "NOT_FOUND")), 30000);
    const initialScan = scan();
    pending.connection = native;
    initialScan.then(async records => {
      if (chooser !== pending || !sessions.has(session.port)) return;
      if (native !== pending.connection) throw err("NetworkError", "HOST_UNAVAILABLE");
      const devices = records.filter(device => matchesFilters(device, filters, exclusions));
      if (!devices.length) throw err("NotFoundError", "NOT_FOUND");
      pending.devices = devices;
      pending.requestedURL = browserAPI.runtime.getURL("chooser.html") + "?token=" + encodeURIComponent(pending.token);
      pending.tabPromise = browserAPI.tabs.create({ url: pending.requestedURL });
      const tab = await pending.tabPromise;
      if (chooser === pending) pending.tabId = tab.id;
    }).catch(failure => {
      if (chooser === pending) finishChooser(null, failure?.name ? failure : err("NetworkError", "HOST_UNAVAILABLE"));
    });
    return choice;
  }
  async function dispatch(session, message) {
    const method = message.method;
    const args = message.args ?? {};
    if (typeof method !== "string" || !ALLOWED_METHODS.has(method) || !validateArgs(method, args)) throw err("TypeError", "INVALID_PARAMS");
    if (method === "isochronousTransferIn" || method === "isochronousTransferOut") throw err("NotSupportedError", "UNSUPPORTED");
    if (method === "getDevices") {
      if (!session.devices.size) return [];
      const connection = native;
      const devices = await scan(connection);
      return native === connection ? refresh(session, devices) : [];
    }
    if (method === "requestDevice") return chooseDevice(session, args.filters, args.exclusionFilters || []);
    const alias = message.device;
    if (typeof alias !== "string" || alias.length < 1 || alias.length > 128) throw err("TypeError", "INVALID_PARAMS");
    const record = session.devices.get(alias);
    if (!record) throw err("SecurityError", "ACCESS_DENIED");
    const base = { session: session.id, device: session.aliasToNative.get(alias) };
    const connection = native;
    let op = method;
    let params = base;
    switch (method) {
      case "forget":
        session.devices.delete(alias); session.aliasToNative.delete(alias); session.nativeToAlias.delete(base.device);
        sendEvent(session, "disconnect", alias, record);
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
    const pendingAtReceive = chooser;
    if (!isObject(message) || !pendingAtReceive || message.type !== CHOOSER_PREFIX || message.token !== pendingAtReceive.token || sender?.id !== EXTENSION_ID || !sender?.tab || sender.frameId !== 0 || sender.tab.incognito) return undefined;
    try {
      const tab = await pendingAtReceive.tabPromise;
      if (sender.url !== pendingAtReceive.requestedURL || sender.tab.id !== tab.id || chooser !== pendingAtReceive) return undefined;
      pendingAtReceive.tabId = tab.id;
    } catch (_) { return undefined; }
    if (message.action === "init") return { origin: pendingAtReceive.session.origin, devices: pendingAtReceive.devices.map(device => ({ device: device.device, descriptor: device.descriptor, configurationValue: device.configurationValue })) };
    if (message.action === "cancel") { if (!pendingAtReceive.confirming) finishChooser(null, err("NotFoundError", "NOT_FOUND")); return { ok: true }; }
    if (message.action !== "select" || pendingAtReceive.confirming || typeof message.device !== "string" || !pendingAtReceive.devices.some(device => device.device === message.device)) return { ok: false };
    pendingAtReceive.confirming = true;
    try {
      const connection = pendingAtReceive.connection;
      const fresh = (await scan(connection)).find(device => device.device === message.device);
      if (!fresh || !matchesFilters(fresh, pendingAtReceive.filters, pendingAtReceive.exclusions)) throw err("NotFoundError", "NOT_FOUND");
      if (chooser !== pendingAtReceive || !sessions.has(pendingAtReceive.session.port)) return { ok: false };
      await nativeCall("authorize", { session: pendingAtReceive.session.id, device: fresh.device }, connection);
      if (chooser !== pendingAtReceive || !sessions.has(pendingAtReceive.session.port) || native !== connection) {
        if (native === connection) disconnectNative();
        return { ok: false };
      }
      const existing = pendingAtReceive.session.nativeToAlias.get(fresh.device);
      if (existing) {
        const record = pendingAtReceive.session.devices.get(existing);
        record.descriptor = fresh.descriptor;
        if (fresh.configurationValue !== null && fresh.configurationValue !== undefined) record.configurationValue = fresh.configurationValue;
        startPolling();
        finishChooser({ device: existing, descriptor: record.descriptor, configurationValue: record.configurationValue }, null);
        return { ok: true };
      }
      const alias = token();
      const record = makeRecord(fresh, alias);
      pendingAtReceive.session.devices.set(alias, record);
      pendingAtReceive.session.aliasToNative.set(alias, fresh.device);
      pendingAtReceive.session.nativeToAlias.set(fresh.device, alias);
      startPolling();
      finishChooser({ device: alias, descriptor: record.descriptor, configurationValue: record.configurationValue }, null);
      sendEvent(pendingAtReceive.session, "connect", alias, record);
      return { ok: true };
    } catch (failure) {
      if (chooser === pendingAtReceive) finishChooser(null, failure?.name ? failure : err("NetworkError", "IO"));
      return { ok: false };
    }
  }

  browserAPI?.runtime?.onConnect?.addListener(onPort);
  browserAPI?.runtime?.onMessage?.addListener(chooserMessage);
  browserAPI?.tabs?.onRemoved?.addListener(tabId => { if (chooser?.tabId === tabId) finishChooser(null, err("NotFoundError", "NOT_FOUND")); });
  browserAPI?.tabs?.onUpdated?.addListener((tabId, changeInfo) => {
    if (chooser?.tabId === tabId && changeInfo.url && changeInfo.url !== chooser.requestedURL) finishChooser(null, err("NotFoundError", "NOT_FOUND"));
  });
  if (typeof globalThis !== "undefined") globalThis.__foxWebUSBBackground = { validateFilter, matchesFilter, matchesFilters, dispatch, onPort, chooserMessage, _state: () => ({ sessions, chooser }) };
})();
