/**
 * Generic, channel-routed device relay receiver for the authenticated phone WS.
 * It deliberately never touches register_phone.tools or tool_call frames.
 */

import {
  DEVICE_RELAY_CALL_OPERATION,
  DEVICE_RELAY_CANCEL_OPERATION,
  DeviceRelayError,
  DeviceRelayInstallationTrust,
  isRecord,
  parseDeviceRelayOrigin,
  relayError,
  validRelayChannel
} from './DeviceRelayProtocol';
import type {
  DeviceRelayActiveIdentity,
  DeviceRelayOriginBinding
} from './DeviceRelayProtocol';

export interface DeviceRelayCall {
  channel: string;
  callId: string;
  deadlineMs: number;
  payload: Record<string, Object>;
  origin: DeviceRelayOriginBinding;
  control: RelayCallControl;
}

export interface RelayCallControl {
  cancelled: boolean;
  reason: string;
  onCancel: (() => void) | undefined;
}

export type DeviceRelayCallHandler = (call: DeviceRelayCall) => Promise<Record<string, Object>>;
export type DeviceRelaySend = (frame: Record<string, Object>) => boolean;

interface PendingCall {
  call: DeviceRelayCall;
  timer: number;
}

export interface RelayTimerHost {
  set: (callback: () => void, delayMs: number) => number;
  clear: (timer: number) => void;
}

interface ChannelEntry {
  handler: DeviceRelayCallHandler;
}

export interface DeviceRelayRejection {
  channel: string;
  callId: string;
  code: string;
}

const DEFAULT_DEADLINE_MS: number = 15000;
const MIN_DEADLINE_MS: number = 1000;
const MAX_DEADLINE_MS: number = 60000;
const MAX_CALL_ID_LENGTH: number = 128;

function callKey(channel: string, callId: string): string {
  return channel + '\u0000' + callId;
}

function numericDeadline(value: Object | undefined): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return DEFAULT_DEADLINE_MS;
  return Math.max(MIN_DEADLINE_MS, Math.min(MAX_DEADLINE_MS, Math.floor(value)));
}

function toRelayFailure(error: Object): DeviceRelayError {
  if (error instanceof DeviceRelayError) return error;
  if (isRecord(error as Record<string, Object>)) {
    const code = (error as Record<string, Object>)['code'];
    const message = (error as Record<string, Object>)['message'];
    if (typeof code === 'string' && code) {
      return relayError(code, typeof message === 'string' ? message : 'device relay call failed');
    }
  }
  return relayError('unavailable', 'device relay handler failed');
}

export class DeviceRelaySession {
  private readonly channels: Map<string, ChannelEntry> = new Map<string, ChannelEntry>();
  private readonly pending: Map<string, PendingCall> = new Map<string, PendingCall>();
  private readonly trust: DeviceRelayInstallationTrust;
  private readonly sendFrame: DeviceRelaySend;
  private readonly now: () => number;
  private readonly timers: RelayTimerHost;
  private identity: DeviceRelayActiveIdentity;
  private closed: boolean = false;
  readonly rejections: DeviceRelayRejection[] = [];

  constructor(
    identity: DeviceRelayActiveIdentity,
    sendFrame: DeviceRelaySend,
    trust?: DeviceRelayInstallationTrust,
    now?: () => number,
    timers?: RelayTimerHost
  ) {
    this.identity = identity;
    this.sendFrame = sendFrame;
    this.trust = trust || new DeviceRelayInstallationTrust();
    this.now = now || ((): number => Date.now());
    this.timers = timers || {
      set: (callback: () => void, delayMs: number): number => setTimeout(callback, delayMs),
      clear: (timer: number): void => clearTimeout(timer)
    };
  }

  registerChannel(channel: string, handler: DeviceRelayCallHandler): void {
    if (!validRelayChannel(channel)) throw new Error('invalid relay channel');
    this.channels.set(channel, { handler: handler });
  }

  registrationFrame(channel: string, deviceName: string = '', appVersion: string = ''): Record<string, Object> {
    if (!validRelayChannel(channel)) throw new Error('invalid relay channel');
    const frame: Record<string, Object> = {
      type: 'device_relay_register',
      channel: channel,
      protocol_version: 1,
      device_id: this.identity.deviceId,
      platform: 'harmony',
      origin_binding: { version: 1, required: true } as Object,
      meta: { read_only: true } as Object
    };
    if (deviceName) frame['device_name'] = deviceName;
    if (appVersion) frame['app_version'] = appVersion;
    return frame;
  }

  unregistrationFrame(channel: string): Record<string, Object> {
    return { type: 'device_relay_unregister', channel: channel };
  }

