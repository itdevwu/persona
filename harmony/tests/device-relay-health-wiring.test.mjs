import test from 'node:test';
import assert from 'node:assert/strict';

await import('./support/device-runtime.mjs');
const { makeClient, native, waitFor } = await import('./support/device-runtime.mjs');
const { testFixture } = await import('./support/test-resources.mjs');
const { DeviceFeatures } = await import('../entry/src/main/ets/models/DeviceFeatures.ets');

const createDevice = testFixture(DeviceFeatures, (device) => device.background());
const context = {};
const INSTALLATION = 'c'.repeat(64);

function origin(deviceId, operation = 'device.relay.call') {
  const now = Date.now();
  return {
    version: 1,
    manager_id: 'personal',
    installation_id: INSTALLATION,
    installation_generation: 1700000000000000,
    channel: 'health-read',
    device_id: deviceId,
    operation: operation,
    scope: 'device.relay:health-read',
    issued_at: new Date(now - 1000).toISOString(),
    expires_at: new Date(now + 30000).toISOString()
  };
}

function call(deviceId, callId, payload, includeOrigin = true) {
  const frame = {
    type: 'device_relay_call',
    channel: 'health-read',
    call_id: callId,
    deadline_ms: 10000,
    payload: payload
  };
  if (includeOrigin) frame.origin_binding = origin(deviceId);
  return JSON.stringify(frame);
}

test('DeviceFeatures registers health-read separately and handles relay frames outside tool_call', async () => {
  native.reset();
  const fixture = makeClient();
  const device = createDevice();
  device.bind(fixture.model, context, () => {});
  await device.sync();

  const sent = fixture.state.transport.sent;
  const registration = sent.find((frame) => frame.type === 'device_relay_register');
  assert.ok(registration, 'a named channel registration is sent over the same authenticated socket');
  assert.equal(registration.channel, 'health-read');
  assert.equal(registration.protocol_version, 1);
  assert.deepEqual(registration.origin_binding, { version: 1, required: true });
  assert.equal(registration.tools, undefined);
  const phoneRegistration = sent.find((frame) => frame.type === 'register_phone');
  assert.ok(phoneRegistration);
  assert.equal(phoneRegistration.tools.some((tool) => tool.name && tool.name.includes('relay')), false);

  device.receive(call(registration.device_id, 'missing-origin',
    { protocol_version: 1, op: 'capabilities' }, false));
  await waitFor(() => sent.some((frame) => frame.type === 'device_relay_result' && frame.call_id === 'missing-origin'));
  const rejected = sent.find((frame) => frame.call_id === 'missing-origin');
  assert.equal(rejected.ok, false);
  assert.equal(rejected.error.code, 'origin_binding_required');

  device.receive(call(registration.device_id, 'write-denied',
    { protocol_version: 1, op: 'write_samples', samples: [] }));
  await waitFor(() => sent.some((frame) => frame.type === 'device_relay_result' && frame.call_id === 'write-denied'));
  const write = sent.find((frame) => frame.call_id === 'write-denied');
  assert.equal(write.ok, false);
  assert.equal(write.error.code, 'write_denied');

  assert.equal(sent.some((frame) => frame.type === 'tool_result' &&
    ['missing-origin', 'write-denied'].includes(frame.call_id)), false);

  device.unregisterPhone();
  const unregister = sent.find((frame) => frame.type === 'device_relay_unregister');
  assert.ok(unregister);
  assert.equal(unregister.channel, 'health-read');
});
