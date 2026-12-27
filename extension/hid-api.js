(() => {
  "use strict";
  if ("hid" in navigator || !window.isSecureContext || window.origin === "null" || window.top !== window) return;

  const maxData = 4096;
  const devices = new Map();
  const internal = Symbol();
  const arrayBufferSize = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, "byteLength").get;
  const unavailable = { name: "NetworkError", code: "HOST_UNAVAILABLE" };
  const removed = { name: "NotFoundError", code: "NOT_FOUND" };
  const revoked = { name: "SecurityError", code: "ACCESS_DENIED" };

  function makeError({ name, code }) {
    return name === "TypeError" ? new TypeError(code) : new DOMException(code, name);
  }

  async function invoke(method, alias, args) {
    const request = window.__foxWebUSBRequestV1;
    if (typeof request !== "function") throw makeError(unavailable);
    const response = await request(method, alias, JSON.stringify(args));
    if (!response.ok) throw makeError(response.error);
    return response.result;
  }

  function integer(value, max) {
    if (!Number.isInteger(value) || value < 0 || value > max) throw new TypeError("INVALID_PARAMS");
    return value;
  }

  function copyBytes(value) {
    let buffer, offset, length;
    if (ArrayBuffer.isView(value)) {
      ({ buffer, byteOffset: offset, byteLength: length } = value);
      arrayBufferSize.call(buffer);
    } else {
      buffer = value;
      offset = 0;
      length = arrayBufferSize.call(value);
    }
    if (length > maxData) throw new TypeError("INVALID_PARAMS");
    return new Uint8Array(buffer, offset, length).toBase64();
  }

  function freezeTree(value) {
    if (Array.isArray(value)) return Object.freeze(value.map(freezeTree));
    if (value && typeof value === "object") {
      return Object.freeze(Object.fromEntries(Object.entries(value).map(([key, entry]) => [key, freezeTree(entry)])));
    }
    return value;
  }

  function collection(value) {
    return Object.freeze({
      usagePage: value.usagePage,
      usage: value.usage,
      type: value.type,
      children: Object.freeze((value.children ?? []).map(collection)),
      inputReports: freezeTree(value.inputReports ?? []),
      outputReports: freezeTree(value.outputReports ?? []),
      featureReports: freezeTree(value.featureReports ?? []),
    });
  }

  function validateFilters(options) {
    if (options === null || typeof options !== "object" || Array.isArray(options)) throw new TypeError("INVALID_PARAMS");
    if (Object.keys(options).some((key) => key !== "filters" && key !== "exclusionFilters")) throw new TypeError("INVALID_PARAMS");
    const normalize = (list, allowEmpty) => {
      if (!Array.isArray(list) || list.length > 512 || (!allowEmpty && !list.length)) throw new TypeError("INVALID_PARAMS");
      return Array.from(list, filter => {
        if (filter === null || typeof filter !== "object" || Array.isArray(filter)) throw new TypeError("INVALID_PARAMS");
        const normalized = {};
        for (const key of ["vendorId", "productId", "usagePage", "usage"]) {
          // In a WebIDL dictionary undefined is equivalent to an omitted member.
          const value = filter[key];
          if (value !== undefined) normalized[key] = integer(value, 0xffff);
        }
        if (!Object.keys(normalized).length || (Object.hasOwn(normalized, "productId") && !Object.hasOwn(normalized, "vendorId")) ||
            (Object.hasOwn(normalized, "usage") && !Object.hasOwn(normalized, "usagePage"))) throw new TypeError("INVALID_PARAMS");
        return normalized;
      });
    };
    if (!Object.hasOwn(options, "filters")) throw new TypeError("INVALID_PARAMS");
    return { filters: normalize(options.filters, true),
      exclusionFilters: Object.hasOwn(options, "exclusionFilters") ? normalize(options.exclusionFilters, false) : [] };
  }

  function remember(record) {
    if (!record || typeof record.device !== "string" || !record.descriptor) throw makeError({ name: "NetworkError", code: "IO" });
    let entry = devices.get(record.device);
    if (!entry) {
      const state = { opened: false, failure: null };
      entry = { device: new HIDDevice(internal, record.device, record.descriptor, state), state };
      devices.set(record.device, entry);
    }
    return entry.device;
  }

  function remove(alias, error = removed) {
    const entry = devices.get(alias);
    if (!entry) return;
    devices.delete(alias);
    entry.state.opened = false;
    entry.state.failure = error;
    hid.dispatchEvent(new HIDConnectionEvent("disconnect", { device: entry.device }));
  }

  class HIDDevice extends EventTarget {
    #alias;
    #state;
    #inputHandler = null;
    constructor(key, alias, descriptor, state) {
      super();
      if (key !== internal) throw new TypeError("Illegal constructor");
      this.#alias = alias;
      this.#state = state;
      this.vendorId = descriptor.vendorId;
      this.productId = descriptor.productId;
      this.productName = descriptor.productName ?? "";
      this.collections = Object.freeze((descriptor.collections ?? []).map(collection));
    }
    get opened() { return this.#state.opened; }
    get oninputreport() { return this.#inputHandler?.callback ?? null; }
    set oninputreport(value) {
      if (typeof value !== "function") {
        if (this.#inputHandler) this.removeEventListener("inputreport", this.#inputHandler.listener);
        this.#inputHandler = null;
      } else if (this.#inputHandler) this.#inputHandler.callback = value;
      else {
        const handler = { callback: value, listener: (event) => handler.callback.call(this, event) };
        this.#inputHandler = handler;
        this.addEventListener("inputreport", handler.listener);
      }
    }
    async #perform(method, args = {}) {
      if (this.#state.failure) throw makeError(this.#state.failure);
      const result = await invoke(method, this.#alias, args);
      if (this.#state.failure) throw makeError(this.#state.failure);
      return result;
    }
    async open() {
      if (this.opened) throw new DOMException("STATE", "InvalidStateError");
      await this.#perform("hidOpen");
      this.#state.opened = true;
    }
    async close() {
      if (!this.opened) throw new DOMException("STATE", "InvalidStateError");
      await this.#perform("hidClose");
      this.#state.opened = false;
    }
    async forget() {
      if (!this.#state.failure) await invoke("hidForget", this.#alias, {});
      remove(this.#alias, revoked);
      this.#state.opened = false;
      this.#state.failure = revoked;
    }
    #reportReady(reportId, data) {
      if (!this.opened) throw new DOMException("STATE", "InvalidStateError");
      integer(reportId, 255);
      const reports = this.collections.flatMap((entry) => [...entry.inputReports, ...entry.outputReports, ...entry.featureReports]);
      const usesIds = reports.some((report) => report.reportId !== 0);
      if ((usesIds && reportId === 0) || (!usesIds && reportId !== 0)) throw new TypeError("INVALID_PARAMS");
      return data === undefined ? undefined : copyBytes(data);
    }
    async sendReport(reportId, data) {
      const encoded = this.#reportReady(reportId, data);
      await this.#perform("hidSendReport", { reportId, data: encoded });
    }
    async sendFeatureReport(reportId, data) {
      const encoded = this.#reportReady(reportId, data);
      await this.#perform("hidSendFeatureReport", { reportId, data: encoded });
    }
    async receiveFeatureReport(reportId) {
      this.#reportReady(reportId);
      const encoded = await this.#perform("hidReceiveFeatureReport", { reportId });
      if (typeof encoded !== "string") throw makeError({ name: "NetworkError", code: "IO" });
      const bytes = Uint8Array.fromBase64(encoded);
      if (bytes.byteLength > maxData + (reportId !== 0 ? 1 : 0)) throw makeError({ name: "NetworkError", code: "RESOURCE_LIMIT" });
      return new DataView(bytes.buffer);
    }
  }

  class HIDConnectionEvent extends Event {
    constructor(type, init) {
      super(type, init);
      if (!(init?.device instanceof HIDDevice)) throw new TypeError("Expected a HIDDevice");
      Object.defineProperty(this, "device", { value: init.device, enumerable: true });
    }
  }

  class HIDInputReportEvent extends Event {
    constructor(type, init) {
      super(type, init);
      if (!(init?.device instanceof HIDDevice) || !init.data || Object.prototype.toString.call(init.data) !== "[object DataView]") throw new TypeError("Invalid HIDInputReportEventInit");
      Object.defineProperties(this, {
        device: { value: init.device, enumerable: true },
        reportId: { value: integer(init.reportId, 255), enumerable: true },
        data: { value: init.data, enumerable: true },
      });
    }
  }

  class HID extends EventTarget {
    #handlers = { connect: null, disconnect: null };
    constructor(key) { super(); if (key !== internal) throw new TypeError("Illegal constructor"); }
    #handler(type, value) {
      const previous = this.#handlers[type];
      if (typeof value !== "function") {
        if (previous) this.removeEventListener(type, previous.listener);
        this.#handlers[type] = null;
      } else if (previous) previous.callback = value;
      else {
        const handler = { callback: value, listener: (event) => handler.callback.call(this, event) };
        this.#handlers[type] = handler;
        this.addEventListener(type, handler.listener);
      }
    }
    get onconnect() { return this.#handlers.connect?.callback ?? null; }
    set onconnect(value) { this.#handler("connect", value); }
    get ondisconnect() { return this.#handlers.disconnect?.callback ?? null; }
    set ondisconnect(value) { this.#handler("disconnect", value); }
    async getDevices() {
      const records = await invoke("hidGetDevices", "", {});
      if (!Array.isArray(records)) throw makeError({ name: "NetworkError", code: "IO" });
      return records.map(remember);
    }
    async requestDevice(options) {
      const args = validateFilters(options);
      if (!navigator.userActivation?.isActive || document.visibilityState !== "visible") throw new DOMException("ACCESS_DENIED", "SecurityError");
      const records = await invoke("hidRequestDevice", "", args);
      if (!Array.isArray(records)) throw makeError({ name: "NetworkError", code: "IO" });
      return records.map(remember);
    }
  }

  const hid = new HID(internal);
  for (const type of [HID, HIDDevice, HIDConnectionEvent, HIDInputReportEvent]) {
    if (!(type.name in window)) Object.defineProperty(window, type.name, { configurable: true, writable: true, value: type });
  }
  window.addEventListener("fox-webusb-event-v1", ({ detail }) => {
    if (detail?.kind !== "hid" || !detail.device || typeof detail.device.device !== "string") return;
    if (detail.event === "disconnect") {
      remove(detail.device.device);
    } else if (detail.event === "connect" && detail.device.descriptor) {
      const existing = devices.has(detail.device.device);
      const device = remember(detail.device);
      if (!existing) hid.dispatchEvent(new HIDConnectionEvent("connect", { device }));
    } else if (detail.event === "inputreport") {
      const device = devices.get(detail.device.device)?.device;
      if (!device || !device.opened || !Number.isInteger(detail.reportId) || detail.reportId < 0 || detail.reportId > 255 || typeof detail.data !== "string") return;
      try {
        const bytes = Uint8Array.fromBase64(detail.data);
        if (bytes.byteLength > maxData) return;
        device.dispatchEvent(new HIDInputReportEvent("inputreport", { device, reportId: detail.reportId, data: new DataView(bytes.buffer) }));
      } catch { /* Ignore malformed page-visible event data. */ }
    }
  });
  Object.defineProperty(Navigator.prototype, "hid", { configurable: true, enumerable: true, get: () => hid });
})();
