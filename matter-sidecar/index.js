#!/usr/bin/env node
/**
 * router-matter sidecar
 * ---------------------
 * Bridges the router-matter daemon into the Matter ecosystem.  The Go daemon
 * owns all router logic (collectors, filters, actions, web UI) and exposes a
 * small token-protected HTTP API.  This process turns the configured endpoints
 * and buttons into Matter bridged devices and relays control back to the
 * daemon.  When the configuration of endpoints/buttons changes, the endpoint
 * tree is reconciled in place (aggregator.add / endpoint.delete) without
 * restarting the process.
 *
 * It is deliberately dumb: no configuration of its own, no state of its own.
 * Everything comes from GET /api/bridge/config and GET /api/bridge/state.
 *
 * The same Matter node also acts as a Matter controller (ServerNode.peers):
 * the local control API exposes discovery, commissioning, decommissioning and
 * the list of commissioned nodes so the Go daemon can proxy them.
 *
 * Environment:
 *   RM_API            daemon base URL           (default http://127.0.0.1:8787)
 *   RM_TOKEN          bridge API token          (required)
 *   RM_CONTROL_PORT   local status/control port (default 8790)
 *   RM_STORAGE        Matter storage directory  (default ./data/matter)
 *   RM_LOG_LEVEL      matter.js log level       (default warn)
 */

import { createServer } from "node:http";
import { resolve } from "node:path";

import {
  CommissioningServer,
  Duration,
  Endpoint,
  Environment,
  Logger,
  MutableEndpoint,
  ServerNode,
  SupportedBehaviors,
  VendorId,
  version as matterVersion,
} from "@matter/main";
import { BridgedDeviceBasicInformationServer } from "@matter/main/behaviors/bridged-device-basic-information";
import { ElectricalEnergyMeasurementServer } from "@matter/main/behaviors/electrical-energy-measurement";
import { ElectricalPowerMeasurementServer } from "@matter/main/behaviors/electrical-power-measurement";
import { PowerTopologyServer } from "@matter/main/behaviors/power-topology";
import { AggregatorEndpoint } from "@matter/main/endpoints/aggregator";
import { ContactSensorDevice } from "@matter/main/devices/contact-sensor";
import { FlowSensorDevice } from "@matter/main/devices/flow-sensor";
import { HumiditySensorDevice } from "@matter/main/devices/humidity-sensor";
import { LightSensorDevice } from "@matter/main/devices/light-sensor";
import { OnOffPlugInUnitDevice } from "@matter/main/devices/on-off-plug-in-unit";
import { PressureSensorDevice } from "@matter/main/devices/pressure-sensor";
import { TemperatureSensorDevice } from "@matter/main/devices/temperature-sensor";

const API = (process.env.RM_API || "http://127.0.0.1:8787").replace(/\/+$/, "");
const TOKEN = process.env.RM_TOKEN || "";
const CONTROL_PORT = Number(process.env.RM_CONTROL_PORT || 8790);
const STORAGE = resolve(process.env.RM_STORAGE || "./data/matter");
const POLL_MS = 1500;
const CONFIG_POLL_MS = 5000;
const BUTTON_RESET_MS = 800;
const MAX_CONTROL_BODY = 64 * 1024;

Logger.level = process.env.RM_LOG_LEVEL || "warn";
const log = (...args) => console.log("[sidecar]", ...args);

if (!TOKEN) {
  console.error("[sidecar] RM_TOKEN is not set");
  process.exit(2);
}

/** Endpoints currently exposed, keyed by daemon endpoint id. */
const exposed = new Map();
/** Buttons currently exposed, keyed by daemon button id. */
const buttons = new Map();
/** Configured endpoints that have no Matter representation, with the reason. */
const skipped = new Map();

let node;
let aggregator;
let applying = false;
let pollError = "";
let lastConfigJson = "";
let reportedSkipped = new Set();
let controllerBusy = false;
let shuttingDown = false;
let reconcileChain = Promise.resolve();

// --------------------------------------------------------------------------
// daemon API
// --------------------------------------------------------------------------

async function daemon(path, options = {}) {
  const response = await fetch(API + path, {
    ...options,
    headers: {
      authorization: `Bearer ${TOKEN}`,
      "content-type": "application/json",
      ...(options.headers || {}),
    },
    signal: AbortSignal.timeout(10_000),
  });
  const text = await response.text();
  let body;
  try {
    body = text ? JSON.parse(text) : {};
  } catch {
    body = { raw: text };
  }
  if (!response.ok) {
    throw new Error(`${path}: HTTP ${response.status} ${body.error || ""}`.trim());
  }
  return body;
}

async function fetchConfig(attempt = 1) {
  try {
    return await daemon("/api/bridge/config");
  } catch (error) {
    const delay = Math.min(30_000, 1000 * attempt);
    if (attempt === 1 || attempt % 10 === 0) {
      log(`daemon not ready (${error.message}), retrying`);
    }
    await sleep(delay);
    return fetchConfig(attempt + 1);
  }
}

const sleep = (ms) => new Promise((done) => setTimeout(done, ms));

// --------------------------------------------------------------------------
// value conversion
// --------------------------------------------------------------------------

function asNumber(ep, value) {
  let number = typeof value === "boolean" ? (value ? 1 : 0) : Number(value);
  if (!Number.isFinite(number)) return undefined;
  if (ep.scale) number *= ep.scale;
  return number;
}

function asBool(ep, value) {
  let state;
  if (typeof value === "boolean") state = value;
  else if (typeof value === "number") state = value !== 0;
  else if (typeof value === "string") {
    state = ["1", "true", "on", "up", "yes", "open", "connected"].includes(
      value.trim().toLowerCase(),
    );
  } else state = false;
  return ep.invert ? !state : state;
}