  register(channel: string, deviceName: string = '', appVersion: string = ''): boolean {
    return this.sendFrame(this.registrationFrame(channel, deviceName, appVersion));
  }

  unregister(channel: string): boolean {
    this.cancelChannel(channel, 'channel_unavailable');
    return this.sendFrame(this.unregistrationFrame(channel));
  }

  /** Updates the active route. A different account/manager/device invalidates every call. */
  setIdentity(identity: DeviceRelayActiveIdentity): void {
    const previous = this.identity;
    if (previous.accountKey !== identity.accountKey) this.trust.clearAccount(previous.accountKey);
    if (previous.accountKey !== identity.accountKey ||
      previous.managerId !== identity.managerId ||
      previous.deviceId !== identity.deviceId) {
      this.cancelAll('scope_changed');
    }
    this.identity = identity;
  }

  get activeIdentity(): DeviceRelayActiveIdentity {
    return this.identity;
  }

  get installationTrust(): DeviceRelayInstallationTrust {
    return this.trust;
  }

  revoke(channel: string, reason: string = 'revoked'): void {
    this.trust.revoke(this.identity, channel);
    this.cancelChannel(channel, reason);
  }

  reenroll(channel: string): void {
    this.trust.reenroll(this.identity, channel);
  }

  close(reason: string = 'disconnected'): void {
    this.closed = true;
    this.cancelAll(reason);
  }

  reopen(): void {
    this.closed = false;
  }

  /** Returns true when the frame belonged to the device relay transport. */
  handleText(text: string): boolean {
    let parsed: Object;
    try { parsed = JSON.parse(text) as Object; } catch (_) { return false; }
    if (!isRecord(parsed)) return false;
    return this.handleFrame(parsed);
  }

  handleFrame(frame: Record<string, Object>): boolean {
    const type = typeof frame['type'] === 'string' ? frame['type'] as string : '';
    if (type !== 'device_relay_call' && type !== 'device_relay_cancel') return false;
    if (this.closed) return true;
    const channel = typeof frame['channel'] === 'string' ? frame['channel'] as string : '';
    if (!validRelayChannel(channel)) return true;
    const callId = typeof frame['call_id'] === 'string' ? (frame['call_id'] as string).trim() : '';
    if (!callId || callId.length > MAX_CALL_ID_LENGTH) return true;

    if (type === 'device_relay_call') this.acceptCall(frame, channel, callId);
    else this.acceptCancel(frame, channel, callId);
    return true;
  }

  private acceptCall(frame: Record<string, Object>, channel: string, callId: string): void {
    let origin: DeviceRelayOriginBinding;
    try {
      origin = parseDeviceRelayOrigin(frame['origin_binding'], DEVICE_RELAY_CALL_OPERATION,
        channel, this.identity, this.now());
      this.trust.verify(origin, this.identity);
    } catch (error) {
      const failure = toRelayFailure(error as Object);
      this.reject(channel, callId, failure.code);
      this.sendError(channel, callId, failure.code, failure.message);
      return;
    }

    const entry = this.channels.get(channel);
    if (!entry) {
      this.sendError(channel, callId, 'channel_unavailable', 'relay channel is not registered on this device');
      return;
    }
    if (this.pending.has(callKey(channel, callId))) {
      this.sendError(channel, callId, 'busy', 'duplicate in-flight relay call');
      return;
    }
    const rawPayload = frame['payload'];
    let payload: Record<string, Object>;
    if (rawPayload === undefined || rawPayload === null) payload = {};
    else if (isRecord(rawPayload)) payload = rawPayload;
    else {
      this.sendError(channel, callId, 'invalid_params', 'payload must be a JSON object');
      return;
    }

    const control: RelayCallControl = { cancelled: false, reason: '', onCancel: undefined };
    const call: DeviceRelayCall = {
      channel: channel,
      callId: callId,
      deadlineMs: numericDeadline(frame['deadline_ms']),
      payload: payload,
      origin: origin,
      control: control
    };
    const pending: PendingCall = { call: call, timer: -1 };
    this.pending.set(callKey(channel, callId), pending);
    // The hub normally sends an unbound timeout cancel. This local guard also releases the
    // per-device concurrency slot if that frame is lost or the socket is already half-closed.
    pending.timer = this.timers.set((): void => this.expirePending(pending), call.deadlineMs);
    void this.run(pending, entry.handler);
  }

  private async run(pending: PendingCall, handler: DeviceRelayCallHandler): Promise<void> {
    const call = pending.call;
    try {
      const result = await handler(call);
      if (!this.isCurrent(pending)) return;
      this.finishPending(pending);
      if (!isRecord(result)) {
        this.sendError(call.channel, call.callId, 'unavailable', 'relay handler returned an invalid result');
        return;
      }
      this.sendFrame(this.resultFrame(call.channel, call.callId, true, result));
    } catch (error) {
      if (!this.isCurrent(pending)) return;
      this.finishPending(pending);
      const failure = toRelayFailure(error as Object);
      this.sendError(call.channel, call.callId, failure.code, failure.message);
    }
  }

