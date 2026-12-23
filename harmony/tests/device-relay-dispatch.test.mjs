import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);

test('socket controller forwards relay call and cancel frames to DeviceFeatures', () => {
  const model = createClient();
  model.profile = new HubProfile('hub-relay', '', 'https://relay.example.com/');
  model.profile.manager = 'personal';
  model.profile.hubId = 'hub-relay';
  model.profiles = [model.profile];

  const received = [];
  model.setDeviceEvents((payload) => received.push(JSON.parse(payload).type));

  model.event(JSON.stringify({
    type: 'device_relay_call', channel: 'health-read', call_id: 'call-1', payload: {}
  }));
  model.event(JSON.stringify({
    type: 'device_relay_cancel', channel: 'health-read', call_id: 'call-1', reason: 'timeout'
  }));
  model.event(JSON.stringify({ type: 'device_relay_result', channel: 'health-read', call_id: 'call-1' }));

  assert.deepEqual(received, ['device_relay_call', 'device_relay_cancel']);
});

test('retired health backing removes its exact old-scope LocalStore row', async () => {
  const model = createClient();
  model.profile = new HubProfile('hub-relay', '', 'https://relay.example.com/');
  model.profile.manager = 'personal';
  model.profile.hubId = 'hub-relay';
  model.profiles = [model.profile];
  model.demo = false;
  model.pairingRequired = false;

  const oldScope = model.scope();
  const backing = model.healthSnapshotBacking();
  const key = 'health:watch:snapshot:' + oldScope + ':relay-installation';
  await backing.put(key, '{"samples":[]}');
  assert.equal(await model.local.get(key), '{"samples":[]}');

  model.profile.manager = 'work';
  await backing.removeForCleanup(key);
  assert.equal(await model.local.get(key), '');
});