const clamp = (value, min, max) => Math.min(max, Math.max(min, Math.round(value)));

/**
 * The stock commissioning behavior prints a full ASCII QR code and a long URL
 * to the log.  The panel renders its own QR, so the sidecar only needs one
 * compact line.
 */
class QuietCommissioningServer extends CommissioningServer {
  initiateCommissioning() {
    const { manualPairingCode, qrPairingCode } = this.state.pairingCodes;
    log(`pairing ready: manual ${manualPairingCode}, qr ${qrPairingCode}`);
  }
}
const RootEndpoint = ServerNode.RootEndpoint.with(QuietCommissioningServer);

/* Custom ElectricalSensor endpoints (device type 1296).  Matter.js ships an
 * ElectricalMeter device, but it mandates both power and energy clusters; a
 * router sensor usually exposes only one measurement, so define minimal
 * device types with just the cluster that is needed. */
const ElectricalPowerSensorDevice = MutableEndpoint({
  name: "RouterElectricalPowerSensor",
  deviceType: 1296,
  deviceRevision: 1,
  requirements: {
    server: {
      mandatory: {
        PowerTopology: PowerTopologyServer,
        ElectricalPowerMeasurement: ElectricalPowerMeasurementServer,
      },
    },
  },
  behaviors: SupportedBehaviors(
    PowerTopologyServer.with("NodeTopology"),
    ElectricalPowerMeasurementServer.with("AlternatingCurrent"),
  ),
});

const ElectricalEnergySensorDevice = MutableEndpoint({
  name: "RouterElectricalEnergySensor",
  deviceType: 1296,
  deviceRevision: 1,
  requirements: {
    server: {
      mandatory: {
        PowerTopology: PowerTopologyServer,
        ElectricalEnergyMeasurement: ElectricalEnergyMeasurementServer,
      },
    },
  },
  behaviors: SupportedBehaviors(
    PowerTopologyServer.with("NodeTopology"),
    ElectricalEnergyMeasurementServer.with("ImportedEnergy", "CumulativeEnergy"),
  ),
});

// --------------------------------------------------------------------------
// measurement mapping for "number" sensors
// --------------------------------------------------------------------------

const MAX_ENERGY_MWH = 1e15; // keep within Number.MAX_SAFE_INTEGER
const ELECTRICAL_VALUE_LIMIT = 1e15;
const FREQUENCY_MAX_MHZ = 1_000_000; // Matter Frequency constraint (0..1000000 mHz)

const MEASUREMENT_TYPE = {
  voltage: 1,
  current: 2,
  power: 5,
  frequency: 11,
  energy: 14,
};

function normalizeUnit(unit) {
  return String(unit ?? "")
    .normalize("NFKC")
    .trim()
    .toLowerCase()
    .replace(/\^/g, "")
    .replace(/[\s_]+/g, "");
}

const UNIT_TABLE = new Map();

function addUnits(kind, scale, offset, ...aliases) {
  for (const alias of aliases) {
    UNIT_TABLE.set(normalizeUnit(alias), { kind, scale, offset });
  }
}

// Temperature: Matter raw value is °C * 100.
addUnits("temperature", 100, 0, "°C", "C", "celsius", "degC", "deg C", "degreeC", "degreesC");
addUnits("temperature", 500 / 9, -16000 / 9, "°F", "F", "fahrenheit", "degF", "deg F", "degreeF", "degreesF");
addUnits("temperature", 100, -27315, "K", "kelvin", "degK");
// Humidity: % * 100.
addUnits("humidity", 100, 0, "%", "%rh", "rh", "percent", "pct");
// Pressure: Matter raw value is 10 x kPa, i.e. exactly hPa.
addUnits("pressure", 1, 0, "hPa", "mbar", "millibar", "millibars");
addUnits("pressure", 10, 0, "kPa", "kilopascal", "kilopascals");
addUnits("pressure", 0.01, 0, "Pa", "pascal", "pascals");
addUnits("pressure", 1000, 0, "bar", "bars");
addUnits("pressure", 68.947572932, 0, "psi");
addUnits("pressure", 1.33322387415, 0, "mmHg", "mm Hg");
addUnits("pressure", 33.8638866667, 0, "inHg", "in Hg");
addUnits("pressure", 1013.25, 0, "atm");
addUnits("pressure", 1.33322368421, 0, "torr");
// Illuminance: raw value is a log scale (handled in convertToRaw).
addUnits("illuminance", 1, 0, "lux", "lx");
// Power: mW. mW/MW are resolved case-sensitively in resolveNumberUnit().
addUnits("power", 1000, 0, "W", "watt", "watts");
addUnits("power", 1e6, 0, "kW", "kilowatt", "kilowatts");
// Voltage: mV.
addUnits("voltage", 1000, 0, "V", "volt", "volts");
addUnits("voltage", 1, 0, "mV", "millivolt", "millivolts");
addUnits("voltage", 1e6, 0, "kV", "kilovolt", "kilovolts");
// Current: mA.
addUnits("current", 1000, 0, "A", "amp", "amps", "ampere", "amperes");
addUnits("current", 1, 0, "mA", "milliamp", "milliamps", "milliampere", "milliamperes");
addUnits("current", 1e6, 0, "kA", "kiloamp", "kiloamps", "kiloampere", "kiloamperes");
// Frequency: mHz.
addUnits("frequency", 1000, 0, "Hz", "hertz");
addUnits("frequency", 1e6, 0, "kHz", "kilohertz");
addUnits("frequency", 1e9, 0, "MHz", "megahertz");
// Energy: mWh. mWh/MWh are resolved case-sensitively in resolveNumberUnit().
addUnits("energy", 1000, 0, "Wh", "watthour", "watthours");
addUnits("energy", 1e6, 0, "kWh", "kilowatthour", "kilowatthours");
// Flow: Matter raw value is 10 x flow[m3/h].
addUnits("flow", 10, 0, "m3/h", "m³/h", "m^3/h");
addUnits("flow", 0.01, 0, "l/h", "lph");
addUnits("flow", 0.6, 0, "l/min", "lpm");
addUnits("flow", 36, 0, "l/s", "lps");
addUnits("flow", 36000, 0, "m3/s", "m³/s", "m^3/s");
addUnits("flow", 600, 0, "m3/min", "m³/min", "m^3/min");
addUnits("flow", 2.2712470704, 0, "gpm");
addUnits("flow", 0.03785411784, 0, "gph");

