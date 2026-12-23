import { describe, expect, it } from "vitest";
import {
  fromBase64Url,
  prepareCreationOptions,
  prepareRequestOptions,
  serializeAssertion,
  serializeAttestation,
  toBase64Url,
} from "./webauthn";

describe("admin webauthn helpers", () => {
  it("round-trips base64url bytes without padding", () => {
    const raw = new Uint8Array([0, 1, 2, 250, 251, 252, 253, 254, 255]);
    const enc = toBase64Url(raw);
    expect(enc).not.toContain("=");
    expect(enc).not.toContain("+");
    expect(enc).not.toContain("/");
    const dec = new Uint8Array(fromBase64Url(enc));
    expect([...dec]).toEqual([...raw]);
  });

  it("converts creation options challenge, user.id and excludeCredentials to ArrayBuffer", () => {
    const opts = prepareCreationOptions({
      publicKey: {
        rp: { id: "hub.example.com", name: "Test Hub" },
        user: { id: toBase64Url(new Uint8Array([1, 2, 3])), name: "admin", displayName: "Admin" },
        challenge: toBase64Url(new Uint8Array([9, 8, 7, 6])),
        pubKeyCredParams: [{ type: "public-key", alg: -7 }],
        excludeCredentials: [{ type: "public-key", id: toBase64Url(new Uint8Array([4, 5])) }],
      },
    });
    expect([...new Uint8Array(opts.publicKey!.challenge as ArrayBuffer)]).toEqual([9, 8, 7, 6]);
    expect([...new Uint8Array(opts.publicKey!.user.id as ArrayBuffer)]).toEqual([1, 2, 3]);
    expect([...new Uint8Array(opts.publicKey!.excludeCredentials![0].id as ArrayBuffer)]).toEqual([4, 5]);
  });

  it("converts request options challenge and allowCredentials to ArrayBuffer", () => {
    const opts = prepareRequestOptions({
      publicKey: {
        challenge: toBase64Url(new Uint8Array([11, 22, 33])),
        rpId: "hub.example.com",
        allowCredentials: [{ type: "public-key", id: toBase64Url(new Uint8Array([44, 55])) }],
      },
    });
    expect([...new Uint8Array(opts.publicKey!.challenge as ArrayBuffer)]).toEqual([11, 22, 33]);
    expect([...new Uint8Array(opts.publicKey!.allowCredentials![0].id as ArrayBuffer)]).toEqual([44, 55]);
  });

  it("serializes attestation and assertion credentials to wire JSON", () => {
    const att = serializeAttestation({
      id: "cred-1",
      rawId: new Uint8Array([1, 2]).buffer,
      type: "public-key",
      response: {
        clientDataJSON: new Uint8Array([3, 4]).buffer,
        attestationObject: new Uint8Array([5, 6]).buffer,
        getTransports: () => ["usb"],
      },
    } as unknown as PublicKeyCredential);
    expect(att.id).toBe("cred-1");
    expect((att.response as Record<string, unknown>).clientDataJSON).toBe(toBase64Url(new Uint8Array([3, 4])));
    expect((att.response as Record<string, unknown>).transports).toEqual(["usb"]);

    const asrt = serializeAssertion({
      id: "cred-1",
      rawId: new Uint8Array([1, 2]).buffer,
      type: "public-key",
      response: {
        clientDataJSON: new Uint8Array([7, 8]).buffer,
        authenticatorData: new Uint8Array([9, 10]).buffer,
        signature: new Uint8Array([11, 12]).buffer,
        userHandle: null,
      },
    } as unknown as PublicKeyCredential);
    expect((asrt.response as Record<string, unknown>).signature).toBe(toBase64Url(new Uint8Array([11, 12])));
    expect("userHandle" in (asrt.response as Record<string, unknown>)).toBe(false);
  });
});
