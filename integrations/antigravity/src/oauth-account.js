import { createHash } from "node:crypto";
import { NativeOAuthRecovery } from "./pool.js";

const stampTag = stamp => createHash("sha256").update(String(stamp)).digest("hex").slice(0, 8);

export function createOAuthAccount({ read, workers, stopped, checkMs, graceMs, guardMs, replace, changed, log }) {
  const retired = new Map();
  let flight, checkedAt = 0, readOrder = 0, confirmedOrder = 0;
  const account = {
    signIn: { stamp: undefined, recovery: new NativeOAuthRecovery() },
    get recovery() { return account.signIn.recovery; },
    staleThrough: 0,
    staleCause: "",
    troubleAt: -Infinity,
    async readStamp() {
      try { return await read(); } catch { return null; }
    },
    noteProcess(acp) {
      const credential = acp.credential = {
        sequence: acp.sequence, stamp: undefined,
        get current() {
          return !this.stale && this.stamp != null && this.stamp === account.signIn.stamp &&
            acp.authRecovery === account.recovery;
        },
      };
      const order = ++readOrder;
      credential.ready = account.readStamp().then(stamp => {
        if (stamp == null || stopped() || !acp.proc || acp.credential !== credential ||
            acp.sequence !== credential.sequence || credential.stale) return;
        credential.stamp = stamp;
        if ((order < confirmedOrder && stamp !== account.signIn.stamp) ||
            (retired.has(stamp) && hasOtherStamp(stamp))) return;
        if (confirm(stamp, order)) changed({ stamp, resetUsage: true });
        acp.authRecovery = account.recovery;
      });
    },
    prune(now = Date.now()) {
      for (const [stamp, entry] of retired) {
        for (const ref of entry.procs) {
          if (ref.acp.sequence !== ref.sequence || !ref.acp.proc && !ref.acp.dying?.size) entry.procs.delete(ref);
        }
        if (entry.procs.size) continue;
        entry.drainedAt ||= now;
        if (now - entry.drainedAt >= guardMs && (!entry.reverted || !hasOtherStamp(stamp))) retired.delete(stamp);
      }
    },
    check(force) {
      if (flight) return flight;
      const startedAt = Date.now();
      if (stopped() || !force && (checkMs <= 0 || startedAt - checkedAt < checkMs ||
          !workers().some(acp => acp.proc && acp.credential))) return;
      checkedAt = startedAt;
      const order = ++readOrder;
      flight = account.readStamp().then(stamp => {
        if (stamp == null || stopped() || (order < confirmedOrder && stamp !== account.signIn.stamp)) return;
        const now = Date.now();
        account.prune(now);
        const previous = retired.get(stamp);
        if (previous && (previous.procs.size || previous.reverted || now - previous.drainedAt < guardMs)) {
          if (!previous.reverted) changed({ resetUsage: true });
          previous.reverted = true;
          if (!previous.warned) {
            previous.warned = true;
            log(`agy sign-in reverted to retired stamp ${stampTag(stamp)} (preserving ${stampTag(previous.supersededBy)}); ignoring likely stale-process token refresh`);
          }
          for (const { acp, sequence } of previous.procs) {
            if (acp.proc && acp.sequence === sequence && !acp.recycling) replace(acp);
          }
          if (hasOtherStamp(stamp)) return;
          if (confirm(stamp, order)) changed({ stamp, resetUsage: true });
          return account.signIn;
        }
        for (const [oldStamp, entry] of retired) {
          if (oldStamp === stamp) continue;
          entry.reverted = entry.warned = false;
          if (entry.drainedAt && startedAt > entry.drainedAt && !entry.procs.size) retired.delete(oldStamp);
        }
        account.prune(now);
        let count = 0, shared = false;
        for (const acp of workers()) {
          const credential = acp.credential;
          if (!credential || credential.sequence !== acp.sequence) continue;
          if (acp.proc && credential.stamp === undefined) credential.stamp = stamp;
          if (credential.stamp === undefined || credential.stamp === stamp || !acp.proc && !acp.dying?.size) continue;
          rememberRetired(credential.stamp, stamp, acp);
          if (!acp.proc || credential.stale) continue;
          Object.assign(credential, { stale: true, staleAt: now, deadlineAt: now + graceMs });
          count++;
          shared ||= !acp.isAsst;
        }
        const switched = confirm(stamp, order);
        changed({ count, shared, stamp, resetUsage: switched, now });
        return account.signIn;
      }).finally(() => { flight = undefined; });
      return flight;
    },
  };

  function confirm(stamp, order) {
    confirmedOrder = Math.max(order, confirmedOrder);
    if (account.signIn.stamp === stamp) return false;
    const switched = account.signIn.stamp != null;
    // Retired workers and authentication attempts keep their own recovery object.
    account.signIn = { stamp, recovery: switched ? new NativeOAuthRecovery() : account.recovery };
    for (const acp of workers()) {
      if (acp.proc && !acp.credential?.stale && acp.credential?.stamp === stamp) acp.authRecovery = account.recovery;
    }
    return switched;
  }

  function hasOtherStamp(stamp) {
    return workers().some(acp => {
      const credential = acp.credential;
      return acp.proc && credential?.sequence === acp.sequence && !credential.stale &&
        credential.stamp && credential.stamp !== stamp;
    });
  }

  function rememberRetired(stamp, supersededBy, acp) {
    let entry = retired.get(stamp);
    if (entry) {
      retired.delete(stamp);
      retired.set(stamp, entry);
      entry.supersededBy = supersededBy;
      if ([...entry.procs].some(ref => ref.acp === acp && ref.sequence === acp.sequence)) return;
      Object.assign(entry, { drainedAt: 0, reverted: false, warned: false });
    } else {
      if (retired.size >= 16) {
        const evictable = [...retired].find(([, old]) => !old.procs.size && !old.reverted);
        retired.delete(evictable ? evictable[0] : retired.keys().next().value);
      }
      entry = { supersededBy, procs: new Set(), drainedAt: 0, reverted: false, warned: false };
      retired.set(stamp, entry);
    }
    entry.procs.add({ acp, sequence: acp.sequence });
  }

  return account;
}