const SUPPORTED_UNITS_TEXT =
  "°C/°F/K, %, hPa/kPa/Pa/bar/psi/mmHg/inHg/atm/torr, lux/lx, " +
  "W/kW/mW/MW, V/mV/kV, A/mA/kA, Hz/kHz/MHz, Wh/kWh/mWh/MWh, " +
  "m3/h, l/h, l/min, l/s, m3/s, m3/min, gpm, gph";

function resolveNumberUnit(unit) {
  const raw = String(unit ?? "").trim();
  if (!raw) return undefined;
  const norm = normalizeUnit(raw);
  // mW/MW and mWh/MWh are case-sensitive; a leading uppercase M means
  // mega, anything else (including lowercase) is milli.
  if (norm === "mw") {
    return { kind: "power", scale: /^M/.test(raw) ? 1e9 : 1, offset: 0, unit: raw };
  }
  if (norm === "mwh") {
    return { kind: "energy", scale: /^M/.test(raw) ? 1e9 : 1, offset: 0, unit: raw };
  }
  const spec = UNIT_TABLE.get(norm);
  return spec ? { ...spec, unit: raw } : undefined;
}

function measurementFor(ep) {
  if (!ep || typeof ep !== "object") return undefined;
  switch (ep.type) {
    case "temperature":
      return { kind: "temperature", scale: 100, offset: 0 };
    case "humidity":
      return { kind: "humidity", scale: 100, offset: 0 };
    case "pressure":
      return { kind: "pressure", scale: 1, offset: 0 };
    case "illuminance":
      return { kind: "illuminance", scale: 1, offset: 0 };
    case "number":
      return resolveNumberUnit(ep.unit);
    default:
      return undefined;
  }
}

function convertToRaw(m, value) {
  if (value === null || value === undefined || value === "") return undefined;
  const num = Number(value);
  if (!Number.isFinite(num)) return undefined;
  if (m.kind === "illuminance") {
    return num <= 0.01 ? 0 : Math.round(10000 * Math.log10(num) + 1);
  }
  return Math.round(num * m.scale + m.offset);
}

// [minLow, minHigh] are bounds for MinMeasuredValue, maxHigh is the upper
// bound for MaxMeasuredValue; MaxMeasuredValue must also be >= min + 1.
const SENSOR_RANGE_LIMITS = {
  temperature: { minLow: -27315, minHigh: 32766, maxHigh: 32767, defaultMin: -4000, defaultMax: 12500 },
  humidity: { minLow: 0, minHigh: 9999, maxHigh: 10000, defaultMin: 0, defaultMax: 10000 },
  pressure: { minLow: -32768, minHigh: 32766, maxHigh: 32767, defaultMin: 0, defaultMax: 1100 },
  illuminance: { minLow: 1, minHigh: 65533, maxHigh: 65534, defaultMin: 1, defaultMax: 50001 },
  flow: { minLow: 0, minHigh: 65533, maxHigh: 65534, defaultMin: 0, defaultMax: 1000 },
};

const ELECTRICAL_DEFAULTS = {
  power: { min: -1e12, max: 1e12 },
  voltage: { min: 0, max: 1e9 },
  current: { min: -1e9, max: 1e9 },
  frequency: { min: 0, max: FREQUENCY_MAX_MHZ },
  energy: { min: 0, max: MAX_ENERGY_MWH },
};

function sensorRangeFor(ep, m) {
  const limits = SENSOR_RANGE_LIMITS[m.kind];
  const rawMin = convertToRaw(m, ep.min);
  const rawMax = convertToRaw(m, ep.max);
  const min = clamp(
    rawMin !== undefined ? rawMin : limits.defaultMin,
    limits.minLow,
    limits.minHigh,
  );
  const max = clamp(
    rawMax !== undefined ? rawMax : limits.defaultMax,
    min + 1,
    limits.maxHigh,
  );
  return { min, max };
}

function electricalRangeFor(ep, m) {
  const defaults = ELECTRICAL_DEFAULTS[m.kind];
  const rawMin = convertToRaw(m, ep.min);
  const rawMax = convertToRaw(m, ep.max);
  let min = clamp(
    rawMin !== undefined ? rawMin : defaults.min,
    -ELECTRICAL_VALUE_LIMIT,
    ELECTRICAL_VALUE_LIMIT - 1,
  );
  let max = clamp(
    rawMax !== undefined ? rawMax : defaults.max,
    min + 1,
    ELECTRICAL_VALUE_LIMIT,
  );
  if (m.kind === "frequency") {
    min = clamp(min, 0, FREQUENCY_MAX_MHZ - 1);
    max = clamp(max, min + 1, FREQUENCY_MAX_MHZ);
  } else if (m.kind === "energy") {
    min = clamp(min, 0, MAX_ENERGY_MWH - 1);
    max = clamp(max, min + 1, MAX_ENERGY_MWH);
  }
  return { min, max };
}

