// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";

vi.mock("./edge-auth", async (original) => ({ ...(await original<typeof import("./edge-auth")>()), reloadForSignIn: vi.fn() }));
import { api, apiBlob, ApiError, credentialOwner, errorText, getToken, handleUnauthorized, isEdgeAuthError, setPairedToken, setToken } from "./api";
import { EDGE_AUTH_ERROR_CODE, reloadForSignIn } from "./edge-auth";
import { t } from "../i18n";

let answer: (response: Response) => void;
beforeEach(() => {
  localStorage.clear(); setToken("synthetic-owner-a");
  vi.mocked(reloadForSignIn).mockClear();
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => { answer = resolve; })));
});
afterEach(() => { handleUnauthorized(() => {}); setToken(""); vi.unstubAllGlobals(); });

it.each(["html 401", "redirect"])("reloads for current owned %s but not for a retired generation", async (kind) => {
  const response = () => kind === "html 401"
    ? new Response("<html>sign in</html>", { status: 401, headers: { "Content-Type": "text/html" } })
    : new Response(null, { status: 302 });
  const token = getToken(), tokenOwner = credentialOwner();
  const retired = api("/machines", { token, tokenOwner, timeout: 0 }).catch((error: unknown) => error);
  setPairedToken(token);
  answer(response());
  await retired;
  expect(reloadForSignIn).not.toHaveBeenCalled();
  const current = api("/machines", { token, tokenOwner: credentialOwner(), timeout: 0 }).catch((error: unknown) => error);
  answer(response());
  await current;
  expect(reloadForSignIn).toHaveBeenCalledOnce();
});

it("keeps proxy sign-in for an unowned explicit probe", async () => {
  const probe = api("/machines", { token: "synthetic-probe", timeout: 0 }).catch((error: unknown) => error);
  setToken("synthetic-owner-b");
  answer(new Response("<html>sign in</html>", { status: 401, headers: { "Content-Type": "text/html" } }));
  await probe;
  expect(reloadForSignIn).toHaveBeenCalledOnce();
});

it.each(["html 401", "redirect", "JSON 401"])("fences %s for a retired context while preserving current behavior", async (kind) => {
  const response = () => kind === "html 401"
    ? new Response("<html>sign in</html>", { status: 401, headers: { "Content-Type": "text/html" } })
    : kind === "redirect" ? new Response(null, { status: 302 }) : Response.json({ error: "invalid token" }, { status: 401 });
  const unauthorized = vi.fn(); handleUnauthorized(unauthorized);
  let current = true;
  const options = { token: getToken(), tokenOwner: credentialOwner(), isAuthContextCurrent: () => current, timeout: 0 };
  const retired = api("/machines", options).catch((error: unknown) => error);
  expect(vi.mocked(fetch).mock.calls[0][1]).not.toHaveProperty("isAuthContextCurrent");
  current = false; answer(response()); await retired;
  expect(unauthorized).not.toHaveBeenCalled();
  expect(reloadForSignIn).not.toHaveBeenCalled();
  current = true;
  const fresh = api("/machines", options).catch((error: unknown) => error);
  answer(response()); await fresh;
  expect(unauthorized).toHaveBeenCalledTimes(kind === "JSON 401" ? 1 : 0);
  expect(reloadForSignIn).toHaveBeenCalledTimes(kind === "JSON 401" ? 0 : 1);
});

// The visualization fragment route answers 200 text/html on purpose (#10321): its opt-out must neither raise the edge
// interception error nor reload the page, while every other /api route keeps the guard.
it("does not treat the visualization route's own HTML answer as an edge interception", async () => {
  const guarded = apiBlob("/sessions/m/s/items/i1/visualization", { token: getToken(), timeout: 0 })
    .catch((error: unknown) => error);
  answer(new Response("<html>sign in</html>", { status: 200, headers: { "Content-Type": "text/html" } }));
  expect(await guarded).toBeInstanceOf(Error);
  expect(reloadForSignIn).toHaveBeenCalledOnce();

  vi.mocked(reloadForSignIn).mockClear();
  const optedIn = apiBlob("/sessions/m/s/items/i1/visualization", { token: getToken(), timeout: 0, allowHtmlResponse: true });
  answer(new Response("<div>chart</div>", { status: 200, headers: { "Content-Type": "text/html; charset=utf-8" } }));
  const blob = await optedIn;
  expect(blob.type).toBe("text/html;charset=utf-8");
  expect(blob.size).toBe("<div>chart</div>".length);
  expect(reloadForSignIn).not.toHaveBeenCalled();
});

it.each([
  { label: "302 redirect", response: () => new Response(null, { status: 302 }) },
  { label: "511 network auth required", response: () => new Response("<html>sign in</html>", { status: 511, headers: { "Content-Type": "text/html" } }) },
])("throws a dedicated edge-auth ApiError with code and localized message on $label", async ({ response }) => {
  vi.mocked(reloadForSignIn).mockReturnValueOnce(true);
  const pending = api("/sessions/hub/c1/messages", { method: "POST", json: { text: "hello" }, token: getToken(), timeout: 0 })
    .catch((error: unknown) => error);
  answer(response());
  const err = await pending;
  expect(err).toBeInstanceOf(ApiError);
  expect(isEdgeAuthError(err)).toBe(true);
  expect((err as ApiError).code).toBe(EDGE_AUTH_ERROR_CODE);
  expect((err as ApiError).body.reloading).toBe(true);
  expect((err as ApiError).message).toBe(t("lib-api.edge_auth_expired"));
  expect((err as ApiError).message).not.toBe(t("lib-api.hub_no_response"));
  expect(errorText(err)).toBe(t("lib-api.edge_auth_expired"));
  expect(reloadForSignIn).toHaveBeenCalledOnce();
});

it("does not misclassify an interrupted 403 body stream as edge sign-in interception", async () => {
  const broken = new Response(new ReadableStream<Uint8Array>({
    start(controller) { controller.enqueue(new TextEncoder().encode('{"code":')); },
    pull(controller) { controller.error(new TypeError("connection lost")); },
  }), { status: 403 });
  const pending = api("/sessions/hub/c1/messages", { method: "POST", json: { text: "hello" }, token: getToken(), timeout: 0 })
    .catch((error: unknown) => error);
  answer(broken);
  const err = await pending;
  expect(err).toBeInstanceOf(ApiError);
  expect(isEdgeAuthError(err)).toBe(false);
  expect((err as ApiError).status).toBe(403);
  expect((err as ApiError).bodyReadFailed).toBe(true);
  expect(reloadForSignIn).not.toHaveBeenCalled();
});
