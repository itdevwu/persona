import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if ((context.parentURL?.endsWith('.ts') || context.parentURL?.endsWith('.ets')) && specifier.startsWith('.')) {
      const ts = new URL(specifier + '.ts', context.parentURL);
      const ets = new URL(specifier + '.ets', context.parentURL);
      return { url: existsSync(ts) ? ts.href : ets.href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  DeviceRelayError,
  DeviceRelayInstallationTrust,
  HealthRelayCursorStore,
  compareHealthCursor,
  encodeHealthCursor,
  decodeHealthCursor,
  maxHealthCursor,
  parseHealthRelayQuery
} = await import('../entry/src/main/ets/core/DeviceRelayProtocol.ts');
const { DeviceRelaySession } = await import('../entry/src/main/ets/core/DeviceRelaySession.ts');
const { HealthRelayService } = await import('../entry/src/main/ets/core/HealthRelayService.ts');

const NOW = Date.parse('2026-12-23T04:00:00Z');
const INSTALL_A = 'a'.repeat(64);
const INSTALL_B = 'b'.repeat(64);
const identity = { accountKey: 'hub-a', managerId: 'manager-1', deviceId: 'device-1' };

function origin(overrides = {}) {
  return {
    version: 1,
    manager_id: 'manager-1',
    installation_id: INSTALL_A,
    installation_generation: 1700000000000000,
    channel: 'health-read',
    device_id: 'device-1',
    operation: 'device.relay.call',
    scope: 'device.relay:health-read',
    issued_at: new Date(NOW - 1000).toISOString(),
    expires_at: new Date(NOW + 30000).toISOString(),
    ...overrides
  };
}

function callFrame(callId, payload = { protocol_version: 1, op: 'capabilities' }, originValue = origin()) {
  return {
    type: 'device_relay_call',
    channel: 'health-read',
    call_id: callId,
    deadline_ms: 10000,
    origin_binding: originValue,
    payload
  };
}

async function settle() {
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
}

async function waitFor(predicate) {
  for (let i = 0; i < 50; i++) {
    if (predicate()) return;
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
  assert.fail('condition did not become true');
}

function harness(handler = async () => ({ accepted: true }), timers) {
  const sent = [];
  const trust = new DeviceRelayInstallationTrust();
  const session = new DeviceRelaySession(identity, (frame) => {
    sent.push(frame);
    return true;
  }, trust, () => NOW, timers);
  session.registerChannel('health-read', handler);
  return { session, sent, trust };
}

function fakeTimers() {
  const entries = new Map();
  let next = 1;
  return {
    entries,
    host: {
      set(callback, _delayMs) {
        const id = next++;
        entries.set(id, callback);
        return id;
      },
      clear(id) { entries.delete(id); }
    },
    fireAll() {
      const callbacks = Array.from(entries.values());
      entries.clear();
      for (const callback of callbacks) callback();
    }
  };
}

function errorResult(sent, callId) {
  return sent.find((frame) => frame.type === 'device_relay_result' && frame.call_id === callId && frame.ok === false);
}

test('health channel registration is independent from register_phone and requires origin v1', () => {
  const { session } = harness();
  const frame = session.registrationFrame('health-read', 'Phone', '1.0');
  assert.equal(frame.type, 'device_relay_register');
  assert.equal(frame.channel, 'health-read');
  assert.equal(frame.protocol_version, 1);
  assert.deepEqual(frame.origin_binding, { version: 1, required: true });
  assert.equal(frame.tools, undefined);
  assert.equal(frame.device_id, 'device-1');
  assert.equal(frame.platform, 'harmony');
  const unregister = session.unregistrationFrame('health-read');
  assert.equal(unregister.type, 'device_relay_unregister');
});

test('valid origin is accepted and a successful handler returns a relay result', async () => {
  const { session, sent } = harness(async (call) => ({ op: call.payload.op, snapshot_at: new Date(NOW).toISOString() }));
  assert.equal(session.handleFrame(callFrame('ok-1')), true);
  await waitFor(() => sent.some((frame) => frame.call_id === 'ok-1'));
  const result = sent.find((frame) => frame.call_id === 'ok-1');
  assert.equal(result.type, 'device_relay_result');
  assert.equal(result.ok, true);
  assert.equal(result.channel, 'health-read');
  assert.equal(result.result.op, 'capabilities');
  assert.equal(result.error, undefined);
});

const invalidOrigins = [
  ['missing', null, 'origin_binding_required'],
  ['version', origin({ version: 2 }), 'origin_binding_invalid'],
  ['manager', origin({ manager_id: 'manager-2' }), 'origin_binding_invalid'],
  ['device', origin({ device_id: 'device-2' }), 'origin_binding_invalid'],
  ['channel', origin({ channel: 'other-read' }), 'origin_binding_invalid'],
  ['operation', origin({ operation: 'device.relay.cancel' }), 'origin_binding_invalid'],
  ['scope', origin({ scope: 'device.relay:other-read' }), 'origin_binding_invalid'],
  ['unknown claim', origin({ extension_id: 'not-allowed' }), 'origin_binding_invalid'],
  ['lifetime too long', origin({ expires_at: new Date(NOW + 121000).toISOString() }), 'origin_binding_invalid'],
  ['short installation', origin({ installation_id: 'short' }), 'origin_binding_invalid'],
  ['generation zero', origin({ installation_generation: 0 }), 'origin_binding_invalid'],
  ['fractional generation', origin({ installation_generation: 1.5 }), 'origin_binding_invalid'],
  ['issued after expiry', origin({ issued_at: new Date(NOW + 2000).toISOString(), expires_at: new Date(NOW + 1000).toISOString() }), 'origin_binding_invalid'],
  ['malformed date', origin({ issued_at: 'yesterday' }), 'origin_binding_invalid'],
  ['expired', origin({ expires_at: new Date(NOW - 1).toISOString() }), 'origin_binding_expired']
];

for (const [name, binding, code] of invalidOrigins) {
  test(`origin fail-closed: ${name}`, async () => {
    const { session, sent } = harness();
    session.handleFrame(callFrame('bad-' + name.replaceAll(' ', '-'), undefined, binding));
    await settle();
    const result = errorResult(sent, 'bad-' + name.replaceAll(' ', '-'));
    assert.ok(result, 'a structured error result is sent');
    assert.equal(result.error.code, code);
    assert.equal(session.inFlightCount, 0);
  });
}

test('the authenticated credential id and local registration id both identify this device', async () => {
  const { session, sent } = harness();
  session.setIdentity({ ...identity, credentialId: 'dev_current01' });
  session.handleFrame(callFrame('credential-device', undefined, origin({ device_id: 'dev_current01' })));
  await waitFor(() => sent.some((frame) => frame.call_id === 'credential-device' && frame.ok === true));
  assert.ok(sent.find((frame) => frame.call_id === 'credential-device').ok);
});

test('cross-installation and reinstall-generation changes are rejected after enrollment', async () => {
  const { session, sent } = harness();
  session.handleFrame(callFrame('enroll'));
  await waitFor(() => sent.some((frame) => frame.call_id === 'enroll' && frame.ok === true));

  session.handleFrame(callFrame('other-install', undefined, origin({ installation_id: INSTALL_B })));
  await settle();
  assert.equal(errorResult(sent, 'other-install').error.code, 'origin_binding_invalid');

  session.handleFrame(callFrame('reinstalled', undefined,
    origin({ installation_generation: 1700000000000001 })));
  await settle();
  assert.equal(errorResult(sent, 'reinstalled').error.code, 'origin_binding_invalid');
});

test('revocation rejects calls; explicit re-enrollment allows a new generation', async () => {
  const { session, sent } = harness();
  session.handleFrame(callFrame('enroll'));
  await waitFor(() => sent.some((frame) => frame.call_id === 'enroll' && frame.ok === true));
  session.revoke('health-read');

  session.handleFrame(callFrame('revoked', undefined,
    origin({ installation_generation: 1700000000000002 })));
  await settle();
  assert.equal(errorResult(sent, 'revoked').error.code, 'permission_denied');

  session.reenroll('health-read');
  session.handleFrame(callFrame('reenrolled', undefined,
    origin({ installation_generation: 1700000000000002 })));
  await waitFor(() => sent.some((frame) => frame.call_id === 'reenrolled' && frame.ok === true));
});

test('cancel must match operation and installation and aborts the in-flight handler', async () => {
  let control;
  const { session, sent } = harness(async (call) => {
    control = call.control;
    return await new Promise(() => {});
  });
  session.handleFrame(callFrame('inflight'));
  await waitFor(() => control !== undefined);

  session.handleFrame({
    type: 'device_relay_cancel', channel: 'health-read', call_id: 'inflight', reason: 'caller_cancelled',
    origin_binding: origin({ operation: 'device.relay.call' })
  });
  await settle();
  assert.equal(session.inFlightCount, 1, 'wrong operation does not cancel');

  session.handleFrame({
    type: 'device_relay_cancel', channel: 'health-read', call_id: 'inflight', reason: 'caller_cancelled',
    origin_binding: origin({ operation: 'device.relay.cancel' })
  });
  await waitFor(() => session.inFlightCount === 0);
  assert.equal(control.cancelled, true);
  assert.equal(control.reason, 'cancelled');
  assert.equal(sent.filter((frame) => frame.call_id === 'inflight' && frame.type === 'device_relay_result').length, 0);
});

test('hub timeout cancel without origin releases only an existing matching call', async () => {
  let control;
  const { session } = harness(async (call) => {
    control = call.control;
    return await new Promise(() => {});
  });
  session.handleFrame(callFrame('hub-timeout'));
  await waitFor(() => control !== undefined);

  session.handleFrame({
    type: 'device_relay_cancel', channel: 'health-read', call_id: 'hub-timeout', reason: 'timeout'
  });
  await waitFor(() => session.inFlightCount === 0);
  assert.equal(control.cancelled, true);
  assert.equal(control.reason, 'timeout');

  // A present but malformed binding never gets the unbound-hub fallback.
  let secondControl;
  const second = harness(async (call) => {
    secondControl = call.control;
    return await new Promise(() => {});
  });
  second.session.handleFrame(callFrame('bad-present-origin'));
  await waitFor(() => secondControl !== undefined);
  second.session.handleFrame({
    type: 'device_relay_cancel', channel: 'health-read', call_id: 'bad-present-origin',
    reason: 'timeout', origin_binding: { version: 2 }
  });
  await settle();
  assert.equal(second.session.inFlightCount, 1);
  assert.equal(second.session.rejections.at(-1).code, 'origin_binding_invalid');
  second.session.cancelAll('test_done');
});

test('local deadline timer frees the busy slot and permits the same call id again', async () => {
  const timers = fakeTimers();
  const controls = [];
  const { session, sent } = harness(async (call) => {
    controls.push(call.control);
    if (controls.length === 1) return await new Promise(() => {});
    return { accepted: true };
  }, timers.host);

  session.handleFrame(callFrame('deadline-call'));
  await waitFor(() => controls.length === 1);
  assert.equal(timers.entries.size, 1);
  timers.fireAll();
  await waitFor(() => session.inFlightCount === 0);
  assert.equal(controls[0].cancelled, true);
  assert.equal(controls[0].reason, 'timeout');

  session.handleFrame(callFrame('deadline-call'));
  await waitFor(() => sent.some((frame) => frame.call_id === 'deadline-call' && frame.ok === true));
  assert.equal(session.inFlightCount, 0);
});

test('disconnect and account switch cancel all in-flight calls and clear installation pins', async () => {
  let control;
  const { session } = harness(async (call) => {
    control = call.control;
    return await new Promise(() => {});
  });
  session.handleFrame(callFrame('disconnect-me'));
  await waitFor(() => control !== undefined);
  session.close('disconnected');
  assert.equal(control.cancelled, true);
  assert.equal(session.inFlightCount, 0);

  session.reopen();
  session.setIdentity({ ...identity, accountKey: 'hub-b', managerId: 'manager-2' });
  assert.equal(session.activeIdentity.managerId, 'manager-2');
});

test('query validation rejects writes, unsupported versions, bad limits and oversized windows', () => {
  const base = { protocol_version: 1, op: 'records' };
  assert.throws(() => parseHealthRelayQuery({ ...base, op: 'write_samples' }, NOW),
    (error) => error.code === 'write_denied');
  assert.throws(() => parseHealthRelayQuery({ ...base, protocol_version: 2 }, NOW),
    (error) => error.code === 'unsupported');
  for (const limit of [0, -1, 101, 1.5, '20']) {
    assert.throws(() => parseHealthRelayQuery({ ...base, limit }, NOW),
      (error) => error.code === 'invalid_query');
  }
  assert.throws(() => parseHealthRelayQuery({
    ...base, start: new Date(NOW - 367 * 86400000).toISOString(), end: new Date(NOW).toISOString()
  }, NOW), (error) => error.code === 'invalid_query');
  assert.throws(() => parseHealthRelayQuery({ ...base, op: 'unknown' }, NOW),
    (error) => error.code === 'invalid_query');
  assert.throws(() => parseHealthRelayQuery({ ...base, unexpected: true }, NOW),
    (error) => error.code === 'invalid_query');
});

function recordRow(id, endMs, type = 'steps', source = 'source-a') {
  return {
    id,
    endMs,
    source,
    value: {
      id,
      type,
      unit: type === 'steps' ? 'steps' : 'bpm',
      value: 1,
      start: new Date(endMs - 1000).toISOString(),
      end: new Date(endMs).toISOString(),
      source,
      snapshot_at: new Date(NOW).toISOString()
    }
  };
}

function fakeSource(rows, overrides = {}) {
  const calls = [];
  return {
    calls,
    async capabilities() {
      return overrides.capabilities || {
        permission: 'granted', availability: 'ready',
        types: [{ type: 'steps', unit: 'steps', read: true, write: false }]
      };
    },
    async read(query) {
      calls.push(query);
      if (overrides.readError) throw overrides.readError;
      if (overrides.read) return await overrides.read(query);
      return { rows, snapshotAtMs: NOW };
    }
  };
}

function cacheHarness() {
  return {
    remembered: [],
    clearedInstallations: 0,
    clearedAccounts: 0,
    async remember(_origin, _query, rows) { this.remembered.push(rows.length); },
    async clearInstallation() { this.clearedInstallations++; },
    async clearAccount() { this.clearedAccounts++; }
  };
}

test('duplicate and same-timestamp records are deterministic and cursors never rewind', async () => {
  const same = NOW - 10000;
  const source = fakeSource([
    recordRow('c', same), recordRow('a', same), recordRow('b', same), recordRow('a', same)
  ]);
  const cache = cacheHarness();
  const service = new HealthRelayService(source, cache, () => NOW);
  const binding = origin();
  const first = await service.handle({ protocol_version: 1, op: 'records', limit: 2 }, binding);
  assert.deepEqual(first.items.map((item) => item.id), ['a', 'b']);
  assert.equal(first.items.length, 2);
  assert.equal(first.has_more, true);
  assert.equal(first.snapshot_at, new Date(NOW).toISOString());
  assert.equal(first.archive_complete, undefined);
  assert.equal(first.complete, undefined);
  assert.ok(first.next_cursor);

  const second = await service.handle({
    protocol_version: 1, op: 'records', limit: 100, cursor: first.next_cursor
  }, binding);
  assert.deepEqual(second.items.map((item) => item.id), ['c']);
  assert.equal(second.has_more, false);
  assert.equal(second.next_cursor, undefined);

  const store = new HealthRelayCursorStore();
  const queryKey = 'records:';
  const high = { endMs: same, id: 'c' };
  store.commit(binding, queryKey, { endMs: 0, id: '' }, high);
  const afterLate = store.commit(binding, queryKey, store.get(binding, queryKey),
    { endMs: same - 5000, id: 'zzz-late' });
  assert.deepEqual(afterLate, high);
  assert.deepEqual(maxHealthCursor(high, { endMs: same, id: 'a' }), high);
  assert.equal(compareHealthCursor({ endMs: same, id: 'a' }, { endMs: same, id: 'b' }) < 0, true);
});

test('cursor is isolated by installation generation and query shape', () => {
  const binding = origin();
  const position = { endMs: 1234, id: 'record-a' };
  const cursor = encodeHealthCursor(binding, 'records:steps', position);
  assert.deepEqual(decodeHealthCursor(cursor, binding, 'records:steps'), position);
  assert.throws(() => decodeHealthCursor(cursor, origin({ installation_id: INSTALL_B }), 'records:steps'),
    (error) => error.code === 'cursor_expired');
  assert.throws(() => decodeHealthCursor(cursor,
    origin({ installation_generation: 1700000000000001 }), 'records:steps'),
    (error) => error.code === 'cursor_expired');
  assert.throws(() => decodeHealthCursor(cursor, binding, 'records:heart_rate'),
    (error) => error.code === 'cursor_expired');
  assert.throws(() => decodeHealthCursor('garbage', binding, 'records:steps'),
    (error) => error.code === 'cursor_expired');
});

test('permission failure clears installation cursor cache and never returns empty success', async () => {
  const denied = new DeviceRelayError('permission_denied', 'revoked');
  const source = fakeSource([], { readError: denied });
  const cache = cacheHarness();
  const service = new HealthRelayService(source, cache, () => NOW);
  await assert.rejects(() => service.handle({ protocol_version: 1, op: 'records' }, origin()),
    (error) => error.code === 'permission_denied');
  assert.equal(cache.clearedInstallations, 1);

  const unavailable = fakeSource([], { readError: new Error('health service gone') });
  const unavailableService = new HealthRelayService(unavailable, undefined, () => NOW);
  await assert.rejects(() => unavailableService.handle({ protocol_version: 1, op: 'summaries' }, origin()),
    (error) => error.code === 'unavailable');
});

test('account switch clears all relay cursors and caches', async () => {
  const cache = cacheHarness();
  const service = new HealthRelayService(fakeSource([]), cache, () => NOW);
  await service.clearAccount();
  assert.equal(cache.clearedAccounts, 1);
});

test('capabilities report explicit permission and availability plus snapshot time', async () => {
  const service = new HealthRelayService(fakeSource([]), undefined, () => NOW);
  const response = await service.handle({ protocol_version: 1, op: 'capabilities' }, origin());
  assert.equal(response.protocol_version, 1);
  assert.deepEqual(response.protocol_versions, [1]);
  assert.equal(response.permission, 'granted');
  assert.equal(response.availability, 'ready');
  assert.equal(response.snapshot_at, new Date(NOW).toISOString());
  assert.equal(response.items, undefined);
});

test('unavailable capability discovery is explicit, while data reads still fail closed', async () => {
  const source = fakeSource([], {
    capabilities: { permission: 'unknown', availability: 'unavailable', types: [] },
    readError: new DeviceRelayError('unavailable', 'locked')
  });
  const service = new HealthRelayService(source, undefined, () => NOW);
  const capabilities = await service.handle({ protocol_version: 1, op: 'capabilities' }, origin());
  assert.equal(capabilities.availability, 'unavailable');
  await assert.rejects(() => service.handle({ protocol_version: 1, op: 'records' }, origin()),
    (error) => error.code === 'unavailable');
});

test('a read that finishes after cancellation is suppressed as cancelled', async () => {
  let cancelled = false;
  const source = fakeSource([]);
  const originalRead = source.read;
  source.read = async (query, isCancelled) => {
    const page = await originalRead(query, isCancelled);
    cancelled = true;
    return page;
  };
  const service = new HealthRelayService(source, undefined, () => NOW);
  await assert.rejects(
    () => service.handle({ protocol_version: 1, op: 'records' }, origin(), () => cancelled),
    (error) => error.code === 'cancelled'
  );
});