function accuracyEntry(measurementType, min, max) {
  return {
    measurementType,
    measured: true,
    minMeasuredValue: min,
    maxMeasuredValue: max,
    accuracyRanges: [{ rangeMin: min, rangeMax: max, percentMax: 10000 }],
  };
}

function measurementPatch(ep, m, value) {
  const raw = convertToRaw(m, value);
  if (raw === undefined) return undefined;

  switch (m.kind) {
    case "temperature": {
      const range = sensorRangeFor(ep, m);
      return { temperatureMeasurement: { measuredValue: clamp(raw, range.min, range.max) } };
    }
    case "humidity": {
      const range = sensorRangeFor(ep, m);
      return { relativeHumidityMeasurement: { measuredValue: clamp(raw, range.min, range.max) } };
    }
    case "pressure": {
      const range = sensorRangeFor(ep, m);
      return { pressureMeasurement: { measuredValue: clamp(raw, range.min, range.max) } };
    }
    case "illuminance": {
      const range = sensorRangeFor(ep, m);
      // 0 is a valid IlluminanceMeasurement value for "too dark to measure".
      const measured = raw <= 0 ? 0 : clamp(raw, range.min, range.max);
      return { illuminanceMeasurement: { measuredValue: measured } };
    }
    case "flow": {
      const range = sensorRangeFor(ep, m);
      return { flowMeasurement: { measuredValue: clamp(raw, range.min, range.max) } };
    }
    case "power": {
      const measured = clamp(raw, -ELECTRICAL_VALUE_LIMIT, ELECTRICAL_VALUE_LIMIT);
      return { electricalPowerMeasurement: { activePower: measured } };
    }
    case "voltage": {
      const measured = clamp(raw, -ELECTRICAL_VALUE_LIMIT, ELECTRICAL_VALUE_LIMIT);
      return { electricalPowerMeasurement: { voltage: measured } };
    }
    case "current": {
      const measured = clamp(raw, -ELECTRICAL_VALUE_LIMIT, ELECTRICAL_VALUE_LIMIT);
      return { electricalPowerMeasurement: { activeCurrent: measured } };
    }
    case "frequency": {
      return {
        electricalPowerMeasurement: {
          frequency: clamp(raw, 0, FREQUENCY_MAX_MHZ),
        },
      };
    }
    case "energy": {
      const measured = clamp(raw, 0, MAX_ENERGY_MWH);
      return {
        electricalEnergyMeasurement: {
          cumulativeEnergyImported: { energy: BigInt(measured) },
        },
      };
    }
    default:
      return undefined;
  }
}

/** Converts a daemon value into a Matter state patch for one endpoint. */
function patchFor(ep, value) {
  if (value === null || value === undefined) return undefined;

  switch (ep.type) {
    case "contact":
      return { booleanState: { stateValue: asBool(ep, value) } };
    case "switch":
    case "outlet":
      return { onOff: { onOff: asBool(ep, value) } };
    default:
      break;
  }

  const m = measurementFor(ep);
  if (!m) return undefined;
  const scaled = asNumber(ep, value);
  if (scaled === undefined) return undefined;
  return measurementPatch(ep, m, scaled);
}

// --------------------------------------------------------------------------
// endpoint construction
// --------------------------------------------------------------------------

function deviceForKind(kind) {
  switch (kind) {
    case "temperature":
      return TemperatureSensorDevice;
    case "humidity":
      return HumiditySensorDevice;
    case "pressure":
      return PressureSensorDevice;
    case "illuminance":
      return LightSensorDevice;
    case "flow":
      return FlowSensorDevice;
    case "power":
    case "voltage":
    case "current":
    case "frequency":
      return ElectricalPowerSensorDevice;
    case "energy":
      return ElectricalEnergySensorDevice;
    default:
      return undefined;
  }
}

function deviceFor(ep) {
  switch (ep.type) {
    case "contact":
      return ContactSensorDevice;
    case "switch":
    case "outlet":
      return OnOffPlugInUnitDevice;
    default:
      break;
  }
  const m = measurementFor(ep);
  return m ? deviceForKind(m.kind) : undefined;
}

