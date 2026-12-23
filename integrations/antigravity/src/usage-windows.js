import { isNativeOAuthChannel, profileIdOf } from "./pool.js";
import { quotaFromUsageCli, usageAccountFromQuota } from "./usage.js";

export function createUsageWindows({
  rt, options, log, keyMode, account, defaultSharedAcp, liveWorker, withAcp, signal,
}) {
  const ttl = options.usageWindowsTtlMs ?? 15 * 60_000;
  const statusTtl = options.usageStatusTtlMs ?? 6 * 60 * 60_000;
  const cliRetryMs = options.usageCliRetryMs ?? 86_400_000;
  let cache = {}, cliRetryAt = 0, noted = false;

  function fresh(maxAge = ttl) {
    return !!cache.sample && Date.now() - Date.parse(cache.sample.sampled_at) < maxAge;
  }

  async function refresh({ acp, allowSpawn = false, allowCli = allowSpawn, force = false, replay = false } = {}) {
    if (profileIdOf(acp?.channelSpec.id) || signal.aborted || !rt.nodeHas("usage_windows")) return;
    if (keyMode()) {
      if (!noted) log("agy usage windows: not available with a Gemini API key provider");
      noted = true;
      return;
    }
    const owner = account();
    const signIn = await owner.check(true);
    if (!signIn || signIn !== owner.signIn || signal.aborted) return;
    if (replay && fresh()) {
      rt.usageWindows(cache.sample);
      return signIn;
    }
    if (cache.flight) return cache.flight;
    if (!force && Date.now() < cache.retryAt) return;
    if (force && !cache.error && fresh(30_000)) return signIn;

    const state = cache;
    const shared = defaultSharedAcp();
    const live = liveWorker(acp);
    const native = isNativeOAuthChannel(shared.channelSpec);
    const target = live ?? (allowSpawn && native ? shared : undefined);
    const current = () => !signal.aborted && state === cache && signIn === owner.signIn;
    const publish = (quota, status) => {
      const sample = usageAccountFromQuota(quota, new Date(), status);
      rt.usageWindows(sample);
      state.sample = sample;
      state.error = undefined;
      state.retryAt = 0;
      return signIn;
    };

    function viaAcp() {
      if (!target) return;
      return withAcp(target, async () => {
        if (!current() || !allowSpawn && (!target.proc || target.recycling)) return;
        if (!target.proc) await target.ensureStarted();
        const credential = target.credential;
        await credential?.ready;
        const valid = () => current() && target.proc && !target.recycling && target.credential === credential &&
          credential?.current && credential.sequence === target.sequence;
        if (!valid()) return;
        const quota = await target.nativeRequest("RetrieveUserQuotaSummary", { request: { forceRefresh: force } });
        if (!valid()) return;
        let status;
        try {
          status = await target.nativeRequest("GetUserStatus", { metadata: {} });
          state.statusError = undefined;
        } catch (error) {
          if (!valid()) return;
          if (state.statusError !== error.message) log(`agy usage status: ${error.message}`);
          state.statusError = error.message;
        }
        if (!valid() || await owner.check(true) !== signIn || !valid()) return;
        if (status) state.status = { value: status, at: Date.now() };
        return publish(quota, status);
      }, true);
    }

    // The CLI returns anonymous quota. Only a recent status from this sign-in can label it.
    async function read() {
      const known = state.status;
      if (live || !allowCli || !native || Date.now() < cliRetryAt ||
          !known || Date.now() - known.at >= statusTtl) return viaAcp();
      let quota;
      try {
        quota = quotaFromUsageCli(await shared.usageCli({ signal }));
      } catch (error) {
        if (!current()) return;
        if (error?.unsupported) {
          cliRetryAt = Date.now() + cliRetryMs;
          log("agy usage windows: this agy has no usage --json, reading through ACP");
        } else if (target) log(`agy usage --json: ${error.message}`);
        else throw error;
        return viaAcp();
      }
      if (current() && await owner.check(true) === signIn && current()) return publish(quota, known.value);
    }

    if (!target && !allowCli) return;
    state.flight = read().catch(error => {
      if (!current() || error?.signInReplaced || target?.closed) return;
      state.retryAt = Date.now() + ttl;
      if (state.error !== error.message) log(`agy usage windows: ${error.message}`);
      state.error = error.message;
    }).finally(() => { state.flight = undefined; });
    return state.flight;
  }

  return {
    fresh, refresh,
    reset() { cache = {}; },
    binaryUpdated() {
      cliRetryAt = 0;
      cache = { sample: cache.sample, status: cache.status };
    },
  };
}
