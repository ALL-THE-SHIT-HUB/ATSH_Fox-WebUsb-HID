(() => {
  "use strict";
  if ("usb" in navigator || !window.isSecureContext || window.origin === "null" || window.top !== window) return;

  const maxEndpointData = 64 * 1024;
  const maxControlData = 4088;
  const known = new Map();
  const enumerations = new Set();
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

  function uint(value, max, min = 0) {
    if (!Number.isInteger(value) || value < min || value > max) throw new TypeError("INVALID_PARAMS");
    return value;
  }

  function bytes(value, max, optional = false) {
    if (value === undefined && optional) return "";
    let buffer;
    let offset;
    let length;
    if (ArrayBuffer.isView(value)) {
      ({ buffer, byteOffset: offset, byteLength: length } = value);
      // Enforce BufferSource rather than AllowSharedBufferSource.
      arrayBufferSize.call(buffer);
    } else {
      buffer = value;
      offset = 0;
      length = arrayBufferSize.call(value);
    }
    if (length > max) throw new TypeError("INVALID_PARAMS");
    return new Uint8Array(buffer, offset, length).toBase64();
  }

  function transferStatus(value) {
    const status = String(value);
    if (!["ok", "stall", "babble"].includes(status)) throw new TypeError("Invalid USB transfer status");
    return status;
  }

  class USBInTransferResult {
    constructor(status, data = null) {
      this.status = transferStatus(status);
      if (data !== null && Object.prototype.toString.call(data) !== "[object DataView]") throw new TypeError("Expected a DataView");
      this.data = data;
      Object.freeze(this);
    }
  }

  class USBOutTransferResult {
    constructor(status, bytesWritten = 0) {
      this.status = transferStatus(status);
      this.bytesWritten = bytesWritten >>> 0;
      Object.freeze(this);
    }
  }

  const transferInResult = ({ status, data }) => new USBInTransferResult(status,
    data === null ? null : new DataView(Uint8Array.fromBase64(data).buffer));
  const transferOutResult = ({ status, bytesWritten }) => new USBOutTransferResult(status, bytesWritten);

  function assignVersion(fields, prefix, bcd) {
    fields[`${prefix}VersionMajor`] = (bcd >> 12) * 10 + ((bcd >> 8) & 15);
    fields[`${prefix}VersionMinor`] = (bcd >> 4) & 15;
    fields[`${prefix}VersionSubminor`] = bcd & 15;
  }

  function assignReadonly(object, fields) {
    for (const [key, value] of Object.entries(fields)) {
      Object.defineProperty(object, key, { enumerable: true, value });
    }
  }

  class USBEndpoint {
    constructor({ endpointNumber, direction, type, packetSize }) {
      Object.assign(this, { endpointNumber, direction, type, packetSize });
      Object.freeze(this);
    }
  }

  class USBAlternateInterface {
    constructor({ alternateSetting, interfaceClass, interfaceSubclass, interfaceProtocol, interfaceName, endpoints }) {
      Object.assign(this, {
        alternateSetting, interfaceClass, interfaceSubclass, interfaceProtocol, interfaceName,
        endpoints: Object.freeze(endpoints.map((endpoint) => new USBEndpoint(endpoint))),
      });
      Object.freeze(this);
    }
  }

  class USBInterface {
    #current;

    constructor({ interfaceNumber, alternates }, current) {
      this.interfaceNumber = interfaceNumber;
      this.alternates = Object.freeze(alternates.map((alternate) => new USBAlternateInterface(alternate)));
      this.#current = current;
      Object.freeze(this);
    }

    get alternate() {
      const setting = this.#current() ?? 0;
      return this.alternates.find((alternate) => alternate.alternateSetting === setting);
    }

    get claimed() { return this.#current() !== undefined; }
  }

  class USBConfiguration {
    constructor({ configurationValue, configurationName, interfaces }, current) {
      this.configurationValue = configurationValue;
      this.configurationName = configurationName;
      this.interfaces = Object.freeze(interfaces.map((entry) => new USBInterface(entry, () => current(configurationValue, entry.interfaceNumber))));
      Object.freeze(this);
    }
  }

  class USBDevice {
    #alias;
    #state;

    constructor(key, alias, descriptor, state) {
      if (key !== internal) throw new TypeError("Illegal constructor");
      this.#alias = alias;
      this.#state = state;
      const { vendorId, productId, bcdUSB, bcdDevice, deviceClass, deviceSubclass, deviceProtocol,
        manufacturerName, productName, serialNumber, configurations } = descriptor;
      const fields = { vendorId, productId, deviceClass, deviceSubclass, deviceProtocol, manufacturerName, productName, serialNumber };
      assignVersion(fields, "usb", bcdUSB);
      assignVersion(fields, "device", bcdDevice);
      fields.configurations = Object.freeze(configurations.map((configuration) => new USBConfiguration(configuration,
        (value, iface) => state.opened && state.configurationValue === value ? state.claimed.get(iface) : undefined)));
      assignReadonly(this, fields);
    }

    get opened() { return this.#state.opened; }
    get configuration() {
      const value = this.#state.configurationValue;
      return this.configurations.find((configuration) => configuration.configurationValue === value) ?? null;
    }

    async #perform(method, args = {}, finish) {
      if (this.#state.failure) throw makeError(this.#state.failure);
      const result = await invoke(method, this.#alias, args);
      if (this.#state.failure) throw makeError(this.#state.failure);
      return finish?.(result);
    }

    #configuration(value) {
      if (this.#state.configurationValue === value) return;
      this.#state.configurationValue = value;
      this.#state.claimed.clear();
    }

    open() {
      return this.#perform("open", {}, ({ configurationValue }) => {
        this.#configuration(configurationValue);
        this.#state.opened = true;
      });
    }

    close() {
      return this.#perform("close", {}, () => {
        this.#state.opened = false;
        this.#state.claimed.clear();
      });
    }

    async forget() {
      if (!this.#state.failure) await invoke("forget", this.#alias, {});
      removeDevice(this.#alias, revoked, this.#state);
      this.#state.failure = revoked;
    }

    async selectConfiguration(configurationValue) {
      uint(configurationValue, 255);
      return this.#perform("selectConfiguration", { configurationValue }, () => this.#configuration(configurationValue));
    }

    async claimInterface(interfaceNumber) {
      uint(interfaceNumber, 255);
      return this.#perform("claimInterface", { interfaceNumber }, () => {
        if (!this.#state.claimed.has(interfaceNumber)) this.#state.claimed.set(interfaceNumber, 0);
      });
    }

    async releaseInterface(interfaceNumber) {
      uint(interfaceNumber, 255);
      return this.#perform("releaseInterface", { interfaceNumber }, () => { this.#state.claimed.delete(interfaceNumber); });
    }

    async selectAlternateInterface(interfaceNumber, alternateSetting) {
      uint(interfaceNumber, 255);
      uint(alternateSetting, 255);
      return this.#perform("selectAlternateInterface", { interfaceNumber, alternateSetting }, () => {
        this.#state.claimed.set(interfaceNumber, alternateSetting);
      });
    }

    async controlTransferIn(setup, length) {
      return this.#perform("controlTransferIn", { setup, length: uint(length, maxControlData) }, transferInResult);
    }

    async controlTransferOut(setup, data) {
      return this.#perform("controlTransferOut", { setup, data: bytes(data, maxControlData, true) },
        transferOutResult);
    }

    async clearHalt(direction, endpointNumber) {
      return this.#perform("clearHalt", { direction, endpointNumber: uint(endpointNumber, 15, 1) });
    }

    async transferIn(endpointNumber, length) {
      return this.#perform("transferIn", { endpointNumber: uint(endpointNumber, 15, 1), length: uint(length, maxEndpointData) },
        transferInResult);
    }

    async transferOut(endpointNumber, data) {
      return this.#perform("transferOut", { endpointNumber: uint(endpointNumber, 15, 1), data: bytes(data, maxEndpointData) },
        transferOutResult);
    }

    reset() {
      return this.#perform("reset", {}, ({ configurationValue }) => this.#configuration(configurationValue));
    }

    async isochronousTransferIn() { throw new DOMException("UNSUPPORTED", "NotSupportedError"); }
    async isochronousTransferOut() { throw new DOMException("UNSUPPORTED", "NotSupportedError"); }
  }

  function rememberDevice(record) {
    const previous = known.get(record.device);
    if (previous) {
      if (!previous.state.opened) previous.state.configurationValue = record.configurationValue;
      return previous;
    }
    const state = { opened: false, configurationValue: record.configurationValue, claimed: new Map(), failure: null };
    const entry = { state, device: new USBDevice(internal, record.device, record.descriptor, state), announced: false };
    known.set(record.device, entry);
    return entry;
  }

  class USBConnectionEvent extends Event {
    constructor(type, init) {
      super(type, init);
      if (!(init?.device instanceof USBDevice)) throw new TypeError("Expected a USBDevice");
      Object.defineProperty(this, "device", { value: init.device, enumerable: true });
    }
  }

  function dispatchDevice(event, device) {
    usb.dispatchEvent(new USBConnectionEvent(event, { device }));
  }

  function removeDevice(alias, reason, expectedState) {
    const entry = known.get(alias);
    if (expectedState && entry?.state !== expectedState) return;
    for (const invalidated of enumerations) invalidated.add(alias);
    if (!entry) return;
    known.delete(alias);
    entry.state.failure = reason;
    entry.state.opened = false;
    entry.state.configurationValue = null;
    entry.state.claimed.clear();
    dispatchDevice("disconnect", entry.device);
  }

  async function enumerate(method, args, convert) {
    const invalidated = new Set();
    enumerations.add(invalidated);
    try {
      return convert(await invoke(method, "", args), invalidated);
    } finally {
      enumerations.delete(invalidated);
    }
  }

  class USB extends EventTarget {
    #handlers = { connect: null, disconnect: null };

    constructor(key) {
      super();
      if (key !== internal) throw new TypeError("Illegal constructor");
    }

    #setHandler(type, value) {
      const previous = this.#handlers[type];
      if (typeof value !== "function") {
        if (previous) this.removeEventListener(type, previous.listener);
        this.#handlers[type] = null;
      } else if (previous) {
        previous.callback = value;
      } else {
        const handler = { callback: value, listener: (event) => handler.callback.call(this, event) };
        this.#handlers[type] = handler;
        this.addEventListener(type, handler.listener);
      }
    }

    get onconnect() { return this.#handlers.connect?.callback ?? null; }
    set onconnect(value) { this.#setHandler("connect", value); }
    get ondisconnect() { return this.#handlers.disconnect?.callback ?? null; }
    set ondisconnect(value) { this.#setHandler("disconnect", value); }

    getDevices() {
      return enumerate("getDevices", {}, (records, invalidated) => records.flatMap((record) =>
        invalidated.has(record.device) ? [] : [rememberDevice(record).device]));
    }

    requestDevice(options) {
      return enumerate("requestDevice", options, (record, invalidated) => {
        if (invalidated.has(record.device)) throw makeError(removed);
        return rememberDevice(record).device;
      });
    }
  }

  const usb = new USB(internal);
  for (const type of [USB, USBDevice, USBConnectionEvent, USBInTransferResult, USBOutTransferResult]) {
    if (!(type.name in window)) Object.defineProperty(window, type.name, { configurable: true, writable: true, value: type });
  }
  // These events report state to this page only. The isolated bridge never
  // listens to them, and no event can authorize a device or change a port.
  window.addEventListener("fox-webusb-event-v1", ({ detail }) => {
    if (detail?.kind === "hid") return;
    const record = detail?.device;
    if (!record || typeof record.device !== "string") return;
    if (detail.event === "disconnect") {
      removeDevice(record.device, removed);
    } else if (detail.event === "connect" && record.descriptor) {
      const entry = rememberDevice(record);
      if (entry.announced) return;
      entry.announced = true;
      dispatchDevice("connect", entry.device);
    }
  });
  Object.defineProperty(Navigator.prototype, "usb", { configurable: true, enumerable: true, get: () => usb });
})();