function initialValues(ep) {
  const basic = {
    nodeLabel: ep.name || ep.id,
    productName: ep.name || ep.id,
    productLabel: ep.name || ep.id,
    serialNumber: `rm-${ep.id}`,
    uniqueId: `rm-endpoint-${ep.id}`,
    reachable: true,
  };

  switch (ep.type) {
    case "contact":
      return { bridgedDeviceBasicInformation: basic, booleanState: { stateValue: false } };
    case "switch":
    case "outlet":
      return { bridgedDeviceBasicInformation: basic, onOff: { onOff: false } };
    default:
      break;
  }

  const m = measurementFor(ep);
  if (!m) return undefined;
  const options = { bridgedDeviceBasicInformation: basic };

  switch (m.kind) {
    case "temperature": {
      const range = sensorRangeFor(ep, m);
      options.temperatureMeasurement = {
        minMeasuredValue: range.min,
        maxMeasuredValue: range.max,
      };
      break;
    }
    case "humidity": {
      const range = sensorRangeFor(ep, m);
      options.relativeHumidityMeasurement = {
        minMeasuredValue: range.min,
        maxMeasuredValue: range.max,
      };
      break;
    }
    case "pressure": {
      const range = sensorRangeFor(ep, m);
      options.pressureMeasurement = {
        minMeasuredValue: range.min,
        maxMeasuredValue: range.max,
      };
      break;
    }
    case "illuminance": {
      const range = sensorRangeFor(ep, m);
      options.illuminanceMeasurement = {
        minMeasuredValue: range.min,
        maxMeasuredValue: range.max,
      };
      break;
    }
    case "flow": {
      const range = sensorRangeFor(ep, m);
      options.flowMeasurement = {
        minMeasuredValue: range.min,
        maxMeasuredValue: range.max,
      };
      break;
    }
    case "power":
    case "voltage":
    case "current":
    case "frequency": {
      const range = electricalRangeFor(ep, m);
      options.electricalPowerMeasurement = {
        powerMode: 2, // PowerMode.Ac
        numberOfMeasurementTypes: 1,
        accuracy: [accuracyEntry(MEASUREMENT_TYPE[m.kind], range.min, range.max)],
        activePower: null,
        voltage: null,
        activeCurrent: null,
        frequency: null,
      };
      break;
    }
    case "energy": {
      const range = electricalRangeFor(ep, m);
      options.electricalEnergyMeasurement = {
        accuracy: accuracyEntry(MEASUREMENT_TYPE.energy, range.min, range.max),
        cumulativeEnergyImported: null,
      };
      break;
    }
    default:
      return undefined;
  }

  return options;
}

function usedNumbers() {
  const used = new Set();
  for (const entry of exposed.values()) used.add(entry.number);
  for (const entry of buttons.values()) used.add(entry.number);
  return used;
}

/** Allocates the lowest free endpoint number >= 2 (1 is the aggregator). */
function allocateNumber() {
  const used = usedNumbers();
  let number = 2;
  while (used.has(number)) number++;
  return number;
}

async function addEndpoint(ep, number) {
  const device = deviceFor(ep);
  if (!device) {
    log(`endpoint "${ep.id}": type "${ep.type}" has no Matter representation, skipped`);
    return;
  }

  const options = initialValues(ep);
  if (!options) return;
  options.id = `ep-${ep.id}`;
  options.number = number;

  const endpoint = new Endpoint(device.with(BridgedDeviceBasicInformationServer), options);
  await aggregator.add(endpoint);

  if (ep.type === "switch" || ep.type === "outlet") {
    endpoint.events.onOff.onOff$Changed.on((value) => {
      if (applying) return;
      sendCommand({ endpointId: ep.id, command: "set", value }).catch((error) =>
        log(`endpoint "${ep.id}": command failed: ${error.message}`),
      );
    });
  }

  exposed.set(ep.id, { endpoint, config: ep, last: undefined, reachable: true, number });
  log(`endpoint "${ep.id}" (${ep.type}) exposed as number ${number}`);
}

async function addButton(button, number) {
  const options = {
    id: `btn-${button.id}`,
    number,
    bridgedDeviceBasicInformation: {
      nodeLabel: button.name || button.id,
      productName: button.name || button.id,
      productLabel: button.name || button.id,
      serialNumber: `rm-btn-${button.id}`,
      uniqueId: `rm-button-${button.id}`,
      reachable: true,
    },
    onOff: { onOff: false },
  };

  const endpoint = new Endpoint(
    OnOffPlugInUnitDevice.with(BridgedDeviceBasicInformationServer),
    options,
  );
  await aggregator.add(endpoint);

  endpoint.events.onOff.onOff$Changed.on((value) => {
    if (!value || applying) return;
    sendCommand({ buttonId: button.id }).catch((error) =>
      log(`button "${button.id}": command failed: ${error.message}`),
    );
    // Momentary behaviour: release the switch shortly after the press so the
    // next press is another change event.
    setTimeout(() => {
      endpoint.set({ onOff: { onOff: false } }).catch(() => {});
    }, BUTTON_RESET_MS);
  });

  buttons.set(button.id, { endpoint, config: button, number });
  log(`button "${button.id}" exposed as number ${number}`);
}

async function removeExposed(kind, id) {
  const map = kind === "endpoint" ? exposed : buttons;
  const entry = map.get(id);
  if (!entry) return;
  // Endpoint.delete() destroys the endpoint and Matter.js detaches it from
  // the aggregator's Parts container automatically.  Never call
  // aggregator.delete()/aggregator.parts.delete() here: the former would
  // delete the aggregator itself (Endpoint.delete() ignores arguments and is
  // async, so a failure becomes an unhandled rejection) and the latter always
  // throws ImplementationError.
  try {
    await entry.endpoint.delete();
  } catch (error) {
    log(`${kind} "${id}": removal failed: ${error.message}`);
    return;
  }
  map.delete(id);
  log(`${kind} "${id}" removed`);
}

async function sendCommand(body) {
  const result = await daemon("/api/bridge/command", {
    method: "POST",
    body: JSON.stringify(body),
  });
  if (!result.ok) {
    log(`daemon rejected command: ${JSON.stringify(result)}`);
  }
  return result;
}

// --------------------------------------------------------------------------
// dynamic reconcile of endpoints/buttons with the daemon configuration
// --------------------------------------------------------------------------

function numberSkipReason(ep) {
  const unit = String(ep.unit ?? "").trim();
  if (!unit) {
    return `number sensor requires a unit; supported units: ${SUPPORTED_UNITS_TEXT}`;
  }
  return `unit "${unit}" cannot be mapped to a Matter measurement cluster; supported units: ${SUPPORTED_UNITS_TEXT}`;
}

