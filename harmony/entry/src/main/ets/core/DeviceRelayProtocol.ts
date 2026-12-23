/**
 * Pure, OS-independent contract for the protected `health-read` device relay channel.
 *
 * The hub verifies the manager proof before forwarding an origin binding. The phone still
 * checks every field against the active connection and pins the anonymous installation
 * pseudonym and install generation on first successful use. Nothing in the opaque health
 * payload is ever treated as an identity claim.
 */

export const DEVICE_RELAY_ORIGIN_VERSION: number = 1;
export const DEVICE_RELAY_HEALTH_CHANNEL: string = 'health-read';
export const DEVICE_RELAY_PROTOCOL_VERSION: number = 1;
export const DEVICE_RELAY_SCOPE_PREFIX: string = 'device.relay:';
export const DEVICE_RELAY_CALL_OPERATION: string = 'device.relay.call';
export const DEVICE_RELAY_CANCEL_OPERATION: string = 'device.relay.cancel';
export const HEALTH_RELAY_MAX_LIMIT: number = 100;
export const HEALTH_RELAY_DEFAULT_LIMIT: number = 20;
export const HEALTH_RELAY_MAX_WINDOW_MS: number = 366 * 24 * 60 * 60 * 1000;
export const HEALTH_RELAY_DEFAULT_WINDOW_MS: number = 30 * 24 * 60 * 60 * 1000;
export const HEALTH_RELAY_MAX_CURSOR_LENGTH: number = 1024;

export type DeviceRelayErrorCode =
  'origin_binding_required' |
  'origin_binding_invalid' |
  'origin_binding_expired' |
  'permission_denied' |
  'permission_required' |
  'unavailable' |
  'write_denied' |
  'invalid_query' |
  'unsupported' |
  'cursor_expired' |
  'cancelled' |
  'invalid_params' |
  'channel_unavailable' |
  'busy';

export class DeviceRelayError extends Error {
  readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    this.name = 'DeviceRelayError';
    this.code = code;
  }
}

export interface DeviceRelayOriginBinding {
  version: number;
  manager_id: string;
  installation_id: string;
  installation_generation: number;
  channel: string;
  device_id: string;
  operation: string;
  scope: string;
  issued_at: string;
  expires_at: string;
}

export interface DeviceRelayActiveIdentity {
  /** Hub/profile scope. It isolates pins when the phone switches accounts. */
  accountKey: string;
  managerId: string;
  /** Local installation ID sent in register_phone. */
  deviceId: string;
  /** Authenticated device-token ID preferred by the hub in forwarded origins. */
  credentialId?: string;
}

interface InstallationPin {
  installationId: string;
  generation: number;
}

export function relayScope(channel: string): string {
  return DEVICE_RELAY_SCOPE_PREFIX + channel;
}

export function validRelayChannel(channel: string): boolean {
  return /^[a-z0-9][a-z0-9_-]{0,31}$/.test(channel);
}

export function relayError(code: string, message: string): DeviceRelayError {
  return new DeviceRelayError(code, message);
}

export function isRecord(value: Object | null | undefined): value is Record<string, Object> {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}

export function recordValue(record: Record<string, Object>, key: string): Object | undefined {
  return record[key];
}

export function stringValue(record: Record<string, Object>, key: string): string {
  const value = record[key];
  return typeof value === 'string' ? value : '';
}

export function integerValue(record: Record<string, Object>, key: string): number | undefined {
  const value = record[key];
  return typeof value === 'number' && Number.isSafeInteger(value) ? value : undefined;
}

const RFC3339_PATTERN = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const ORIGIN_FIELDS: string[] = [
  'version', 'manager_id', 'installation_id', 'installation_generation', 'channel',
  'device_id', 'operation', 'scope', 'issued_at', 'expires_at'
];
const MAX_ORIGIN_LIFETIME_MS: number = 120000;

export function parseRfc3339Ms(value: string): number | undefined {
  if (!RFC3339_PATTERN.test(value)) return undefined;
  const ms = Date.parse(value);
  return Number.isFinite(ms) ? ms : undefined;
}

function requiredNonEmptyString(value: Object | undefined, maxLength: number): string {
  if (typeof value !== 'string') return '';
  const text = value.trim();
  if (!text || text.length > maxLength) return '';
  return text;
}

/**
 * Validates the exact v1 claim shape and its target. The returned value is a copy, so later
 * mutation of a parsed frame cannot change the identity held by an in-flight call.
 */
