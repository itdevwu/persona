// A picture in a chat whose load fails is not left as the browser's broken-image icon (#39379): a passing failure (the
// computer reconnecting, a 5xx) is tried again and the picture shows without a reload; a picture that is gone draws the
// app's own placeholder, which still opens the viewer. Real Chromium, so the broken state is the browser's own.
import { AT, MACHINE, MAIN_ID, PNG_1X1, expect, test } from "./fixtures/mock-hub";

const PICTURE = "u1-img";
const imagePath = `/sessions/${MACHINE.id}/${MAIN_ID}/items/${PICTURE}/image`;
const ITEMS = [
  { id: "u1", seq: 1, role: "user", kind: "text", text: "This selection is hard to see", ts: AT },
  { id: PICTURE, seq: 1, role: "user", kind: "image", image: { mime: "image/png", lazy: true }, ts: AT },
  { id: "a1", seq: 2, role: "assistant", kind: "text", text: "I will make the selected row stand out more.", ts: AT },
];

/** The chat with one picture whose image route answers `fail` (a status) to its first `times` requests, then the picture. */
function scenario(fail: number, times: number) {
  let asked = 0;
  return {
    asked: () => asked,
    options: {
      features: ["url_sign"],
      api: ({ path, method, body, search }: { path: string; method: string; body: unknown; search: string }) => {
        if (method === "POST" && path === "/auth/url-sign") {
          const urls = (body as { urls: string[] }).urls.map((u) => `${u}${u.includes("?") ? "&" : "?"}sig=e2e`);
          return { body: { urls, expires_at: new Date(Date.parse(AT) + 5 * 60_000).toISOString() } };
        }
        if (path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return { body: { items: ITEMS, has_more: false } };
        if (path === imagePath) {
          asked++;
          if (asked <= times) return { status: fail, body: { error: "unavailable", search } };
          return { body: PNG_1X1, contentType: "image/png" };
        }
        return undefined;
      },
    },
  };
}

/** The console's "Failed to load resource" lines for the picture's URLs are expected here. */
function expectFailedLoads(baseURL: string, status: 404 | 502) {
  const url = `${baseURL}/api/v1${imagePath}`;
  for (const description of [url, `${url}?sig=e2e`]) test.info().annotations.push({ type: `expected-http-${status}`, description });
}

const picture = (page: import("@playwright/test").Page) => page.locator("[data-user-bubble] [data-photo-grid] img");

test("a message picture whose load failed is tried again and shows without a reload", async ({ openApp, baseURL }) => {
  expectFailedLoads(baseURL!, 502);
  const { asked, options } = scenario(502, 2);
  const page = await openApp(options);
  await expect(picture(page)).toHaveCount(1);
  await expect.poll(() => picture(page).evaluate((img: HTMLImageElement) => img.complete && img.naturalWidth > 0), { timeout: 15_000 }).toBe(true);
  expect(asked()).toBeGreaterThan(2);
  await expect(page.locator("[data-user-bubble] [data-picture-failed]")).toHaveCount(0);
});

test("a picture that is gone draws the app's placeholder, not the browser's broken icon, and still opens the viewer", async ({ openApp, baseURL }) => {
  expectFailedLoads(baseURL!, 404);
  const { options } = scenario(404, 1_000);
  const page = await openApp(options);
  const placeholder = page.locator("[data-user-bubble] [data-photo-grid] [data-picture-failed]");
  await expect(placeholder).toBeVisible({ timeout: 15_000 });
  // no <img> in the bubble that asked for its picture and got none
  const broken = await page.locator("[data-user-bubble] img").evaluateAll((imgs) =>
    (imgs as HTMLImageElement[]).filter((img) => img.getAttribute("src") && img.complete && img.naturalWidth === 0).length);
  expect(broken).toBe(0);
  await placeholder.click();
  await expect(page.getByRole("dialog")).toBeVisible();
});