function desiredEndpoints(config) {
  const list = [];
  const skippedNext = new Map();
  for (const ep of config.endpoints || []) {
    if (!ep || !ep.id) continue;
    if (ep.type === "number") {
      const m = resolveNumberUnit(ep.unit);
      if (!m) {
        skippedNext.set(ep.id, {
          id: ep.id,
          type: ep.type,
          reason: numberSkipReason(ep),
        });
        continue;
      }
    }
    if (!deviceFor(ep)) {
      skippedNext.set(ep.id, {
        id: ep.id,
        type: ep.type,
        reason: `type "${ep.type}" has no Matter representation`,
      });
      continue;
    }
    list.push(ep);
  }
  return { list, skipped: skippedNext };
}

function stable(value) {
  return JSON.stringify(value ?? null);
}

async function reconcile(config) {
  if (!aggregator) return;
  const { list, skipped: nextSkipped } = desiredEndpoints(config);
  skipped.clear();
  for (const [id, item] of nextSkipped) skipped.set(id, item);

  const wantButtons = (config.buttons || []).filter((b) => b && b.id && b.exposeToMatter);
  const wantEndpoints = new Map(list.map((ep) => [ep.id, ep]));
  const wantButtonMap = new Map(wantButtons.map((b) => [b.id, b]));

  // Remove endpoints/buttons that disappeared or whose definition changed.
  for (const [id, entry] of [...exposed]) {
    const next = wantEndpoints.get(id);
    if (!next || stable(next) !== stable(entry.config)) await removeExposed("endpoint", id);
  }
  for (const [id, entry] of [...buttons]) {
    const next = wantButtonMap.get(id);
    if (!next || stable(next) !== stable(entry.config)) await removeExposed("button", id);
  }

  // Add new endpoints/buttons.
  for (const ep of list) {
    if (exposed.has(ep.id)) continue;
    await addEndpoint(ep, allocateNumber());
  }
  for (const button of wantButtons) {
    if (buttons.has(button.id)) continue;
    await addButton(button, allocateNumber());
  }

  for (const item of skipped.values()) {
    if (!reportedSkipped.has(item.id)) {
      log(`endpoint "${item.id}": ${item.reason}, skipped (not published)`);
    }
  }
  reportedSkipped = new Set(skipped.keys());
}

/** Serializes reconcile runs so concurrent config polls cannot interleave. */
function scheduleReconcile(config) {
  reconcileChain = reconcileChain
    .then(() => reconcile(config))
    .catch((error) => log(`reconcile failed: ${error.message}`));
  return reconcileChain;
}

async function configLoop() {
  while (!shuttingDown) {
    await sleep(CONFIG_POLL_MS);
    if (shuttingDown) return;
    try {
      const config = await daemon("/api/bridge/config");
      const serialized = stable(config);
      if (serialized !== lastConfigJson) {
        lastConfigJson = serialized;
        await scheduleReconcile(config);
      }
    } catch (error) {
      log(`config poll failed: ${error.message}`);
    }
  }
}

// --------------------------------------------------------------------------
// state polling
// --------------------------------------------------------------------------

async function applyState() {
  const state = await daemon("/api/bridge/state");
  const values = state.endpoints || {};
  applying = true;
  try {
    for (const [id, entry] of [...exposed]) {
      if (exposed.get(id) !== entry) continue;
      const value = values[id] ? values[id].value : undefined;
      const patch = patchFor(entry.config, value);
      const present = patch !== undefined;

      if (present && !sameValue(entry.last, value)) {
        entry.last = value;
        try {
          await entry.endpoint.set(patch);
        } catch (error) {
          log(`endpoint "${id}": cannot apply state: ${error.message}`);
        }
      }

      if (present !== entry.reachable) {
        entry.reachable = present;
        await entry.endpoint
          .set({ bridgedDeviceBasicInformation: { reachable: present } })
          .catch(() => {});
      }
    }
  } finally {
    applying = false;
  }
}

function sameValue(a, b) {
  if (a === b) return true;
  if (typeof a === "boolean" || typeof b === "boolean") return Boolean(a) === Boolean(b);
  const na = Number(a);
  const nb = Number(b);
  if (Number.isFinite(na) && Number.isFinite(nb)) return Math.abs(na - nb) < 1e-9;
  return JSON.stringify(a) === JSON.stringify(b);
}

async function pollLoop() {
  while (!shuttingDown) {
    try {
      await applyState();
      pollError = "";
    } catch (error) {
      pollError = error.message;
      if (!shuttingDown) log(`poll failed: ${error.message}`);
    }
    await sleep(POLL_MS);
  }
}

// --------------------------------------------------------------------------
// status and controller helpers
// --------------------------------------------------------------------------

function constructionStatus(endpoint) {
  try {
    return endpoint.construction?.status || "unknown";
  } catch {
    return "unknown";
  }
}

function behaviorsOf(endpoint) {
  try {
    return Object.keys(endpoint.state || {});
  } catch {
    return [];
  }
}

function nodeSummary(peer) {
  const out = { id: String(peer.id) };
  try {
    if (peer.peerAddress !== undefined && peer.peerAddress !== null) {
      out.peerAddress = String(peer.peerAddress);
    }
    out.online = Boolean(peer.lifecycle?.isOnline);
    out.commissioned = Boolean(peer.lifecycle?.isCommissioned);
    const basic =
      (typeof peer.maybeStateOf === "function" ? peer.maybeStateOf("basicInformation") : undefined) ||
      peer.state?.basicInformation;
    if (basic?.nodeLabel) out.name = basic.nodeLabel;
    if (basic?.vendorId !== undefined) out.vendorId = basic.vendorId;
    if (basic?.productId !== undefined) out.productId = basic.productId;
  } catch {
    /* node not initialized yet: id-only summary */
  }
  return out;
}

