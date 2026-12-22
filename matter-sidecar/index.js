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
  ServerNode,
  VendorId,
  version as matterVersion,
} from "@matter/main";
import { BridgedDeviceBasicInformationServer } from "@matter/main/behaviors/bridged-device-basic-information";
import { AggregatorEndpoint } from "@matter/main/endpoints/aggregator";
import { ContactSensorDevice } from "@matter/main/devices/contact-sensor";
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

/** Converts a daemon value into a Matter state patch for one endpoint. */
function patchFor(ep, value) {
  if (value === null || value === undefined) return undefined;

  switch (ep.type) {
    case "temperature": {
      const celsius = asNumber(ep, value);
      if (celsius === undefined) return undefined;
      return {
        temperatureMeasurement: {
          measuredValue: clamp(celsius * 100, -27315, 32767),
        },
      };
    }
    case "humidity": {
      const percent = asNumber(ep, value);
      if (percent === undefined) return undefined;
      return {
        relativeHumidityMeasurement: {
          measuredValue: clamp(percent * 100, 0, 10000),
        },
      };
    }
    case "pressure": {
      // Matter: measuredValue = 10 x pressure[kPa]; 1 hPa = 0.1 kPa, so a
      // value already expressed in hPa can be used unchanged.
      const hpa = asNumber(ep, value);
      if (hpa === undefined) return undefined;
      return { pressureMeasurement: { measuredValue: clamp(hpa, 0, 32767) } };
    }
    case "illuminance": {
      const lux = asNumber(ep, value);
      if (lux === undefined) return undefined;
      const measured = lux <= 0.01 ? 0 : Math.round(10000 * Math.log10(lux) + 1);
      return { illuminanceMeasurement: { measuredValue: clamp(measured, 0, 65534) } };
    }
    case "contact":
      return { booleanState: { stateValue: asBool(ep, value) } };
    case "switch":
    case "outlet":
      return { onOff: { onOff: asBool(ep, value) } };
    default:
      return undefined;
  }
}

function rangeFor(ep, defaults) {
  return {
    min: ep.min !== undefined ? ep.min : defaults.min,
    max: ep.max !== undefined ? ep.max : defaults.max,
  };
}

// --------------------------------------------------------------------------
// endpoint construction
// --------------------------------------------------------------------------

const SENSOR_RANGES = {
  temperature: { min: -40, max: 125, factor: 100 },
  humidity: { min: 0, max: 100, factor: 100 },
  pressure: { min: 0, max: 1100, factor: 1 },
  illuminance: { min: 0, max: 100000, factor: 1 },
};

function deviceFor(type) {
  switch (type) {
    case "temperature":
      return TemperatureSensorDevice;
    case "humidity":
      return HumiditySensorDevice;
    case "pressure":
      return PressureSensorDevice;
    case "illuminance":
      return LightSensorDevice;
    case "contact":
      return ContactSensorDevice;
    case "switch":
    case "outlet":
      return OnOffPlugInUnitDevice;
    default:
      return undefined;
  }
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
    case "temperature": {
      const range = rangeFor(ep, SENSOR_RANGES.temperature);
      return {
        bridgedDeviceBasicInformation: basic,
        temperatureMeasurement: {
          minMeasuredValue: Math.round(range.min * 100),
          maxMeasuredValue: Math.round(range.max * 100),
        },
      };
    }
    case "humidity": {
      const range = rangeFor(ep, SENSOR_RANGES.humidity);
      return {
        bridgedDeviceBasicInformation: basic,
        relativeHumidityMeasurement: {
          minMeasuredValue: Math.round(range.min * 100),
          maxMeasuredValue: Math.round(range.max * 100),
        },
      };
    }
    case "pressure": {
      const range = rangeFor(ep, SENSOR_RANGES.pressure);
      return {
        bridgedDeviceBasicInformation: basic,
        pressureMeasurement: {
          minMeasuredValue: Math.round(range.min),
          maxMeasuredValue: Math.round(range.max),
        },
      };
    }
    case "illuminance": {
      const range = rangeFor(ep, SENSOR_RANGES.illuminance);
      return {
        bridgedDeviceBasicInformation: basic,
        illuminanceMeasurement: {
          minMeasuredValue: Math.round(range.min),
          maxMeasuredValue: Math.round(range.max),
        },
      };
    }
    case "contact":
      return { bridgedDeviceBasicInformation: basic, booleanState: { stateValue: false } };
    case "switch":
    case "outlet":
      return { bridgedDeviceBasicInformation: basic, onOff: { onOff: false } };
    default:
      return undefined;
  }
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
  const device = deviceFor(ep.type);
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

function desiredEndpoints(config) {
  const list = [];
  const skippedNext = new Map();
  for (const ep of config.endpoints || []) {
    if (!ep || !ep.id) continue;
    if (ep.type === "number") {
      skippedNext.set(ep.id, {
        id: ep.id,
        type: ep.type,
        reason: 'Matter has no generic numeric cluster for type "number"',
      });
      continue;
    }
    if (!deviceFor(ep.type)) {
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
