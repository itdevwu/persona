import { describe, expect, it } from "vitest";
import {
  addBody, addedUnder, addErrorText, addStage, canAddComputer, canConfirmComputer, COMPUTER_NAME_MAX, confirmStage, defaultComputerName, linuxCommand, machineErrorText, neverConnected, pairCommand, pendingToConfirm, uniqueComputerName, windowsCommand,
} from "./add-computer";
import { ApiError } from "./api";
import type { Machine } from "./types";

const PAIR = "persona://link?url=https%3A%2F%2Fhub.example.com&token=jp_x&machine=mac";
const m = (over: Partial<Machine> = {}): Machine => ({ id: "mac", name: "我的 MacBook", online: false, ...over });

describe("canAddComputer", () => {
  it("needs the hub to say machines_add; an old hub, or one that said nothing, has no 添加电脑", () => {
    expect(canAddComputer(["machine_trust", "machines_add"])).toBe(true);
    expect(canAddComputer(["machine_trust"])).toBe(false);
    expect(canAddComputer([])).toBe(false);
  });
});

describe("defaultComputerName", () => {
  it("returns a localized friendly default name for each supported system within the 40-char limit", () => {
    expect(defaultComputerName("mac")).toBe("我的 Mac");
    expect(defaultComputerName("linux")).toBe("我的 Linux 电脑");
    expect(defaultComputerName("windows")).toBe("我的 Windows 电脑");
    for (const os of ["mac", "linux", "windows"] as const) {
      expect(defaultComputerName(os)).not.toContain("machines-addcomputer.");
      expect(defaultComputerName(os).length).toBeLessThanOrEqual(40);
    }
  });

  it("avoids the names the list already has and numbers the next free one", () => {
    const listed = (...names: string[]): Machine[] => names.map((name, i) => ({ id: `m${i}`, name, online: false }));
    expect(defaultComputerName("mac", [])).toBe("我的 Mac");
    expect(defaultComputerName("mac", listed("别的电脑"))).toBe("我的 Mac");
    expect(defaultComputerName("mac", listed("我的 Mac"))).toBe("我的 Mac 2");
    expect(defaultComputerName("mac", listed("我的 Mac", "我的 Mac 2"))).toBe("我的 Mac 3");
    // only the names of the same system's default are numbered: another system's default does not push this one along
    expect(defaultComputerName("linux", listed("我的 Mac", "我的 Linux 电脑"))).toBe("我的 Linux 电脑 2");
  });

  it("counts a pending, an online and an offline computer alike", () => {
    const pending: Machine = { id: "a", name: "我的 Mac", online: false, trust: "pending" };
    const online: Machine = { id: "b", name: "我的 Mac", online: true };
    const offline: Machine = { id: "c", name: "我的 Mac", online: false };
    expect(defaultComputerName("mac", [pending])).toBe("我的 Mac 2");
    expect(defaultComputerName("mac", [online])).toBe("我的 Mac 2");
    expect(defaultComputerName("mac", [offline])).toBe("我的 Mac 2");
    expect(defaultComputerName("mac", [pending, { ...online, name: "我的 Mac 2" }, { ...offline, name: "我的 Mac 3" }])).toBe("我的 Mac 4");
  });

  it("compares trimmed and case-insensitively, so a padded or differently cased name is the same name", () => {
    for (const name of ["  我的 Mac  ", "我的 mac", " 我的 MAC "]) expect(defaultComputerName("mac", [m({ name })])).toBe("我的 Mac 2");
  });

  it("stays within the hub's 40-character limit by shortening the base name for the suffix", () => {
    const name = defaultComputerName("mac", [m({ id: "a", name: "我的 Mac" }), m({ id: "b", name: "我的 Mac 2", online: true })]);
    expect(name).toBe("我的 Mac 3");
    expect(name.length).toBeLessThanOrEqual(40);
    // a default that already fills the limit: the number replaces the tail, so the whole stays at 40
    const long = uniqueComputerName("A".repeat(40), []);
    expect(long).toBe("A".repeat(40));
    const numbered = uniqueComputerName("A".repeat(40), [m({ name: "A".repeat(40), online: true })]);
    expect(numbered.length).toBe(40);
    expect(numbered).toBe(`${"A".repeat(38)} 2`);
  });
});