function peersList() {
  try {
    return node?.peers?.commissioned || [];
  } catch {
    return [];
  }
}

function statusBody() {
  let commissioning;
  try {
    commissioning = node?.state?.commissioning;
  } catch {
    commissioning = undefined;
  }
  let codes;
  try {
    codes = commissioning?.pairingCodes;
  } catch {
    codes = undefined;
  }
  let controllerNodes = [];
  try {
    controllerNodes = peersList().map(nodeSummary);
  } catch {
    controllerNodes = [];
  }
  return {
    state: node ? "running" : "starting",
    commissioned: Boolean(commissioning?.commissioned),
    pairingCodes: codes
      ? { manualPairingCode: codes.manualPairingCode, qrPairingCode: codes.qrPairingCode }
      : undefined,
    endpoints: exposed.size,
    buttons: buttons.size,
    endpointDetails: [...exposed].map(([id, entry]) => ({
      id,
      type: entry.config.type,
      number: entry.number,
      reachable: entry.reachable,
      initialized: constructionStatus(entry.endpoint) === "active",
      behaviors: behaviorsOf(entry.endpoint),
    })),
    buttonDetails: [...buttons].map(([id, entry]) => ({
      id,
      name: entry.config.name || id,
      number: entry.number,
      initialized: constructionStatus(entry.endpoint) === "active",
    })),
    skipped: [...skipped.values()],
    controller: {
      nodes: controllerNodes.length,
      commissioned: controllerNodes,
    },
    matterVersion,
    updatedAt: Date.now(),
  };
}

function liveStatus() {
  const base = statusBody();
  if (pollError) return { ...base, state: "degraded", error: pollError };
  return base;
}

function readBody(request) {
  return new Promise((resolveBody, reject) => {
    let size = 0;
    const chunks = [];
    request.on("data", (chunk) => {
      size += chunk.length;
      if (size > MAX_CONTROL_BODY) {
        reject(new Error("request body is too large"));
        request.destroy();
        return;
      }
      chunks.push(chunk);
    });
    request.on("end", () => {
      const text = Buffer.concat(chunks).toString("utf8").trim();
      if (!text) {
        resolveBody({});
        return;
      }
      try {
        const body = JSON.parse(text);
        resolveBody(body && typeof body === "object" ? body : {});
      } catch {
        reject(new Error("invalid JSON body"));
      }
    });
    request.on("error", reject);
  });
}

function clampInt(value, fallback, min, max) {
  const n = Number(value);
  if (!Number.isFinite(n)) return fallback;
  return Math.min(max, Math.max(min, Math.round(n)));
}

function controllerOptions(body, defaultTimeoutMs) {
  const timeoutMs = clampInt(body.timeoutMs, defaultTimeoutMs, 1000, 300000);
  const options = { timeout: Duration(timeoutMs) };
  if (body.vendorId !== undefined) {
    const vendorId = Number(body.vendorId);
    if (!Number.isInteger(vendorId) || vendorId < 1 || vendorId > 0xffff)
      throw new Error("vendorId must be an integer 1..65535");
    options.vendorId = vendorId;
  }
  if (body.productId !== undefined) {
    const productId = Number(body.productId);
    if (!Number.isInteger(productId) || productId < 1 || productId > 0xffff)
      throw new Error("productId must be an integer 1..65535");
    options.productId = productId;
  }
  if (body.discriminator !== undefined) {
    const discriminator = Number(body.discriminator);
    if (!Number.isInteger(discriminator) || discriminator < 0 || discriminator > 4095)
      throw new Error("discriminator must be an integer 0..4095");
    options.discriminator = discriminator;
  }
  return { options, timeoutMs };
}

async function discoverNodes(body) {
  const { options, timeoutMs } = controllerOptions(body, 15000);
  const discovery = node.peers.discover(options);
  const found = await discovery;
  const nodes = Array.isArray(found) ? found.map(nodeSummary) : [];
  return { ok: true, timeoutMs, count: nodes.length, nodes };
}

async function commissionNode(body) {
  const { timeoutMs } = controllerOptions(body, 90000);
  const options = { timeout: Duration(timeoutMs) };
  if (body.pairingCode !== undefined && body.pairingCode !== null && String(body.pairingCode).trim() !== "") {
    options.pairingCode = String(body.pairingCode).trim();
  } else {
    const passcode = Number(body.passcode);
    if (!Number.isInteger(passcode) || passcode < 1 || passcode > 99999998) {
      throw new Error("passcode or pairingCode is required");
    }
    options.passcode = passcode;
    if (body.discriminator !== undefined && body.discriminator !== null) {
      const discriminator = Number(body.discriminator);
      if (!Number.isInteger(discriminator) || discriminator < 0 || discriminator > 4095)
        throw new Error("discriminator must be an integer 0..4095");
      options.discriminator = discriminator;
    }
    if (body.vendorId !== undefined) {
      const vendorId = Number(body.vendorId);
      if (!Number.isInteger(vendorId) || vendorId < 1 || vendorId > 0xffff)
        throw new Error("vendorId must be an integer 1..65535");
      options.vendorId = vendorId;
    }
    if (body.productId !== undefined) {
      const productId = Number(body.productId);
      if (!Number.isInteger(productId) || productId < 1 || productId > 0xffff)
        throw new Error("productId must be an integer 1..65535");
      options.productId = productId;
    }
  }
  const peer = await node.peers.commission(options);
  return { ok: true, timeoutMs, node: nodeSummary(peer) };
}