  private acceptCancel(frame: Record<string, Object>, channel: string, callId: string): void {
    const key = callKey(channel, callId);
    const pending = this.pending.get(key);
    const rawOrigin = frame['origin_binding'];
    const reason = typeof frame['reason'] === 'string' ? (frame['reason'] as string).trim() : '';

    // hubDeviceRelayCall sends its own timeout/caller-cancel frame without an origin binding
    // (server/internal/hub/device_relay.go). It is accepted only for an existing in-flight call
    // and only with the two reasons the hub emits. Explicit extension cancels still require and
    // verify the normal origin below; a malformed present binding never falls back to this path.
    if (rawOrigin === undefined || rawOrigin === null) {
      if (!pending) return;
      if (reason !== 'timeout' && reason !== 'caller_cancelled') {
        this.reject(channel, callId, 'origin_binding_required');
        return;
      }
      this.pending.delete(key);
      this.cancelPending(pending, reason === 'timeout' ? 'timeout' : 'cancelled');
      return;
    }

    let origin: DeviceRelayOriginBinding;
    try {
      origin = parseDeviceRelayOrigin(rawOrigin, DEVICE_RELAY_CANCEL_OPERATION,
        channel, this.identity, this.now());
      this.trust.verify(origin, this.identity);
    } catch (error) {
      const failure = toRelayFailure(error as Object);
      this.reject(channel, callId, failure.code);
      return;
    }
    if (!pending) return;
    if (pending.call.origin.installation_id !== origin.installation_id ||
      pending.call.origin.installation_generation !== origin.installation_generation) {
      this.reject(channel, callId, 'origin_binding_invalid');
      return;
    }
    this.pending.delete(key);
    this.cancelPending(pending, reason === 'timeout' ? 'timeout' : 'cancelled');
  }

  private isCurrent(pending: PendingCall): boolean {
    const current = this.pending.get(callKey(pending.call.channel, pending.call.callId));
    return current === pending;
  }

  private finishPending(pending: PendingCall): void {
    this.pending.delete(callKey(pending.call.channel, pending.call.callId));
    this.clearTimer(pending);
  }

  private expirePending(pending: PendingCall): void {
    if (!this.isCurrent(pending)) return;
    this.pending.delete(callKey(pending.call.channel, pending.call.callId));
    this.cancelPending(pending, 'timeout');
  }

  private clearTimer(pending: PendingCall): void {
    if (pending.timer < 0) return;
    this.timers.clear(pending.timer);
    pending.timer = -1;
  }

  private cancelPending(pending: PendingCall, reason: string): void {
    this.clearTimer(pending);
    pending.call.control.cancelled = true;
    pending.call.control.reason = reason;
    const callback = pending.call.control.onCancel;
    if (callback) {
      try { callback(); } catch (_) { }
    }
  }

  private cancelChannel(channel: string, reason: string): void {
    for (const key of Array.from(this.pending.keys())) {
      const pending = this.pending.get(key);
      if (!pending || pending.call.channel !== channel) continue;
      this.pending.delete(key);
      this.cancelPending(pending, reason);
    }
  }

  cancelAll(reason: string): void {
    for (const key of Array.from(this.pending.keys())) {
      const pending = this.pending.get(key);
      if (!pending) continue;
      this.pending.delete(key);
      this.cancelPending(pending, reason);
    }
  }

  get inFlightCount(): number {
    return this.pending.size;
  }

  private reject(channel: string, callId: string, code: string): void {
    this.rejections.push({ channel: channel, callId: callId, code: code });
    if (this.rejections.length > 128) this.rejections.shift();
  }

  private sendError(channel: string, callId: string, code: string, message: string): void {
    this.sendFrame(this.errorFrame(channel, callId, code, message));
  }

  private errorFrame(
    channel: string,
    callId: string,
    code: string,
    message: string
  ): Record<string, Object> {
    return this.resultFrame(channel, callId, false, undefined, { code: code, message: message });
  }

  private resultFrame(
    channel: string,
    callId: string,
    ok: boolean,
    result?: Record<string, Object>,
    error?: Record<string, string>
  ): Record<string, Object> {
    const frame: Record<string, Object> = {
      type: 'device_relay_result',
      channel: channel,
      call_id: callId,
      ok: ok
    };
    if (result) frame['result'] = result;
    if (error) frame['error'] = error as Object;
    return frame;
  }
}