export function parseDeviceRelayOrigin(
  raw: Object | null | undefined,
  expectedOperation: string,
  channel: string,
  identity: DeviceRelayActiveIdentity,
  nowMs: number
): DeviceRelayOriginBinding {
  if (raw === undefined || raw === null) {
    throw relayError('origin_binding_required', 'a verified installation origin binding is required');
  }
  if (!isRecord(raw)) {
    throw relayError('origin_binding_invalid', 'origin binding must be an object');
  }
  for (const key of Object.keys(raw)) {
    if (!ORIGIN_FIELDS.includes(key)) {
      throw relayError('origin_binding_invalid', 'origin binding contains an unknown field');
    }
  }

  const version = integerValue(raw, 'version');
  const managerId = requiredNonEmptyString(raw['manager_id'], 64);
  const installationId = requiredNonEmptyString(raw['installation_id'], 64);
  const generation = integerValue(raw, 'installation_generation');
  const originChannel = requiredNonEmptyString(raw['channel'], 32);
  const deviceId = requiredNonEmptyString(raw['device_id'], 128);
  const operation = requiredNonEmptyString(raw['operation'], 32);
  const scope = requiredNonEmptyString(raw['scope'], 64);
  const issuedAt = stringValue(raw, 'issued_at');
  const expiresAt = stringValue(raw, 'expires_at');
  const issuedMs = parseRfc3339Ms(issuedAt);
  const expiresMs = parseRfc3339Ms(expiresAt);

  if (version !== DEVICE_RELAY_ORIGIN_VERSION ||
    installationId.length < 32 ||
    generation === undefined || generation <= 0 ||
    !validRelayChannel(originChannel) ||
    !deviceId || !operation || !scope ||
    issuedMs === undefined || expiresMs === undefined) {
    throw relayError('origin_binding_invalid', 'origin binding has an invalid shape');
  }
  if (issuedMs > expiresMs || expiresMs - issuedMs > MAX_ORIGIN_LIFETIME_MS) {
    throw relayError('origin_binding_invalid', 'origin binding lifetime is invalid');
  }
  if (expiresMs <= nowMs) {
    throw relayError('origin_binding_expired', 'origin binding has expired');
  }
  if (!identity.managerId || !identity.deviceId ||
    managerId !== identity.managerId ||
    (deviceId !== identity.deviceId && deviceId !== identity.credentialId)) {
    throw relayError('origin_binding_invalid', 'origin binding does not match the active manager and device');
  }
  if (originChannel !== channel ||
    operation !== expectedOperation ||
    scope !== relayScope(channel)) {
    throw relayError('origin_binding_invalid', 'origin binding does not match this channel and operation');
  }

  return {
    version: version,
    manager_id: managerId,
    installation_id: installationId,
    installation_generation: generation,
    channel: originChannel,
    device_id: deviceId,
    operation: operation,
    scope: scope,
    issued_at: issuedAt,
    expires_at: expiresAt
  };
}

function trustKey(identity: DeviceRelayActiveIdentity, channel: string): string {
  return [identity.accountKey, identity.managerId, identity.deviceId, channel].join('\u0000');
}

/**
 * Per-account installation enrollment. The first successfully validated installation is
 * pinned for this manager/device/channel. A later pseudonym or generation is a different
 * installation (or an uninstall/reinstall) and fails closed until explicit re-enrollment.
 */
export class DeviceRelayInstallationTrust {
  private pins: Map<string, InstallationPin> = new Map<string, InstallationPin>();
  private revoked: Set<string> = new Set<string>();

  verify(binding: DeviceRelayOriginBinding, identity: DeviceRelayActiveIdentity): void {
    const key = trustKey(identity, binding.channel);
    if (this.revoked.has(key)) {
      throw relayError('permission_denied', 'this relay channel is revoked for the current account');
    }
    const previous = this.pins.get(key);
    if (!previous) {
      this.pins.set(key, {
        installationId: binding.installation_id,
        generation: binding.installation_generation
      });
      return;
    }
    if (previous.installationId !== binding.installation_id ||
      previous.generation !== binding.installation_generation) {
      throw relayError('origin_binding_invalid',
        'origin installation does not match the installation enrolled for this device');
    }
  }

  revoke(identity: DeviceRelayActiveIdentity, channel: string): void {
    this.revoked.add(trustKey(identity, channel));
  }

