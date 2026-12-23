import { DEVICE_RELAY_HEALTH_CHANNEL, relayError } from '../../core/DeviceRelayProtocol';
import type { DeviceRelayActiveIdentity } from '../../core/DeviceRelayProtocol';
import { DeviceRelaySession } from '../../core/DeviceRelaySession';
import { HealthRelayService } from '../../core/HealthRelayService';
import { HealthRelayNativeSource, HealthRelaySnapshotCache } from './HealthRelayNative';
import type { HealthRelayEnvironment } from './HealthRelayNative';

export interface RelayTransportLike {
  send: (text: string) => boolean;
}

/**
 * Owns the health-read channel for one DeviceFeatures instance. Transport and identity are
 * replaced on rebind; every call from an older socket generation is cancelled.
 */
export class HarmonyDeviceRelay {
  private readonly environment: HealthRelayEnvironment;
  private readonly native: HealthRelayNativeSource;
  private readonly health: HealthRelayService;
  private readonly session: DeviceRelaySession;
  private accountCleanup: Promise<void> | undefined;
  private transport: RelayTransportLike | undefined;
  private identity: DeviceRelayActiveIdentity = { accountKey: '', managerId: '', deviceId: '' };
  private deviceName: string = '';
  private appVersion: string = '';

  constructor(environment: HealthRelayEnvironment) {
    this.environment = environment;
    this.native = new HealthRelayNativeSource(environment);
    const cache = new HealthRelaySnapshotCache(environment);
    this.health = new HealthRelayService(this.native, cache);
    this.session = new DeviceRelaySession(this.identity, (frame: Record<string, Object>): boolean => {
      const transport = this.transport;
      if (!transport) return false;
      try { return transport.send(JSON.stringify(frame)); } catch (_) { return false; }
    });
    this.session.registerChannel(DEVICE_RELAY_HEALTH_CHANNEL, async (call) => {
      if (call.control.cancelled) throw relayError('cancelled', 'relay call cancelled');
      const response = await this.health.handle(call.payload, call.origin,
        (): boolean => call.control.cancelled);
      if (call.control.cancelled) throw relayError('cancelled', 'relay call cancelled');
      return response;
    });
  }

  attach(
    transport: RelayTransportLike,
    identity: DeviceRelayActiveIdentity,
    deviceName: string = '',
    appVersion: string = ''
  ): void {
    const previousAccount = this.identity.accountKey;
    const accountChanged = previousAccount !== identity.accountKey;
    if (accountChanged) {
      this.native.resetAccount();
      const prepared = this.accountCleanup;
      this.accountCleanup = undefined;
      if (prepared) void prepared;
      else if (previousAccount) void this.health.clearAccount(previousAccount);
    }
    this.transport = transport;
    this.deviceName = deviceName;
    this.appVersion = appVersion;
    this.session.setIdentity(identity);
    this.identity = identity;
    this.session.reopen();
  }

  /**
   * Must run before DeviceFeatures replaces its HealthSnapshotBacking. The captured old backing
   * can still remove exactly the retired scope even after its live-current check turns false.
   */
  prepareAccountSwitch(previousAccount: string): void {
    if (!previousAccount) return;
    const backing = this.environment.backing();
    this.accountCleanup = backing
      ? this.health.clearAccount(previousAccount, backing as Object)
      : this.health.clearAccount(previousAccount);
  }

  registerHealthChannel(): boolean {
    if (!this.transport || !this.identityDeviceReady()) return false;
    return this.session.register(DEVICE_RELAY_HEALTH_CHANNEL, this.deviceName, this.appVersion);
  }

  receive(frame: Record<string, Object>): boolean {
    return this.session.handleFrame(frame);
  }

  /** Sent before the old register_phone route is torn down. */
  unregisterHealthChannel(): void {
    if (!this.transport) {
      this.session.cancelAll('scope_changed');
      return;
    }
    if (this.identityDeviceReady()) this.session.unregister(DEVICE_RELAY_HEALTH_CHANNEL);
    else this.session.cancelAll('scope_changed');
  }

  detach(reason: string = 'disconnected'): void {
    this.session.close(reason);
    this.transport = undefined;
  }

  connectionLost(): void {
    this.session.close('disconnected');
    this.transport = undefined;
  }

  /** OS permission revocation clears installation-scoped cursors and cached samples. */
  async permissionRevoked(): Promise<void> {
    this.native.resetAccount();
    await this.health.clearAccount(this.identity.accountKey);
  }

  private identityDeviceReady(): boolean {
    const identity = this.session.activeIdentity;
    return !!identity.managerId && !!identity.deviceId;
  }
}