async function decommissionNode(body) {
  const rawId = body.id !== undefined ? body.id : body.nodeId;
  if (rawId === undefined || rawId === null || String(rawId).trim() === "") {
    throw new Error("id is required");
  }
  const peer = node.peers.get(typeof rawId === "number" ? rawId : String(rawId));
  if (!peer) throw new Error(`unknown node ${rawId}`);
  const force = Boolean(body.force);
  const summary = nodeSummary(peer);
  let decommissionError = "";
  try {
    await peer.decommission();
  } catch (error) {
    decommissionError = error.message || String(error);
    if (!force) {
      const wrapped = new Error(`decommission failed: ${decommissionError}`);
      wrapped.status = 502;
      wrapped.node = summary;
      throw wrapped;
    }
    log(`node ${rawId}: decommission failed (${decommissionError}), force removing`);
  }
  let removed = false;
  if (force) {
    try {
      node.peers.delete(peer);
    } catch {
      /* container already updated */
    }
    try {
      await peer.delete();
      removed = true;
    } catch (error) {
      log(`node ${rawId}: delete failed: ${error.message}`);
    }
  }
  return {
    ok: true,
    node: summary,
    decommissioned: !decommissionError,
    forced: force && Boolean(decommissionError),
    removed,
    ...(decommissionError ? { warning: decommissionError } : {}),
  };
}

async function controlServer() {
  const server = createServer(async (request, response) => {
    const send = (status, body) => {
      response.writeHead(status, { "content-type": "application/json; charset=utf-8" });
      response.end(JSON.stringify(body));
    };
    const url = new URL(request.url || "/", "http://127.0.0.1");
    const route = `${request.method} ${url.pathname}`;

    if (route === "GET /status") {
      send(200, liveStatus());
      return;
    }

    if (route === "POST /commission") {
      try {
        await node.act((agent) => agent.get(CommissioningServer).enterCommissionableMode());
        send(200, { ok: true, ...liveStatus() });
      } catch (error) {
        send(409, { ok: false, error: error.message });
      }
      return;
    }

    if (route === "GET /controller/nodes") {
      const nodes = peersList().map(nodeSummary);
      send(200, { ok: true, count: nodes.length, nodes });
      return;
    }

    const controllerAction =
      route === "POST /controller/discover"
        ? discoverNodes
        : route === "POST /controller/commission"
          ? commissionNode
          : route === "POST /controller/decommission"
            ? decommissionNode
            : null;

    if (controllerAction) {
      if (!node) {
        send(503, { ok: false, error: "matter node is not ready" });
        return;
      }
      if (controllerBusy) {
        send(409, { ok: false, error: "another controller operation is already in progress" });
        return;
      }
      controllerBusy = true;
      try {
        const body = await readBody(request);
        const result = await controllerAction(body);
        send(200, result);
      } catch (error) {
        send(error.status || 400, { ok: false, error: error.message, ...(error.node ? { node: error.node } : {}) });
      } finally {
        controllerBusy = false;
      }
      return;
    }

    send(404, { error: "not found" });
  });
  await new Promise((done, fail) => {
    server.once("error", fail);
    server.listen(CONTROL_PORT, "127.0.0.1", done);
  });
  return server;
}

// --------------------------------------------------------------------------
// main
// --------------------------------------------------------------------------

async function main() {
  log(`daemon ${API}, control port ${CONTROL_PORT}, storage ${STORAGE}`);
  const config = await fetchConfig();
  lastConfigJson = stable(config);

  Environment.default.vars.set("path.root", STORAGE);
  Environment.default.vars.set("storage.path", STORAGE);
  Environment.default.vars.set("storage.lock", true);

  node = await ServerNode.create(RootEndpoint, {
    id: "router-matter",
    network: { port: config.port || 5540 },
    commissioning: {
      passcode: config.passcode,
      discriminator: config.discriminator,
    },
    productDescription: {
      name: config.deviceName || "Router",
      deviceType: AggregatorEndpoint.deviceType,
    },
    basicInformation: {
      vendorName: config.vendorName || "RouterMatter",
      vendorId: VendorId(config.vendorId),
      nodeLabel: config.deviceName || "Router",
      productName: config.productName || "Router Bridge",
      productLabel: config.productName || "Router Bridge",
      productId: config.productId,
      serialNumber: "router-matter-bridge-0001",
      uniqueId: "router-matter-bridge",
    },
  });

  aggregator = new Endpoint(AggregatorEndpoint, { id: "aggregator", number: 1 });
  await node.add(aggregator);

  await reconcile(config);

  await node.start();

  const control = await controlServer();
  log(`ready: ${exposed.size} endpoints, ${buttons.size} buttons, ${skipped.size} skipped`);

  const status = liveStatus();
  if (status.pairingCodes) {
    log(`manual pairing code ${status.pairingCodes.manualPairingCode}`);
  }

  pollLoop();
  configLoop();

  const shutdown = async (signal) => {
    if (shuttingDown) return;
    shuttingDown = true;
    log(`${signal} received, shutting down`);
    control.close();
    try {
      await node.close();
    } catch (error) {
      log(`close failed: ${error.message}`);
    }
    process.exit(0);
  };
  process.on("SIGTERM", () => shutdown("SIGTERM"));
  process.on("SIGINT", () => shutdown("SIGINT"));
}

main().catch(async (error) => {
  console.error("[sidecar] fatal:", error);
  try {
    await node?.close();
  } catch {
    /* ignore */
  }
  process.exit(1);
});