describe("uniqueComputerName", () => {
  const listed = (...names: string[]): Machine[] => names.map((name, i) => ({ id: `m${i}`, name, online: false }));

  it("keeps a name nobody has, trimmed", () => {
    expect(uniqueComputerName("  My Mac  ", [])).toBe("My Mac");
    expect(uniqueComputerName("My Mac", listed("Other"))).toBe("My Mac");
  });

  it("numbers up to the first free one, following the same trimming and case rule", () => {
    expect(uniqueComputerName("My Mac", listed("my mac"))).toBe("My Mac 2");
    expect(uniqueComputerName("My Mac", listed("My Mac", "My Mac 2"))).toBe("My Mac 3");
    expect(uniqueComputerName("  My Mac ", listed(" MY MAC ", " my mac 2 "))).toBe("My Mac 3");
  });

  it("holds the 40-character limit by cutting the base, never the number", () => {
    const long = "A".repeat(40);
    // the name a hub holds: the base cut so the number still fits
    const second = `A`.repeat(38) + " 2";
    expect(uniqueComputerName(long, listed(long))).toBe(second);
    expect(uniqueComputerName(long, listed(long, second))).toBe("A".repeat(38) + " 3");
    expect(uniqueComputerName("B".repeat(39), listed("B".repeat(39))).length).toBeLessThanOrEqual(COMPUTER_NAME_MAX);
    expect(uniqueComputerName("B".repeat(39), listed("B".repeat(39))).endsWith(" 2")).toBe(true);
    // inside the limit nothing is cut
    expect(uniqueComputerName("C".repeat(20), listed("C".repeat(20)))).toBe("C".repeat(20) + " 2");
  });
});

describe("addBody", () => {
  it("sends the name as typed, trimmed, and the system", () => {
    expect(addBody("  小林的 MacBook ", "mac")).toEqual({ add: { name: "小林的 MacBook", os: "mac" } });
  });

  it("names the assistant the computer is for, the default's real id too; none leaves it to the hub", () => {
    expect(addBody("Work Mac", "mac", "m-work")).toEqual({ add: { name: "Work Mac", os: "mac", manager: "m-work" } });
    expect(addBody("Home Mac", "mac", "assistant")).toEqual({ add: { name: "Home Mac", os: "mac", manager: "assistant" } });
    expect(addBody("Mac", "mac", undefined)).toEqual({ add: { name: "Mac", os: "mac" } });
  });
});

describe("addedUnder", () => {
  it("says nothing when the computer went where it was asked, or nothing was asked", () => {
    expect(addedUnder("m-work", { manager: "m-work", added: true })).toBeNull();
    expect(addedUnder(undefined, { manager: "m-work", added: true })).toBeNull();
    expect(addedUnder(undefined, { added: true })).toBeNull();
  });

  it("names the manager the reply says when it is another", () => {
    expect(addedUnder("m-work", { manager: "assistant", added: false })).toBe("assistant");
  });

  it("takes a hub without add.manager's new computer as its own assistant's, a reused one as where the list has it", () => {
    expect(addedUnder("m-work", { added: true })).toBe("assistant");
    expect(addedUnder("assistant", { added: true })).toBeNull();
    expect(addedUnder("m-work", {}, "m-home")).toBe("m-home");
    expect(addedUnder("m-work", {}, "m-work")).toBeNull();
    expect(addedUnder("m-work", {})).toBe("assistant");
  });
});

describe("commands", () => {
  it("uses the hub's one install line on Linux, else only the pairing", () => {
    expect(linuxCommand({ pair_url: PAIR, install: { linux: "curl -fsSL https://example.com/install.sh | sh" } })).toEqual({
      line: "curl -fsSL https://example.com/install.sh | sh",
      installs: true,
    });
    expect(linuxCommand({ pair_url: PAIR, command: `persona-link pair '${PAIR}'` })).toEqual({ line: `persona-link pair '${PAIR}'`, installs: false });
  });

  it("builds the pairing line when the hub gave none, and keeps a quote out of the quotes", () => {
    expect(pairCommand({ pair_url: PAIR })).toBe(`persona-link pair '${PAIR}'`);
    expect(pairCommand({ pair_url: "persona://link?x='y" })).toBe("persona-link pair 'persona://link?x=%27y'");
  });

  it("runs persona-link install with personad beside it on Windows (docs/operations/windows.md)", () => {
    expect(windowsCommand(PAIR)).toBe(`.\\persona-link.exe install --personad .\\personad.exe --pair '${PAIR}'`);
  });
});

