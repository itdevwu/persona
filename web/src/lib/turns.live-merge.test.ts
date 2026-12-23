// A running chat's items are put at the end of the list without going through all of it (turns.ts appendLive): the same
// list, item for item and object for object, as merging the whole conversation gives.
import { describe, expect, it } from "vitest";
import { mergeItems, withoutOldest } from "./turns";
import type { Item } from "./types";

const at = (seq: number) => new Date(Date.UTC(2026, 10, 1) + seq * 1000).toISOString();
const item = (id: string, seq: number, more: Partial<Item>): Item => ({ id, seq, ts: at(seq), role: "assistant", kind: "text", ...more }) as Item;
const say = (seq: number, text = `Answer ${seq}`, more: Partial<Item> = {}) => item(`a${seq}#0`, seq, { text, ...more });
const ask = (seq: number, text = `Ask ${seq}`, more: Partial<Item> = {}) => item(`u${seq}#0`, seq, { role: "user", text, client_msg_id: `m${seq}`, ...more });
const use = (seq: number, more: Partial<Item> = {}) => item(`c${seq}#0`, seq, { kind: "tool_use", tool_name: "Bash", tool_use_id: `t${seq}`, tool_input: { command: "ls" }, ...more });
const result = (seq: number, of: number, more: Partial<Item> = {}) => item(`r${seq}#0`, seq, { role: "user", kind: "tool_result", tool_use_id: `t${of}`, text: "ok", ...more });
const think = (seq: number) => item(`h${seq}#0`, seq, { kind: "thinking", text: "Hm" });
const fold = (seq: number, through: number, more: Record<string, unknown> = {}) =>
  item(`f${seq}#0`, seq, { kind: "fold", text: undefined, fold: { through_seq: through, items: through - seq + 1, tools: 1, ...more } as Item["fold"] });

/** The whole conversation merged, as before: a list mergeItems did not make goes the long way. */
const whole = (have: Item[], batch: Item[]) => mergeItems([...have], batch);

/** The two lists hold equal items in the same order, and keep the same ones of `have`'s objects. */
function same(have: Item[], fast: Item[], slow: Item[]) {
  expect(fast).toEqual(slow);
  const old = new Set(have);
  expect(fast.map((it) => old.has(it))).toEqual(slow.map((it) => old.has(it)));
}

