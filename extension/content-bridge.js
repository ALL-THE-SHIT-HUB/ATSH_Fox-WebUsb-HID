(() => {
  "use strict";

  if (!window.isSecureContext || window.origin === "null" || window.top !== window ||
      browser.extension.inIncognitoContext) return;
  const { protocol, hostname } = window.location;
  if (protocol !== "https:" && !(protocol === "http:" && (hostname === "localhost" || hostname === "127.0.0.1"))) return;

  const maxFrame = 256 * 1024;
  const maxPending = 32;
  const maxEndpointData = 64 * 1024;
  const maxControlData = 4088;
  const maxHIDData = 4096;
  const base64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
  const invalid = { ok: false, error: { name: "TypeError", code: "INVALID_PARAMS" } };
  const denied = { ok: false, error: { name: "SecurityError", code: "ACCESS_DENIED" } };
  const cancelled = { ok: false, error: { name: "AbortError", code: "CANCELLED" } };
  const unavailable = { ok: false, error: { name: "NetworkError", code: "HOST_UNAVAILABLE" } };
  const resourceLimit = { ok: false, error: { name: "NetworkError", code: "RESOURCE_LIMIT" } };

  const integer = (value, max, min = 0) => Number.isInteger(value) && value >= min && value <= max;
  const octet = (value) => integer(value, 255);
  const word = (value) => integer(value, 65535);
  const endpoint = (value) => integer(value, 15, 1);
  const direction = (value) => value === "in" || value === "out";
  const isRecord = (value) => value !== null && typeof value === "object" && !Array.isArray(value);
  const has = (record, field) => Object.hasOwn(record, field);

  function fields(value, required, optional = {}) {
    return isRecord(value) &&
      Object.entries(required).every(([key, check]) => has(value, key) && check(value[key])) &&
      Object.keys(value).every((key) => has(required, key) || (has(optional, key) && optional[key](value[key])));
  }

  function filters(value) {
    return Array.isArray(value) && value.length <= 32 && value.every((filter) => fields(filter, {}, {
      vendorId: word, productId: word, classCode: octet, subclassCode: octet, protocolCode: octet,
      serialNumber: (value) => typeof value === "string" && value.length <= 256,
    }) && (!has(filter, "productId") || has(filter, "vendorId")) &&
      (!has(filter, "subclassCode") || has(filter, "classCode")) &&
      (!has(filter, "protocolCode") || has(filter, "subclassCode")));
  }

  function hidFilters(value) {
    return Array.isArray(value) && value.length <= 512 && value.every(filter => fields(filter, {}, {
      vendorId: word, productId: word, usagePage: word, usage: word,
    }) && Object.keys(filter).length > 0 && (!has(filter, "productId") || has(filter, "vendorId")) &&
      (!has(filter, "usage") || has(filter, "usagePage")));
  }

  const setup = (value) => fields(value, {
    requestType: (value) => value === "standard" || value === "class" || value === "vendor",
    recipient: (value) => value === "device" || value === "interface" || value === "endpoint" || value === "other",
    request: octet, value: word, index: word,
  });

  function data(max) {
    return (value) => {
      if (typeof value !== "string" || value.length % 4 !== 0 || value.length > 4 * Math.ceil(max / 3)) return false;
      const padding = value.endsWith("==") ? 2 : value.endsWith("=") ? 1 : 0;
      const end = value.length - padding;
      if (value.length / 4 * 3 - padding > max) return false;
      const bad = /[^a-zA-Z0-9+/]/.exec(value);
      if (bad && bad.index !== end) return false;
      return padding === 0 || (base64Alphabet.indexOf(value[end - 1]) & (padding === 2 ? 15 : 3)) === 0;
    };
  }

  const noArgs = {};
  const interfaceArg = { interfaceNumber: octet };
  const methods = {
    hidGetDevices: noArgs, hidRequestDevice: { filters: hidFilters, exclusionFilters: hidFilters },
    hidOpen: noArgs, hidClose: noArgs, hidForget: noArgs,
    hidSendReport: { reportId: octet, data: data(maxHIDData) },
    hidSendFeatureReport: { reportId: octet, data: data(maxHIDData) },
    hidReceiveFeatureReport: { reportId: octet },
    getDevices: noArgs, requestDevice: { filters }, open: noArgs, close: noArgs, forget: noArgs, reset: noArgs,
    selectConfiguration: { configurationValue: octet },
    claimInterface: interfaceArg, releaseInterface: interfaceArg,
    selectAlternateInterface: { interfaceNumber: octet, alternateSetting: octet },
    clearHalt: { direction, endpointNumber: endpoint },
    controlTransferIn: { setup, length: (value) => integer(value, maxControlData) },
    controlTransferOut: { setup, data: data(maxControlData) },
    transferIn: { endpointNumber: endpoint, length: (value) => integer(value, maxEndpointData) },
    transferOut: { endpointNumber: endpoint, data: data(maxEndpointData) },
  };

  function withinFrame(value) {
    let bytes = value.length;
    if (bytes <= Math.floor(maxFrame / 3)) return true;
    for (let index = 0; index < value.length; index++) {
      const point = value.codePointAt(index);
      if (point <= 0x7f) continue;
      bytes += point <= 0x7ff ? 1 : 2;
      if (point > 0xffff) index++;
      if (bytes > maxFrame) return false;
    }
    return true;
  }

  let activeDocument = true;
  let connection;

  function emit(event, device, extra) {
    window.dispatchEvent(new window.CustomEvent("fox-webusb-event-v1", {
      detail: cloneInto({ event, device, ...extra }, window),
    }));
  }

  function end(port, failure, disconnect) {
    if (connection !== port) return;
    connection = undefined;
    if (disconnect) port.channel.disconnect();
    for (const { resolve } of port.pending.values()) resolve(failure);
    port.pending.clear();
    for (const { device, kind } of port.devices.values()) emit("disconnect", device, { kind });
  }

  function remember(port, device, kind) {
    port.devices.set(device.device, { device, kind });
  }

  function receive(port, message) {
    if (connection !== port) return;
    if (message.event === "connect") {
      remember(port, message.device, message.kind);
      emit("connect", message.device, { kind: message.kind });
      return;
    }
    if (message.event === "disconnect") {
      if (port.devices.delete(message.device.device)) emit("disconnect", message.device, { kind: message.kind });
      return;
    }
    if (message.event === "inputreport" && message.kind === "hid") {
      if (port.devices.get(message.device.device)?.kind === "hid") {
        emit("inputreport", message.device, { kind: "hid", reportId: message.reportId, data: message.data });
      }
      return;
    }
    const request = port.pending.get(message.id);
    if (!request) return;
    port.pending.delete(message.id);
    if (message.error) {
      request.resolve({ ok: false, error: message.error });
      return;
    }
    if (request.method === "requestDevice") remember(port, message.result);
    if (request.method === "getDevices") for (const record of message.result) remember(port, record);
    if (request.method === "hidRequestDevice" || request.method === "hidGetDevices") {
      for (const record of message.result) remember(port, record, "hid");
    }
    if (request.method === "forget" || request.method === "hidForget") {
      const record = port.devices.get(request.alias);
      if (port.devices.delete(request.alias)) emit("disconnect", record.device, { kind: record.kind });
    }
    request.resolve({ ok: true, result: message.result });
  }

  function connect() {
    const channel = browser.runtime.connect({ name: "fox-webusb-document-v1" });
    const port = { channel, next: 1, pending: new Map(), devices: new Map() };
    channel.onMessage.addListener((message) => receive(port, message));
    channel.onDisconnect.addListener(() => end(port, unavailable, false));
    connection = port;
    return port;
  }

  // The resolver belongs to a page Promise created through Firefox's native Xray,
  // not a callback passed to the privileged function by the page.
  function pagePromise(run) {
    return new window.Promise(exportFunction((resolve) => {
      run((record) => resolve(cloneInto(record, window)));
    }, window));
  }

  function request(method, alias, argsJSON) {
    if (typeof method !== "string" || typeof alias !== "string" || typeof argsJSON !== "string" ||
        !has(methods, method) || argsJSON.length > maxFrame) return pagePromise((resolve) => resolve(invalid));
    if (!activeDocument) return pagePromise((resolve) => resolve(cancelled));
    const chooser = method === "requestDevice" || method === "hidRequestDevice";
    if (chooser && (!navigator.userActivation.isActive || document.visibilityState !== "visible")) {
      return pagePromise((resolve) => resolve(denied));
    }
    const enumeration = chooser || method === "getDevices" || method === "hidGetDevices";
    if ((enumeration ? alias !== "" : alias.length === 0 || alias.length > 128) ||
        !withinFrame(argsJSON)) return pagePromise((resolve) => resolve(invalid));
    let args;
    try {
      args = JSON.parse(argsJSON);
    } catch {
      return pagePromise((resolve) => resolve(invalid));
    }
    if (!fields(args, methods[method], method === "requestDevice" ? { exclusionFilters: filters } : undefined)) {
      return pagePromise((resolve) => resolve(invalid));
    }
    return pagePromise((resolve) => {
      let port;
      try {
        port = connection ?? connect();
        if (port.next > Number.MAX_SAFE_INTEGER) {
          resolve(unavailable);
          end(port, unavailable, true);
          return;
        }
        if (port.pending.size >= maxPending) {
          resolve(resourceLimit);
          return;
        }
        const id = port.next++;
        port.pending.set(id, { method, alias, resolve });
        port.channel.postMessage(enumeration ? { id, method, args } : { id, method, device: alias, args });
      } catch {
        if (port) end(port, unavailable, true);
        resolve(unavailable);
      }
    });
  }

  exportFunction(request, window, { defineAs: "__foxWebUSBRequestV1", allowCrossOriginArguments: false });
  window.addEventListener("pagehide", (event) => {
    if (!event.isTrusted) return;
    activeDocument = false;
    if (connection) end(connection, cancelled, true);
  }, true);
  window.addEventListener("pageshow", (event) => {
    if (event.isTrusted && event.persisted) activeDocument = true;
  }, true);
})();