describe("addStage", () => {
  it("waits while the code lasts, then has expired", () => {
    expect(addStage(m({ trust: "pending" }), 30, true)).toBe("waiting");
    expect(addStage(m({ trust: "pending" }), 0, true)).toBe("expired");
  });

  it("asks once the computer is online and still pending; is done once it is confirmed", () => {
    expect(addStage(m({ online: true, trust: "pending" }), 30, true)).toBe("joined");
    expect(addStage(m({ online: true }), 30, true)).toBe("connected");
  });

  it("keeps waiting for one the list has not had yet, and says gone for one it had", () => {
    expect(addStage(undefined, 30, false)).toBe("waiting");
    expect(addStage(undefined, 0, false)).toBe("expired");
    expect(addStage(undefined, 30, true)).toBe("gone");
  });
});

describe("words", () => {
  it("says each machine error_code in words, nothing for one it does not know", () => {
    for (const code of ["node_service_down", "link_offline", "never_connected", "node_outdated"]) {
      expect(machineErrorText(code)).toMatch(/[一-鿿]/);
      expect(machineErrorText(code)).not.toContain("lib-add-computer.");
    }
    expect(machineErrorText("something_new")).toBe("");
    expect(machineErrorText(undefined)).toBe("");
  });

  it("explains the codes of a refused add, and passes the hub's words for the rest", () => {
    const err = (code: string, message = "hub said so") => new ApiError(409, message, { code, error: message });
    expect(addErrorText(err("tls_required"))).toContain("安全连接");
    expect(addErrorText(err("mesh_member"))).toContain("中心服务器");
    expect(addErrorText(err("too_many_pending"))).toContain("3 台");
    expect(addErrorText(err("exists", "这个 id 已经有了"))).toBe("这个 id 已经有了");
  });

  it("shows the hub's own words for add.manager's refusals, not the generic words for the status", () => {
    const refused = (status: number, code: string, error: string) => new ApiError(status, error, { code, error });
    expect(addErrorText(refused(404, "no_manager", "That assistant isn't on this hub"))).toBe("That assistant isn't on this hub");
    expect(addErrorText(refused(409, "installing", "That assistant is still being installed"))).toBe("That assistant is still being installed");
    expect(addErrorText(refused(503, "assistant_offline", "The computer's assistant is offline"))).toBe("The computer's assistant is offline");
    expect(addErrorText(refused(503, "owners_unknown", "Try again in a moment"))).toBe("Try again in a moment");
    // no words from the hub: the generic ones
    expect(addErrorText(new ApiError(503, "HTTP 503", { code: "owners_unknown" }))).not.toBe("");
    expect(addErrorText(new ApiError(503, "HTTP 503", { code: "owners_unknown" }))).not.toBe("HTTP 503");
  });
});

describe("confirming a computer waiting to be confirmed", () => {
  it("needs the hub to say machine_trust", () => {
    expect(canConfirmComputer(["machine_trust"])).toBe(true);
    expect(canConfirmComputer([])).toBe(false);
  });

  it("asks only once it is online, and follows a confirm or a removal made elsewhere", () => {
    expect(confirmStage(m({ trust: "pending", online: true }))).toBe("joined");
    expect(confirmStage(m({ trust: "pending" }))).toBe("offline");
    expect(confirmStage(m({ online: true }))).toBe("connected");
    expect(confirmStage(undefined)).toBe("gone");
  });

  it("opens the step's computer, else the first one waiting that is online, else the first one waiting", () => {
    const a = m({ id: "a", trust: "pending" });
    const b = m({ id: "b", trust: "pending", online: true });
    const c = m({ id: "c", online: true });
    expect(pendingToConfirm([a, b, c], "a")?.id).toBe("a");
    expect(pendingToConfirm([a, b, c], "c")?.id).toBe("b");
    expect(pendingToConfirm([a, b, c])?.id).toBe("b");
    expect(pendingToConfirm([a, c])?.id).toBe("a");
    expect(pendingToConfirm([c])).toBeUndefined();
  });
});

describe("neverConnected", () => {
  it("is a computer that has not come online once: the hub's never_connected, or one waiting with no last_seen", () => {
    expect(neverConnected(m({ error_code: "never_connected" }))).toBe(true);
    expect(neverConnected(m({ trust: "pending" }))).toBe(true);
    expect(neverConnected(m({ trust: "pending", last_seen: "2026-11-06T09:00:00Z" }))).toBe(false);
    expect(neverConnected(m({ error_code: "link_offline", last_seen: "2026-11-06T09:00:00Z" }))).toBe(false);
    expect(neverConnected(m({ online: true, trust: "pending" }))).toBe(false);
  });
});
