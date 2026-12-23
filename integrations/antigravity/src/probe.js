import{closeSync,existsSync,openSync,readdirSync,readSync,statSync}from"node:fs";import{join}from"node:path";import{DatabaseSync}from"node:sqlite";import{RpcError}from"../../runtime-sdk/index.js";const INCOMPATIBLE="agy_incompatible",VERIFIED_AGY="1.5.18",NATIVE_PORT_LINE=/random port at (\d+) for HTTP(?:\r?\n|$)/m,NATIVE_TIMEOUT=/\btimed out\b/i,NATIVE_METHODS=Object.freeze(["GetCascadeTrajectory","GetCascadeTrajectorySteps"]),SUMMARY_COLUMNS=Object.freeze(["conversation_id","status","not_fully_idle","killed","step_count","title","workspace_uris","last_modified_time"]),STEP_FIELDS=Object.freeze({step_index:"number",type:"string",source:"string",status:"string",created_at:"string"}),PROBE_CASCADE="00000000-0000-0000-0000-000000000000",TRANSCRIPT_WINDOW=256*1024,PROBLEMS=new Set(["incompatible","unreachable"]),result=(surface,state,detail="")=>({surface,state,detail});function nativePortOf(text){const port=Number(NATIVE_PORT_LINE.exec(text||"")?.[1]);return port>0&&port<=65535?port:0}function nativeMethodMissing(version,method,status){return Object.assign(new Error(`agy ${version||"(unknown version)"} no longer serves ${method} on its language server (HTTP ${status})`),{code:INCOMPATIBLE})}function probeSummaries(agyDir){const path=join(agyDir,"conversation_summaries.db");if(!existsSync(path))return result("summaries","absent","no conversation_summaries.db yet");let db;try{db=new DatabaseSync(path,{readOnly:!0}),db.exec("PRAGMA query_only = 1; PRAGMA busy_timeout = 50");const columns=new Set(db.prepare("SELECT name FROM pragma_table_info(?)").all("conversation_summaries").map(row=>row.name));if(!columns.size)return db.prepare("SELECT count(*) AS n FROM sqlite_master WHERE type = 'table'").get().n?result("summaries","incompatible","conversation_summaries.db has no conversation_summaries table"):result("summaries","absent","conversation_summaries.db has no tables yet");const missing=SUMMARY_COLUMNS.filter(column=>!columns.has(column));return missing.length?result("summaries","incompatible",`conversation_summaries is missing ${missing.join(", ")}`):result("summaries","ok")}catch(error){return result("summaries","unverified",`conversation_summaries.db unreadable: ${error.errstr||error.code||error.message}`)}finally{db?.close()}}function stepProblems(step){return!step||typeof step!="object"||Array.isArray(step)?["not an object"]:Object.entries(STEP_FIELDS).filter(([field,type])=>typeof step[field]!==type).map(([field])=>field)}function readWindow(file,size,fromEnd){const length=Math.min(size,TRANSCRIPT_WINDOW),buf=Buffer.alloc(length),fd=openSync(file,"r");try{return buf.subarray(0,readSync(fd,buf,0,length,fromEnd?size-length:0)).toString("utf8")}finally{closeSync(fd)}}function edgeLines(file){const{size}=statSync(file),head=readWindow(file,size,!1),tail=size>TRANSCRIPT_WINDOW?readWindow(file,size,!0):head,lines=[],firstEnd=head.indexOf(`
`);firstEnd>0&&lines.push(head.slice(0,firstEnd));const end=tail.lastIndexOf(`
`);if(end>0){const complete=tail.slice(0,end),lastStart=complete.lastIndexOf(`
`);(lastStart>=0||size<=TRANSCRIPT_WINDOW)&&lines.push(complete.slice(lastStart+1))}return[...new Set(lines.filter(line=>line.trim()))]}function newestTranscript(agyDir){const brain=join(agyDir,"brain");let entries;try{entries=readdirSync(brain,{withFileTypes:!0})}catch{return}let newest;for(const entry of entries)if(entry.isDirectory())for(const name of["transcript_full.jsonl","transcript.jsonl"]){const file=join(brain,entry.name,".system_generated","logs",name);let info;try{info=statSync(file)}catch{continue}info.size>0&&(!newest||info.mtimeMs>newest.mtimeMs)&&(newest={file,mtimeMs:info.mtimeMs});break}return newest?.file}function probeTranscripts(agyDir,file=newestTranscript(agyDir)){if(!file)return result("transcripts","absent","no transcript exports yet");let lines;try{lines=edgeLines(file)}catch(error){return result("transcripts","unverified",`transcript export unreadable: ${error.code||error.message}`)}if(!lines.length)return result("transcripts","unverified","no complete step within 256 KiB of either end");for(const line of lines){let step;try{step=JSON.parse(line)}catch{return result("transcripts","incompatible","a transcript export line is not JSON")}const missing=stepProblems(step);if(missing.length)return result("transcripts","incompatible",`a transcript step lacks ${missing.join(", ")}`)}return result("transcripts","ok")}function remoteProbeLookupFailed(error){const message=String(error?.message||""),lookup=`looking up conversation ${PROBE_CASCADE}`;return error?.code==="unavailable"&&(message.includes(`${lookup} on the remote agent proxy`)||message.includes(lookup)&&message.includes("remote:getConversation")&&(message.includes(`?conversationId=${PROBE_CASCADE}`)||message.includes(`&conversationId=${PROBE_CASCADE}`)))}async function probeNative(acp,{waitMs=2e4,pollMs=250,isStopped=()=>!1}={}){const deadline=Date.now()+waitMs;let text=acp.nativeLog();for(!nativePortOf(text)&&typeof acp.startNative=="function"&&(await acp.startNative()?.catch(()=>{}),text=acp.nativeLog());!nativePortOf(text)&&Date.now()<deadline&&!isStopped();)await new Promise(resolve=>setTimeout(resolve,pollMs)),text=acp.nativeLog();if(!nativePortOf(text))return isStopped()?result("native","unverified","the agy process ended before it was probed"):text.trim()?result("native","incompatible",`agy's log no longer announces its language server port ("random port at N for HTTP")`):result("native","unverified","agy wrote nothing to its log file");for(const method of NATIVE_METHODS)try{await acp.nativeRequest(method,{cascadeId:PROBE_CASCADE,disableRehydration:!0})}catch(error){if(error?.code==="not_found"||error?.code==="permission_denied"||remoteProbeLookupFailed(error))continue;return error?.code===INCOMPATIBLE?result("native","incompatible",error.message):isStopped()?result("native","unverified","the agy process ended before it was probed"):error?.code==="ETIMEDOUT"||error?.code==="deadline_exceeded"||NATIVE_TIMEOUT.test(String(error?.message||error))?result("native","unverified",`${method}: ${error?.message||error}`):result("native","unreachable",`${method}: ${error?.message||error}`)}return result("native","ok")}function versionAbove(version,reference){const parse=v=>String(v).split(/[.-]/).slice(0,3).map(part=>Number.parseInt(part,10)),a=parse(version),b=parse(reference);if(a.some(Number.isNaN))return!1;for(let i=0;i<3;i++)if((a[i]||0)!==(b[i]||0))return(a[i]||0)>(b[i]||0);return!1}function compatVerdict(version,results){const name=`agy ${version||"(unknown version)"}`,problems=results.filter(entry=>PROBLEMS.has(entry.state));if(problems.length){const what=problems.map(entry=>`${entry.surface}: ${entry.detail}`).join("; ");return{version,ok:!1,problems,results,line:`${name} is not compatible with this Persona Antigravity runtime: ${what}. Update Persona, or keep the agy version that last passed scripts/test/agy-live-smoke.mjs.`}}const notes=results.filter(entry=>entry.state!=="ok").map(entry=>`${entry.surface} ${entry.state}: ${entry.detail}`);return versionAbove(version,VERIFIED_AGY)&&notes.push(`newer than ${VERIFIED_AGY}, the last version scripts/test/agy-live-smoke.mjs passed`),{version,ok:!0,problems,results,line:`${name} compatibility: ${results.map(entry=>`${entry.surface} ${entry.state}`).join(", ")}${notes.length?` (${notes.join("; ")})`:""}`}}function incompatibleError(verdict){return new RpcError(verdict.line,INCOMPATIBLE,{delivered:"none",version:verdict.version,surfaces:verdict.problems.map(({surface,state,detail})=>({surface,state,detail}))})}function conclusive(verdict){return!!verdict&&verdict.results.every(entry=>entry.state==="ok"||entry.state==="incompatible")}
function createCompatProbe({ agyDir, log = () => {}, portWaitMs, pollMs }) {
  let binaryGen, current, stopped = false, order = 0, resetAt = 0;

  function reset(nextGen = (binaryGen ?? 0) + 1) {
    binaryGen = nextGen;
    current = undefined;
    resetAt = ++order;
  }

  async function run(acp, state) {
    const proc = acp.proc;
    const stale = () => stopped || current !== state || acp.proc !== proc ||
      (acp.agentVersion || "") !== state.version;
    const files = [probeSummaries(agyDir), probeTranscripts(agyDir)];
    const native = await probeNative(acp, { waitMs: portWaitMs, pollMs, isStopped: stale });
    if (stale()) return;
    const verdict = compatVerdict(state.version, [native, ...files]);
    if (verdict.line !== state.lastLine) log(verdict.line);
    state.lastLine = verdict.line;
    if (conclusive(verdict)) state.kept = verdict;
    return verdict;
  }

  async function observe(acp, start = false) {
    if (stopped) return;
    binaryGen ??= acp.binaryGen ?? 0;
    const gen = binaryGen, observed = ++order;
    if (acp.binaryGen != null && acp.binaryGen !== gen) return;
    if (start) await acp.ensureStarted();
    const proc = acp.proc;
    try { await acp.readyPromise; } catch { return; }
    if (stopped || observed < resetAt || gen !== binaryGen || !proc || proc !== acp.proc) return;
    const version = acp.agentVersion || "";
    if (current && (observed < current.observed || acp.sequence < current.sequence) && current.version !== version) return;
    if (current?.version !== version) current = { version };
    const state = current;
    state.observed = Math.max(observed, state.observed ?? 0);
    state.sequence = Math.max(acp.sequence ?? 0, state.sequence ?? 0);
    if (state.kept) return state.kept;
    state.flight ??= run(acp, state).catch(error => {
      if (current === state) log(`agy compatibility probe failed: ${error?.message || error}`);
    }).finally(() => { state.flight = undefined; });
    return state.flight;
  }

  return {
    observe,
    verdict: acp => observe(acp, true),
    currentVerdict(gen = binaryGen, version = current?.version) {
      if (gen === binaryGen && version === current?.version) return current?.kept;
    },
    reset,
    stop() { stopped = true; reset(); },
  };
}
export{INCOMPATIBLE,NATIVE_METHODS,NATIVE_PORT_LINE,PROBE_CASCADE,STEP_FIELDS,SUMMARY_COLUMNS,VERIFIED_AGY,compatVerdict,conclusive,createCompatProbe,incompatibleError,nativeMethodMissing,nativePortOf,newestTranscript,probeNative,probeSummaries,probeTranscripts,stepProblems};