// A small repeatable generator (mulberry32): a failure names its seed.
function random(seed: number) {
  return () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/** What a hub may send next: mostly the turn going on, and everything that is not. */
function nextBatch(rand: () => number, have: Item[], clock: { seq: number }): Item[] {
  const pick = <T,>(list: readonly T[]) => list[Math.floor(rand() * list.length)];
  const fresh = (): Item => {
    const seq = (clock.seq += rand() < 0.15 ? 0 : 1 + Math.floor(rand() * 2)); // two blocks can share a line
    const part = Math.floor(rand() * 3);
    const kind = rand();
    const made = kind < 0.35 ? use(seq) : kind < 0.65 ? result(seq, Math.max(1, seq - 1)) : kind < 0.75 ? think(seq) : kind < 0.95 ? say(seq) : ask(seq, "More", rand() < 0.3 ? { queued: true } : {});
    return { ...made, id: `${made.id.split("#")[0]}#${part}` };
  };
  const batch: Item[] = [];
  for (let n = 1 + Math.floor(rand() * 3); n > 0; n--) {
    const what = rand();
    if (what < 0.6 || !have.length) batch.push(fresh());
    else if (what < 0.75) batch.push({ ...pick(have.slice(-6)), text: `Edited ${Math.floor(rand() * 3)}` }); // a block still being written
    else if (what < 0.82) batch.push({ ...pick(have) }); // sent again after a reconnect
    else if (what < 0.86) batch.push({ ...pick(have), seq: clock.seq + 1 }); // it moved
    else if (what < 0.9) batch.push(say(1 + Math.floor(rand() * Math.max(1, clock.seq)), "Late")); // from the middle
    else if (what < 0.93) batch.push({ ...pick(have), withdrawn: true });
    else {
      const from = 1 + Math.floor(rand() * Math.max(1, clock.seq));
      batch.push(fold(from, from + Math.floor(rand() * 12), rand() < 0.3 ? { supervision_user: true } : rand() < 0.3 ? { owner_alert: "attempt" } : {}));
    }
  }
  return batch;
}

describe("a live batch (appendLive)", () => {
  it("gives what merging the whole conversation gives, whatever arrives", { timeout: 60_000 }, () => {
    for (let seed = 1; seed <= 1500; seed++) {
      const rand = random(seed), clock = { seq: 0 };
      let have = mergeItems([], nextBatch(rand, [], clock));
      for (let step = 0; step < 30; step++) {
        const batch = nextBatch(rand, have, clock);
        const next = mergeItems(have, batch), slow = whole(have, batch);
        try {
          same(have, next, slow);
          if (rand() < 0.1) same(have, mergeItems(have, batch), slow); // an interrupted render merges it again
        } catch (error) {
          throw new Error(`seed ${seed}, step ${step}: ${JSON.stringify(batch)}`, { cause: error });
        }
        have = next;
        if (rand() < 0.15 && have.length > 4) { // the page and its cache drop the oldest items
          const cut = withoutOldest(have, 1 + Math.floor(rand() * 3));
          expect(cut).toEqual(have.slice(have.length - cut.length));
          have = cut;
        }
      }
    }
  });

  // Each case is one the short way would get wrong: the whole conversation has to be merged.
  const chat = () => mergeItems([], [ask(1), fold(2, 9), say(10), ask(11), use(12), result(13, 12), say(20)]);
  it.each<[string, () => [Item[], Item[]]]>([
    ["a fold comes in", () => [chat(), [fold(12, 13)]]],
    ["a fold came in at the end", () => [mergeItems(chat(), [fold(21, 30)]), [use(25)]]],
    // the message at 5 parts the fold from the step at 8; sent again as 20, it is there alone, and the fold's work is out
    ["a person's message comes in", () => [mergeItems([], [ask(1), fold(2, 12), ask(5), use(8)]), [ask(20, "Ask 5", { client_msg_id: "m5" })]]],
    ["a person's picture turns out to be a tool's", () => {
      const picture = item("p5#0", 5, { role: "user", kind: "image" });
      return [mergeItems([], [ask(1), fold(2, 12), picture, use(8)]), [{ ...picture, tool_use_id: "t9" }]];
    }],
    ["an item belongs further up", () => [chat(), [think(15)]]],
    ["an item belongs inside a fold at the end", () => [mergeItems([], [ask(1), fold(2, 30)]), [use(14)]]],
    ["an item moved", () => [chat(), [{ ...use(12), seq: 25 }]]],
    ["an item is of another kind now", () => [mergeItems([], [ask(1), fold(2, 9), item("n5#0", 5, { kind: "notice", text: "Note" })]), [use(5, { id: "n5#0" })]]],
    ["an item is another's now", () => [mergeItems([], [ask(1), fold(2, 9), item("s5#0", 5, { role: "system", text: "Note" })]), [say(5, "Said", { id: "s5#0" })]]],
    ["a fold is replaced by the work it stood for", () => [chat(), [{ ...say(2, "Unfolded"), id: "f2#0" }]]],
    ["the oldest items were cut through one line", () => {
      const cut = withoutOldest(mergeItems([], [ask(4), fold(4, 9), use(5)]), 1);
      return [cut, [use(20)]];
    }],
  ])("merges the whole conversation when %s", (_when, make) => {
    const [have, batch] = make();
    same(have, mergeItems(have, batch), whole(have, batch));
  });

  it("merges the whole conversation when the list is not one mergeItems made", () => {
    expect(mergeItems([say(3), fold(2, 9), ask(1)], [say(20)]).map((it) => it.id)).toEqual(["u1#0", "a3#0", "a20#0"]);
  });

  it("keeps the list itself when the batch changes nothing, and each untouched item's object", () => {
    const have = mergeItems([], [ask(1), use(2), result(3, 2), say(4)]);
    expect(mergeItems(have, [{ ...have[2] }, { ...have[3] }])).toBe(have);
    expect(mergeItems(have, [{ ...have[3], text: "Edited" }, { ...have[3] }])).toBe(have);
    const next = mergeItems(have, [{ ...have[3], text: "Edited" }, use(5)]);
    expect(next.slice(0, 3).every((it, i) => it === have[i])).toBe(true);
    expect(next.map((it) => it.text ?? it.kind)).toEqual(["Ask 1", "tool_use", "ok", "Edited", "tool_use"]);
    expect(have).toHaveLength(4);
  });

  it("takes a fold's work back out when a step of it arrives, and folds the turn when the fold does", () => {
    const folded = mergeItems([], [ask(1), fold(2, 9), say(10)]);
    expect(mergeItems(folded, [use(5)]).map((it) => it.kind)).toEqual(["text", "tool_use", "text"]);
    const open = mergeItems(folded, [use(11), result(12, 11)]);
    expect(open.map((it) => it.kind)).toEqual(["text", "fold", "text", "tool_use", "tool_result"]);
  });

  it("costs the same however long the chat and however many batches wait: a hundred read no more of it than one", () => {
    let reads = 0;
    const counted = (it: Item) => new Proxy(it, { get(target, key, self) { reads++; return Reflect.get(target, key, self) as unknown; } });
    const reading = (work: () => void) => { reads = 0; work(); return reads; };
    const chat = (length: number) => {
      const list = mergeItems([], Array.from({ length }, (_, i) => counted(i % 20 ? (i % 2 ? use(i + 1) : result(i + 1, i)) : ask(i + 1))));
      return mergeItems(list, [use(length + 1)]); // the first live item counts the list once
    };
    const live = (from: number, count: number) => Array.from({ length: count }, (_, i) => [use(from + 2 * i), result(from + 2 * i + 1, from + 2 * i)]);
    for (const length of [500, 5000]) {
      const have = chat(length);
      expect(reading(() => live(length + 2, 100).reduce(mergeItems, have))).toBeLessThan(length * 2); // at most one look at each
      const one = chat(length);
      expect(reading(() => live(length + 2, 1).reduce(mergeItems, one))).toBeLessThan(10);
    }
  });
});
