// Browser FIDO2 / WebAuthn helpers for the hub admin console (docs/operations/admin.md).
// Uses the native navigator.credentials API with zero external runtime dependencies.
import { adminApi } from "./api";
import type { AdminState, WebAuthnCredential } from "./types";

export function webAuthnBrowserSupported(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.PublicKeyCredential !== "undefined" &&
    typeof navigator !== "undefined" &&
    Boolean(navigator.credentials) &&
    typeof navigator.credentials.create === "function" &&
    typeof navigator.credentials.get === "function"
  );
}

export function fromBase64Url(value: string): ArrayBuffer {
  const padded = value.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (value.length % 4)) % 4);
  const binary = atob(padded);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes.buffer;
}

export function toBase64Url(buf: ArrayBuffer | ArrayBufferView): string {
  const bytes = buf instanceof ArrayBuffer ? new Uint8Array(buf) : new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
  let binary = "";
  for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i]);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

interface WireDescriptor {
  type: PublicKeyCredentialType;
  id: string;
  transports?: AuthenticatorTransport[];
}

export interface WireCreationOptions {
  publicKey: Omit<PublicKeyCredentialCreationOptions, "challenge" | "user" | "excludeCredentials"> & {
    challenge: string;
    user: Omit<PublicKeyCredentialUserEntity, "id"> & { id: string };
    excludeCredentials?: WireDescriptor[];
  };
}

export interface WireRequestOptions {
  publicKey: Omit<PublicKeyCredentialRequestOptions, "challenge" | "allowCredentials"> & {
    challenge: string;
    allowCredentials?: WireDescriptor[];
  };
}

export function prepareCreationOptions(wire: WireCreationOptions): CredentialCreationOptions {
  const { challenge, user, excludeCredentials, ...rest } = wire.publicKey;
  return {
    publicKey: {
      ...rest,
      challenge: fromBase64Url(challenge),
      user: { ...user, id: fromBase64Url(user.id) },
      ...(excludeCredentials
        ? { excludeCredentials: excludeCredentials.map((d) => ({ ...d, id: fromBase64Url(d.id) })) }
        : {}),
    },
  };
}

export function prepareRequestOptions(wire: WireRequestOptions): CredentialRequestOptions {
  const { challenge, allowCredentials, ...rest } = wire.publicKey;
  return {
    publicKey: {
      ...rest,
      challenge: fromBase64Url(challenge),
      ...(allowCredentials
        ? { allowCredentials: allowCredentials.map((d) => ({ ...d, id: fromBase64Url(d.id) })) }
        : {}),
    },
  };
}

export function serializeAttestation(cred: PublicKeyCredential): Record<string, unknown> {
  const resp = cred.response as AuthenticatorAttestationResponse;
  const transports = typeof resp.getTransports === "function" ? resp.getTransports() : undefined;
  return {
    id: cred.id,
    rawId: toBase64Url(cred.rawId),
    type: cred.type,
    ...(cred.authenticatorAttachment ? { authenticatorAttachment: cred.authenticatorAttachment } : {}),
    response: {
      clientDataJSON: toBase64Url(resp.clientDataJSON),
      attestationObject: toBase64Url(resp.attestationObject),
      ...(transports ? { transports } : {}),
    },
  };
}

export function serializeAssertion(cred: PublicKeyCredential): Record<string, unknown> {
  const resp = cred.response as AuthenticatorAssertionResponse;
  return {
    id: cred.id,
    rawId: toBase64Url(cred.rawId),
    type: cred.type,
    ...(cred.authenticatorAttachment ? { authenticatorAttachment: cred.authenticatorAttachment } : {}),
    response: {
      clientDataJSON: toBase64Url(resp.clientDataJSON),
      authenticatorData: toBase64Url(resp.authenticatorData),
      signature: toBase64Url(resp.signature),
      ...(resp.userHandle ? { userHandle: toBase64Url(resp.userHandle) } : {}),
    },
  };
}

export async function registerAdminSecurityKey(name: string): Promise<WebAuthnCredential> {
  const begin = await adminApi<{ ceremony_id: string; options: WireCreationOptions }>("/webauthn/register/begin", "POST", { name });
  const created = await navigator.credentials.create(prepareCreationOptions(begin.options));
  if (!created || created.type !== "public-key") throw new Error("security_key_cancelled");
  return adminApi<WebAuthnCredential>("/webauthn/register/finish", "POST", {
    ceremony_id: begin.ceremony_id,
    credential: serializeAttestation(created as PublicKeyCredential),
  });
}

export async function signInWithAdminSecurityKey(): Promise<AdminState> {
  const begin = await adminApi<{ ceremony_id: string; options: WireRequestOptions }>("/webauthn/login/begin", "POST", {});
  const asserted = await navigator.credentials.get(prepareRequestOptions(begin.options));
  if (!asserted || asserted.type !== "public-key") throw new Error("security_key_cancelled");
  return adminApi<AdminState>("/webauthn/login/finish", "POST", {
    ceremony_id: begin.ceremony_id,
    credential: serializeAssertion(asserted as PublicKeyCredential),
  });
}