  /** Explicit owner re-enrollment after reinstall or a revoked grant. */
  reenroll(identity: DeviceRelayActiveIdentity, channel: string): void {
    const key = trustKey(identity, channel);
    this.pins.delete(key);
    this.revoked.delete(key);
  }

  clearAccount(accountKey: string): void {
    const marker = accountKey + '\u0000';
    for (const key of Array.from(this.pins.keys())) {
      if (key.startsWith(marker)) this.pins.delete(key);
    }
    for (const key of Array.from(this.revoked)) {
      if (key.startsWith(marker)) this.revoked.delete(key);
    }
  }

  clearAll(): void {
    this.pins.clear();
    this.revoked.clear();
  }
}

export interface HealthCursorPosition {
  endMs: number;
  id: string;
}

export function compareHealthCursor(a: HealthCursorPosition, b: HealthCursorPosition): number {
  if (a.endMs !== b.endMs) return a.endMs - b.endMs;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

export function maxHealthCursor(
  current: HealthCursorPosition,
  candidate: HealthCursorPosition
): HealthCursorPosition {
  return compareHealthCursor(candidate, current) > 0
    ? { endMs: candidate.endMs, id: candidate.id }
    : { endMs: current.endMs, id: current.id };
}

interface CursorEnvelope {
  v: number;
  i: string;
  g: number;
  k: string;
  e: number;
  id: string;
}

function cursorBindingKey(origin: DeviceRelayOriginBinding, queryKey: string): string {
  return [origin.installation_id, String(origin.installation_generation), queryKey].join('\u0000');
}

/**
 * Opaque cursor bound to one installation generation and query shape. A cursor from another
 * installation, reinstall generation, operation or type selection is never interpreted.
 */
export function encodeHealthCursor(
  origin: DeviceRelayOriginBinding,
  queryKey: string,
  position: HealthCursorPosition
): string {
  const envelope: CursorEnvelope = {
    v: 1,
    i: origin.installation_id,
    g: origin.installation_generation,
    k: queryKey,
    e: position.endMs,
    id: position.id
  };
  return 'hcr1.' + encodeURIComponent(JSON.stringify(envelope));
}

export function decodeHealthCursor(
  raw: string,
  origin: DeviceRelayOriginBinding,
  queryKey: string
): HealthCursorPosition {
  const invalid = (): DeviceRelayError => relayError('cursor_expired',
    'cursor belongs to another installation, query, or has expired');
  if (!raw || raw.length > HEALTH_RELAY_MAX_CURSOR_LENGTH || !raw.startsWith('hcr1.')) throw invalid();
  try {
    const parsed = JSON.parse(decodeURIComponent(raw.slice(5))) as Object;
    if (!isRecord(parsed)) throw invalid();
    const envelope = parsed as unknown as CursorEnvelope;
    if (envelope.v !== 1 || envelope.i !== origin.installation_id ||
      envelope.g !== origin.installation_generation || envelope.k !== queryKey ||
      !Number.isSafeInteger(envelope.e) || envelope.e < 0 ||
      typeof envelope.id !== 'string' || !envelope.id || envelope.id.length > 256) {
      throw invalid();
    }
    return { endMs: envelope.e, id: envelope.id };
  } catch (error) {
    if (error instanceof DeviceRelayError) throw error;
    throw invalid();
  }
}

export class HealthRelayCursorStore {
  private positions: Map<string, HealthCursorPosition> = new Map<string, HealthCursorPosition>();

  get(origin: DeviceRelayOriginBinding, queryKey: string): HealthCursorPosition {
    const position = this.positions.get(cursorBindingKey(origin, queryKey));
    return position ? { endMs: position.endMs, id: position.id } : { endMs: 0, id: '' };
  }

  /** Late and duplicate observations can never move a high-water cursor backward. */
  commit(
    origin: DeviceRelayOriginBinding,
    queryKey: string,
    current: HealthCursorPosition,
    candidate: HealthCursorPosition
  ): HealthCursorPosition {
    const next = maxHealthCursor(current, candidate);
    this.positions.set(cursorBindingKey(origin, queryKey), { endMs: next.endMs, id: next.id });
    return next;
  }

  clearInstallation(origin: DeviceRelayOriginBinding): void {
    const marker = origin.installation_id + '\u0000' + String(origin.installation_generation) + '\u0000';
    for (const key of Array.from(this.positions.keys())) {
      if (key.startsWith(marker)) this.positions.delete(key);
    }
  }

  clearAccount(): void {
    this.positions.clear();
  }
}

export const HEALTH_RELAY_DATA_TYPES: string[] = [
  'steps', 'heart_rate', 'active_energy', 'distance', 'sleep', 'workout'
];

export function isHealthRelayDataType(value: string): boolean {
  return HEALTH_RELAY_DATA_TYPES.includes(value);
}

export interface HealthRelayQuery {
  op: string;
  types: string[];
  startMs: number;
  endMs: number;
  limit: number;
  cursor: string;
  /** Stable identity of this query shape for cursor isolation. */
  queryKey: string;
}

const HEALTH_QUERY_FIELDS: string[] = [
  'protocol_version', 'op', 'types', 'start', 'end', 'limit', 'cursor'
];

const WRITE_OP_PATTERN = /write|save|insert|update|delete|remove|create/i;

function parseQueryTime(value: Object | undefined, fallbackMs: number): number {
  if (value === undefined) return fallbackMs;
  if (typeof value !== 'string') {
    throw relayError('invalid_query', 'start and end must be RFC3339 strings');
  }
  const parsed = parseRfc3339Ms(value);
  if (parsed === undefined) throw relayError('invalid_query', 'start and end must be valid RFC3339 timestamps');
  return parsed;
}

export function parseHealthRelayQuery(raw: Object | null | undefined, nowMs: number): HealthRelayQuery {
  if (!isRecord(raw)) throw relayError('invalid_query', 'request payload must be a JSON object');
  const op = stringValue(raw, 'op');
  if (op && WRITE_OP_PATTERN.test(op)) {
    throw relayError('write_denied', 'the health-read channel is read-only');
  }
  for (const key of Object.keys(raw)) {
    if (!HEALTH_QUERY_FIELDS.includes(key)) {
      throw relayError('invalid_query', 'unknown request field: ' + key);
    }
  }
  if (integerValue(raw, 'protocol_version') !== DEVICE_RELAY_PROTOCOL_VERSION) {
    throw relayError('unsupported', 'unsupported health relay protocol version');
  }
  if (!op) throw relayError('invalid_query', 'op is required');
  if (!['capabilities', 'summaries', 'records', 'changes', 'workouts'].includes(op)) {
    throw relayError('invalid_query', 'unknown health relay op');
  }

  let types: string[] = [];
  const rawTypes = raw['types'];
  if (rawTypes !== undefined) {
    if (!Array.isArray(rawTypes) || rawTypes.length > 32) {
      throw relayError('invalid_query', 'types must be an array of at most 32 values');
    }
    const seen = new Set<string>();
    for (const item of rawTypes as Object[]) {
      if (typeof item !== 'string' || !isHealthRelayDataType(item) || seen.has(item)) {
        throw relayError('invalid_query', 'types contains an unsupported or duplicate data type');
      }
      seen.add(item);
      types.push(item);
    }
    types.sort();
  }

  let limit = HEALTH_RELAY_DEFAULT_LIMIT;
  const rawLimit = raw['limit'];
  if (rawLimit !== undefined) {
    const parsedLimit = integerValue(raw, 'limit');
    if (parsedLimit === undefined || parsedLimit < 1 || parsedLimit > HEALTH_RELAY_MAX_LIMIT) {
      throw relayError('invalid_query', 'limit must be an integer from 1 to 100');
    }
    limit = parsedLimit;
  }

  const cursor = raw['cursor'] === undefined ? '' : stringValue(raw, 'cursor');
  if (raw['cursor'] !== undefined && !cursor) {
    throw relayError('invalid_query', 'cursor must be a string');
  }

  const endMs = parseQueryTime(raw['end'], nowMs);
  const startFallback = endMs - HEALTH_RELAY_DEFAULT_WINDOW_MS;
  let startMs = parseQueryTime(raw['start'], startFallback);
  if (raw['start'] === undefined && raw['end'] === undefined) {
    startMs = nowMs - HEALTH_RELAY_DEFAULT_WINDOW_MS;
  }
  if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs ||
    endMs - startMs > HEALTH_RELAY_MAX_WINDOW_MS) {
    throw relayError('invalid_query', 'time window must be positive and no longer than 366 days');
  }

  return {
    op: op,
    types: types,
    startMs: startMs,
    endMs: endMs,
    limit: limit,
    cursor: cursor,
    queryKey: op + ':' + types.join(',')
  };
}
