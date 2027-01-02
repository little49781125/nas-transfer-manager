import { spawn } from "node:child_process";
import { createHash, X509Certificate } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout } from "node:timers/promises";

let raw = "";
for await (const chunk of process.stdin) raw += chunk;
const options = JSON.parse(raw);
const origin = new URL(options.origin);
const localDocker = options.dockerMode === true && options.localDockerAlias === origin.hostname &&
  /^ntm-local-[ab]-[a-f0-9]{12}$/.test(origin.hostname) && Number(origin.port) >= 1024;
if (origin.protocol !== "https:" || origin.hostname !== "127.0.0.1" && !localDocker) throw new Error("Use a disposable loopback node.");
const leaf = new X509Certificate(await readFile(options.cert));
const pin = createHash("sha256").update(leaf.publicKey.export({ type: "spki", format: "der" })).digest("base64");
const chrome = spawn(options.chrome, [
  "--headless=new", "--disable-background-networking", "--no-first-run", "--no-default-browser-check",
  "--disable-extensions", "--remote-debugging-port=0", "--window-size=1280,900",
  "--ignore-certificate-errors-spki-list=" + pin, "--user-data-dir=" + options.profile, "about:blank",
  ...(localDocker ? ["--no-proxy-server", "--host-resolver-rules=MAP " + origin.hostname + " 127.0.0.1"] : []),
], { stdio: "ignore", windowsHide: true });
let ws;
let closeBrowser;
const chromeExited = new Promise(resolve => chrome.once("exit", resolve));
try {
  const portText = await until(async () => readFile(join(options.profile, "DevToolsActivePort"), "utf8").catch(() => ""));
  const port = Number(portText.split("\n")[0]);
  const tabs = await (await fetch("http://127.0.0.1:" + port + "/json/list")).json();
  const page = tabs.find(tab => tab.type === "page");
  ws = new WebSocket(page.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => {
    ws.addEventListener("open", resolve, { once: true });
    ws.addEventListener("error", reject, { once: true });
  });
  let counter = 0;
  const pending = new Map();
  ws.addEventListener("message", event => {
    const reply = JSON.parse(event.data);
    const waiter = pending.get(reply.id);
    if (!waiter) return;
    pending.delete(reply.id);
    if (reply.error) waiter.reject(new Error(reply.error.message));
    else waiter.resolve(reply.result);
  });
  const request = (method, params = {}) => new Promise((resolve, reject) => {
    const id = ++counter;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params }));
  });
  closeBrowser = () => request("Browser.close");
  const evaluate = async expression => {
    const value = await request("Runtime.evaluate", { expression, returnByValue: true });
    if (value.exceptionDetails) throw new Error("Browser expression failed.");
    return value.result.value;
  };
  await request("Page.navigate", { url: options.origin });
  await until(() => evaluate("document.querySelector('#password')?.type === 'password' && document.querySelector('#sign-in button')?.disabled === false"));
  await evaluate("document.querySelector('#password').value = " + JSON.stringify(options.password) +
    ";document.querySelector('#sign-in button').click()");
  try { await until(() => evaluate(options.dockerMode ?
    "document.querySelector('#workspace')?.hidden === false && document.querySelector('#source .node').options.length === 2" :
    "document.querySelector('#workspace')?.hidden === false && " +
    "Array.from(document.querySelectorAll('#source .files button')).some(button => button.title === 'hello-demo-a.txt') && " +
    "document.querySelector('#target .share').value === 'received' && source.identity?.length===64 && target.identity?.length===64"
  )); } catch (error) {
    console.error(await evaluate("JSON.stringify({loginError:document.querySelector('#login-error')?.textContent,workspaceHidden:document.querySelector('#workspace')?.hidden,source:document.querySelector('#source .files')?.textContent,target:document.querySelector('#target .files')?.textContent})"));
    throw error;
  }
  if (options.dockerMode) {
    if (!/^hello-demo-[ab]\.txt$/.test(options.helloName)) throw new Error("Synthetic Docker filename required.");
    if (options.mountedMode) {
      await evaluate("document.querySelector('#discovery').click()");
      await until(()=>evaluate("[...document.querySelectorAll('#discovery-results li')].some(row=>row.querySelector('strong')?.textContent==='ntm_p0b' && row.dataset.state==='candidate')"));
      if(!await evaluate("[...document.querySelectorAll('#discovery-results li')].some(row=>row.querySelector('strong')?.textContent==='ntm_p0b_probe' && !row.querySelector('.approve-share'))")) throw new Error('Denied probe was offered for connection.');
      if(!await evaluate("document.querySelector('#dsm-account').value==='' && document.querySelector('#dsm-password').value==='' && !document.querySelector('#discovery-form').closest('details').open")) throw new Error('DSM credentials were required for an explicit mounted share.');
      await evaluate("globalThis.mountedRow=[...document.querySelectorAll('#discovery-results li')].find(row=>row.querySelector('strong')?.textContent==='ntm_p0b');mountedRow.querySelector('input').click();mountedRow.querySelector('.approve-share').click()");
      await until(()=>evaluate("mountedRow.dataset.state==='configured' && !mountedRow.querySelector('.approve-share').disabled"));
      await until(()=>evaluate("source.share.value.startsWith('dsm-') && [...document.querySelectorAll('#source .files button')].some(button=>button.title==='사진')"));
      await evaluate("[...document.querySelectorAll('#source .files button')].find(button=>button.title==='사진').click()");
      await until(()=>evaluate("[...document.querySelectorAll('#source .files button')].some(button=>button.title==='샘플.txt')"));
      if(!await evaluate("document.querySelector('#discovery-panel').hidden && [...document.querySelectorAll('#source .files button')].find(button=>button.title==='샘플.txt').getBoundingClientRect().bottom < innerHeight")) throw new Error('Opened file list is hidden below the connection panel.');
      if(options.screenshot){const shot=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});await writeFile(options.screenshot+'.mounted.png',Buffer.from(shot.data,'base64'));}
      await request('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
      await evaluate("document.querySelector('#discovery').click()");
      if(!await evaluate("document.documentElement.scrollWidth<=390")) throw new Error('Mounted share panel overflows mobile.');
      await request('Emulation.clearDeviceMetricsOverride');
      await evaluate("if(!document.querySelector('#discovery-panel').hidden)document.querySelector('#discovery').click()");
    }
    for (const [pane,node] of [["source",options.sourceNode],["target",options.targetNode]]) {
      await evaluate("document.querySelector('#"+pane+" .node').value="+JSON.stringify(node)+";document.querySelector('#"+pane+" .node').dispatchEvent(new Event('change'))");
    }
    await until(()=>evaluate("[...source.share.options].some(row=>row.value==='fixtures') && [...target.share.options].some(row=>row.value==='received')"));
    await evaluate("source.share.value='fixtures';source.share.dispatchEvent(new Event('change'));target.share.value='received';target.share.dispatchEvent(new Event('change'))");
    await until(() => evaluate("Array.from(document.querySelectorAll('#source .files button')).some(button=>button.title==="+JSON.stringify(options.helloName)+") && target.share.value==='received' && source.identity?.length===64 && target.identity?.length===64"));
    if (!(await evaluate("document.querySelector('#source-title').textContent==='왼쪽' && document.querySelector('#target-title').textContent==='오른쪽'"))) throw new Error("Expected file explorer labels.");
    await evaluate("Array.from(document.querySelectorAll('#source .files button')).find(button=>button.title==="+JSON.stringify(options.helloName)+").click()");
    await until(() => evaluate("!document.querySelector('#copy').disabled && document.querySelector('#copy').textContent.includes('여기에 복사')"));
    await evaluate("globalThis.beforeCopyJobIDs=[...document.querySelectorAll('#jobs li[data-job]')].map(row=>row.dataset.job)");
    await evaluate("document.querySelector('#copy').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#jobs li[data-job]')).some(row=>!beforeCopyJobIDs.includes(row.dataset.job) && row.textContent.includes("+JSON.stringify(options.helloName)+") && row.textContent.includes('검증 완료') && row.textContent.includes('원본 수정 시각 보존'))"));
    await evaluate("document.querySelector('#refresh').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#target .files button')).some(button=>button.title==="+JSON.stringify(options.helloName)+")"));
    if (options.screenshot) {
      const shot=await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:false});
      await writeFile(options.screenshot,Buffer.from(shot.data,"base64"));
    }
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    await until(()=>evaluate("document.documentElement.scrollWidth<=390"));
    if (options.screenshot) {
      const shot=await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:false});
      await writeFile(options.screenshot+".mobile.png",Buffer.from(shot.data,"base64"));
    }
    await evaluate("document.querySelector('#logout').click()");
    await until(()=>evaluate("document.querySelector('#workspace').hidden && !document.querySelector('#sign-in').hidden"));
    console.log(JSON.stringify({browser:"Chrome headless",runtime:"real Docker apps",login:true,logout:true,
      twoPanes:true,fileSelectedFromList:true,nameInputRequired:false,copyFromUI:true,remoteFileAppeared:true,
      SHA256AndMtimeVisible:true,mobileWidth:390,mobileOverflow:false,localDockerAlias:origin.hostname,
      mountedShareBrowseWithoutDSMCredentials:options.mountedMode===true}));
  } else if (options.passwordMode) {
    const fill = async (current, replacement, confirmation) => evaluate(
      "document.querySelector('#current-password').value=" + JSON.stringify(current) +
      ";document.querySelector('#new-password').value=" + JSON.stringify(replacement) +
      ";document.querySelector('#confirm-password').value=" + JSON.stringify(confirmation) +
      ";document.querySelector('#password-change button').click()");
    const cleared = "['current-password','new-password','confirm-password'].every(id=>document.getElementById(id).value==='')";
    await evaluate("document.querySelector('#security').click()");
    await fill(options.password, options.replacement, options.replacement + " mismatch");
    await until(() => evaluate("document.querySelector('#password-message').textContent.includes('확인 입력') && " + cleared));
    await setTimeout(1100);
    await fill("wrong synthetic current password", options.replacement, options.replacement);
    await until(() => evaluate("document.querySelector('#password-message').textContent.includes('변경하지 못했습니다') && " + cleared));
    if (!(await evaluate("document.querySelector('#workspace').hidden === false"))) throw new Error("Wrong current password logged out the legitimate session.");
    await setTimeout(1100);
    await fill(options.password, options.replacement, options.replacement);
    await until(() => evaluate("document.querySelector('#workspace').hidden && document.querySelector('#login-info').textContent.includes('비밀번호를 변경했습니다') && " + cleared));
    await setTimeout(1100);
    await evaluate("document.querySelector('#password').value=" + JSON.stringify(options.password) + ";document.querySelector('#sign-in button').click()");
    await until(() => evaluate("document.querySelector('#login-error').textContent.includes('실패') && document.querySelector('#password').value === ''"));
    await setTimeout(1100);
    await evaluate("document.querySelector('#password').value=" + JSON.stringify(options.replacement) + ";document.querySelector('#sign-in button').click()");
    await until(() => evaluate("!document.querySelector('#workspace').hidden && !document.querySelector('#security').hidden"));
    await evaluate("document.querySelector('#security').click()");
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    if (!(await evaluate("document.documentElement.scrollWidth <= 390 && [...document.querySelectorAll('.topbar button:not([hidden])')].every(button=>button.getBoundingClientRect().right <= 390)"))) throw new Error("Password form or header actions overflow the mobile viewport.");
    if (options.screenshot) {
      const shot = await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:false});
      await writeFile(options.screenshot,Buffer.from(shot.data,"base64"));
    }
    console.log(JSON.stringify({browser:"Chrome headless",passwordChangeFromUI:true,currentPasswordRequired:true,
      confirmationRequired:true,fieldsCleared:true,oldPasswordRejected:true,newPasswordLogin:true,mobileWidth:390}));
  } else if (options.copyRateMode) {
    const jobActionRequests=[];
    const copySourceRequests=[],fileListRequests=[];
    await request('Network.enable');
    ws.addEventListener('message',event=>{
      const message=JSON.parse(event.data);
      if(message.method!=='Network.requestWillBeSent') return;
      const outbound=message.params.request;
      const location=new URL(outbound.url);
      if(location.origin!==origin.origin) return;
      if(location.pathname==='/api/files') {
        const entry=Object.entries(outbound.headers).find(([name])=>name.toLowerCase()==='x-ntm-source-identity');
        fileListRequests.push(entry?.[1]);
      }
      if(location.pathname==='/api/jobs' && outbound.method==='POST') copySourceRequests.push(JSON.parse(outbound.postData).expected_source_identity);
      if(location.pathname!=='/api/jobs/action' || outbound.method!=='POST') return;
      const header=Object.entries(outbound.headers).find(([name])=>name.toLowerCase()==='x-ntm-target-identity');
      jobActionRequests.push({node:location.searchParams.get('node'),identity:header?.[1]});
    });
    const awaited = async expression => {
      const result=await request("Runtime.evaluate",{expression,returnByValue:true,awaitPromise:true});
      if(result.exceptionDetails) throw new Error("Copy rate browser operation failed: "+JSON.stringify(result.exceptionDetails));
      return result.result.value;
    };
    const jobs=()=>awaited("api('/api/jobs?node=demo-b')");
    await awaited("listFiles(source)");
    const listedSourceIdentity=await evaluate("source.identity");
    if(!options.jobTargetAllView) await evaluate("document.querySelector('#jobs-node').value='demo-b';document.querySelector('#jobs-node').dispatchEvent(new Event('change'))");
    await until(()=>evaluate("!jobsLoading"));
    if(options.jobTargetAllView && !await evaluate("document.querySelector('#jobs-node').value==='' && document.querySelector('#jobs-pause').disabled && document.querySelector('#jobs-resume').disabled")) throw new Error('Combined view bulk controls were enabled.');
    const listedIdentity=await awaited("api('/api/uploads/target?node=demo-b').then(reply=>reply.receiver_identity)");
    let item;
    let recoveredLostReply = false, restartRequestVerified = false, replayRequest = null;
    const started=performance.now();
    if(options.copyRateStage==='pause') {
      if (options.folderReadinessProofs) {
        await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='rate-file.bin').click()");
        if (!await evaluate("target.destinationState==='ready' && !document.querySelector('#copy').disabled")) throw Error('Actual writable folder was not ready');
        const legacy = await awaited(`(async()=>{
          const original=globalThis.fetch;
          globalThis.fetch=(route,opts)=>{
            const url=new URL(route,location.href);
            if(url.pathname==='/api/files' && url.searchParams.get('node')===target.node.value) {
              url.searchParams.delete('readiness');
              return original.call(globalThis,url.href,opts);
            }
            return original.call(globalThis,route,opts);
          };
          try {
            await listFiles(target);
            return target.entries!==null && target.destinationState==='unverified' &&
              document.querySelector('#copy').disabled && document.querySelector('#new-folder').disabled;
          } finally { globalThis.fetch=original; }
        })()`);
        if (!legacy) throw Error('Legacy peer listing was hidden or implicitly writable');
        await awaited("listFiles(target)");
        if (!await evaluate("target.destinationState==='ready' && !document.querySelector('#copy').disabled")) throw Error('Refreshed writable folder did not recover');
        for (const state of ['read_only','permissions','staging','unavailable','unverified','checking']) {
          if (!await evaluate("(()=>{const saved=target.destinationState;try{target.destinationState="+JSON.stringify(state)+";updateCopy();return document.querySelector('#copy').disabled && document.querySelector('#new-folder').disabled && document.querySelector('#upload-start').disabled;}finally{target.destinationState=saved;updateCopy();}})()")) throw Error('Unready folder enabled a destination action: '+state);
        }
        if (!await evaluate("checkedDestinationState({destination:{state:'unexpected'}})==='unverified' && checkedDestinationState({})==='unverified'")) throw Error('Unknown readiness was trusted');
        await evaluate("clearFileSelection(source)");
      }
      if (options.requestRecovery) await evaluate(`(()=>{
        const original=globalThis.fetch.bind(globalThis);
        globalThis.syntheticCopyCalls=[];
        globalThis.fetch=async(route,opts)=>{
          const copy=opts?.method==='POST' && new URL(route,location.href).pathname==='/api/jobs';
          if(copy) syntheticCopyCalls.push({body:JSON.parse(opts.body),identity:opts.headers['X-NTM-Target-Identity']});
          const response=await original(route,opts);
          if(copy && syntheticCopyCalls.length===1 && response.ok) {
            await response.arrayBuffer();
            throw new TypeError('Synthetic reply loss after server accepted the copy');
          }
          return response;
        };
      })()`);
      await evaluate("document.querySelector('#copy-rate').value='1000000';document.querySelector('#copy-rate').dispatchEvent(new Event('change'));[...document.querySelectorAll('#source .row')].find(row=>row.title==='rate-file.bin').click();document.querySelector('#copy').click()");
      if (options.requestRecovery) {
        await until(()=>evaluate("!copyPending && copyRecovery && !document.querySelector('#copy-recovery').hidden"));
        if (!await evaluate("syntheticCopyCalls.length===1 && document.querySelector('#copy').disabled && !document.querySelector('#copy-retry').disabled")) throw new Error('Unconfirmed registration was retried automatically or allowed a new copy.');
        replayRequest=await evaluate("({body:copyRecovery.body,identity:copyRecovery.identity})");
        await request('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
        await evaluate("document.querySelector('#copy-recovery').scrollIntoView({block:'center'})");
        if(!await evaluate("document.documentElement.scrollWidth<=390")) throw new Error('Copy recovery panel overflows the mobile viewport.');
        if(options.recoveryScreenshot){const shot=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});await writeFile(options.recoveryScreenshot,Buffer.from(shot.data,'base64'));}
        await request('Emulation.clearDeviceMetricsOverride');
      }
      item=await until(async()=> (await jobs()).find(job=>job.spec.name==='rate-file.bin' && job.state==='running' && job.bytes>=1048576));
      await awaited("refreshJobs()");
      if (options.transferEstimates && !await evaluate("[...document.querySelectorAll('#jobs li')].find(row=>row.querySelector('strong')?.textContent==='rate-file.bin').querySelector('.transfer-estimate')?.textContent.includes('남은 전송 시간 약')")) throw new Error('Running copy has no payload time estimate.');
      if (options.runningScreenshot) {
        await evaluate("[...document.querySelectorAll('#jobs li')].find(row=>row.querySelector('strong')?.textContent==='rate-file.bin').scrollIntoView({block:'center'})");
        const shot=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});
        await writeFile(options.runningScreenshot,Buffer.from(shot.data,'base64'));
      }
      await evaluate("[...document.querySelectorAll('#jobs li')].find(row=>row.querySelector('strong')?.textContent==='rate-file.bin').querySelector('button').click()");
      item=await until(async()=> (await jobs()).find(job=>job.spec.name==='rate-file.bin' && job.state==='paused'));
      if(item.bytes<=0 || item.bytes>=item.source_meta.size) throw new Error('Copy was not paused inside the file.');
      await awaited("refreshJobs()");
      if (options.transferEstimates && !await evaluate("![...document.querySelectorAll('#jobs li')].find(row=>row.querySelector('strong')?.textContent==='rate-file.bin').querySelector('.transfer-estimate')")) throw new Error('Paused copy retained a misleading time estimate.');
      if (options.requestRecovery) {
        const offset=item.bytes, id=item.spec.id;
        await evaluate("document.querySelector('#copy-retry').click()");
        await until(()=>evaluate("!copyPending && copyRecovery===null && document.querySelector('#copy-recovery').hidden"));
        const found=await jobs();
        if(found.length!==1 || found[0].spec.id!==id || found[0].state!=='paused' || found[0].bytes!==offset) throw new Error('Confirmation duplicated or resumed a paused copy.');
        if(!await evaluate("syntheticCopyCalls.length===2 && JSON.stringify(syntheticCopyCalls[0])===JSON.stringify(syntheticCopyCalls[1])")) throw new Error('Manual confirmation changed the original request.');
        recoveredLostReply=true;
      }
    } else {
      item=(await jobs()).find(job=>job.spec.name==='rate-file.bin');
      if(item?.state!=='paused' || item.spec.max_bytes_per_second!==1000000) throw new Error('Saved copy rate was not restored.');
      if (options.requestRecovery) {
        const saved=options.replayRequest;
        const again=await awaited("api('/api/jobs',"+JSON.stringify(saved.body)+",undefined,{'X-NTM-Target-Identity':"+JSON.stringify(saved.identity)+"})");
        const found=await jobs();
        if(found.length!==1 || again.spec.id!==item.spec.id || again.state!=='paused' || again.bytes!==item.bytes) throw new Error('Restarted nodes lost copy-request deduplication.');
        restartRequestVerified=true;
      }
      if(await evaluate("document.querySelector('#copy-rate').value!=='0'")) throw new Error('New-copy default unexpectedly inherited an old job.');
      await awaited("refreshJobs()");
      await evaluate("[...document.querySelectorAll('#jobs li')].find(row=>row.querySelector('strong')?.textContent==='rate-file.bin').querySelector('button').click()");
      item=await until(async()=> (await jobs()).find(job=>job.spec.name==='rate-file.bin' && job.state==='complete'));
      await awaited("refreshJobs()");
      await until(()=>evaluate("document.querySelector('#jobs').textContent.includes('설정 속도') && document.querySelector('#jobs').textContent.includes('SHA-256')"));
      if (options.transferEstimates && !await evaluate("![...document.querySelectorAll('#jobs li')].find(row=>row.querySelector('strong')?.textContent==='rate-file.bin').querySelector('.transfer-estimate')")) throw new Error('Verified copy retained a running time estimate.');
      if (options.receiptProofs) {
        if (item.received_sha256!==item.source_meta.sha256) throw Error('Independent receiver checksum missing');
        const locate="[...document.querySelectorAll('#jobs li')].find(r=>r.dataset.job==="+JSON.stringify(item.spec.id)+")";
        if (!await evaluate("(()=>{const row="+locate+";return !!row?.querySelector('.verification-match') && row.querySelector('.received-checksum')?.textContent.includes("+JSON.stringify(item.received_sha256)+") && row.querySelector('.source-checksum')?.textContent.includes("+JSON.stringify(item.source_meta.sha256)+");})()")) throw Error('Actual copy checksum pair not rendered');
        // DOM-only fixtures; actual API records and files are unchanged.
        for (const legacy of [true,false]) {
          const change=legacy?"delete job.received_sha256":"job.received_sha256='0'.repeat(64)";
          const assertion=legacy?"!!row.querySelector('.legacy-verification') && !row.querySelector('.verification-match') && !row.querySelector('.received-checksum')":"!!row.querySelector('.error') && !row.querySelector('.verification-match')";
          if (!await evaluate("(()=>{const original=jobsSnapshot;try{jobsSnapshot=structuredClone(original);for(const result of jobsSnapshot.results)if(result.status==='fulfilled')for(const job of result.value.jobs)if(job.spec.id==="+JSON.stringify(item.spec.id)+"){"+change+";}renderJobs();const row="+locate+";return "+assertion+";}finally{jobsSnapshot=original;renderJobs();}})()")) throw Error('Legacy or mismatched checksum fixture falsely labelled verified');
        }
        await evaluate("(()=>{const row="+locate+";row.querySelector('.job-proof').open=true;row.scrollIntoView({block:'center'});})()");
        if(options.receiptScreenshot){const captured=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});await writeFile(options.receiptScreenshot,Buffer.from(captured.data,'base64'));}
      }
      const count=(await jobs()).length;
      await evaluate("document.querySelector('#select-visible').click();document.querySelector('#copy').click()");
      await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden"));
      await evaluate("document.querySelector('#copy-rate').value='5000000';document.querySelector('#copy-rate').dispatchEvent(new Event('change'))");
      if(!await evaluate("document.querySelector('#copy-confirmation').hidden") || (await jobs()).length!==count) throw new Error('Changing rate did not invalidate the old batch confirmation.');
      await request('Emulation.setDeviceMetricsOverride',{width:390,height:900,deviceScaleFactor:1,mobile:false});
      if(!await evaluate("document.documentElement.scrollWidth<=innerWidth")) throw new Error('Copy rate UI overflowed on mobile.');
      if(options.screenshot) {
        const captured=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});
        await writeFile(options.screenshot,Buffer.from(captured.data,'base64'));
      }
    }
    if(jobActionRequests.length!==1 || jobActionRequests[0].node!=='demo-b' || jobActionRequests[0].identity!==listedIdentity) throw new Error('Individual action did not pin its displayed receiver exactly once.');
    if(!fileListRequests.includes(listedSourceIdentity) || item.spec.expected_source_identity!==listedSourceIdentity ||
       options.copyRateStage==='pause' && (copySourceRequests.length!==(options.requestRecovery?2:1) || !copySourceRequests.every(pin=>pin===listedSourceIdentity))) throw new Error('Copy did not preserve the identity of its displayed source.');
    console.log(JSON.stringify({browser:'Chrome headless',stage:options.copyRateStage,id:item.spec.id,rate:item.spec.max_bytes_per_second,
      bytes:item.bytes,resumed_at:item.resumed_at,state:item.state,elapsed_seconds:(performance.now()-started)/1000,
      sha256:item.source_meta.sha256,received_sha256:item.received_sha256,receiptProofs:!!options.receiptProofs,folderReadinessProofs:!!options.folderReadinessProofs,mobileWidth:options.copyRateStage==='resume'?390:null,
      jobActionPinned:true,jobActionRequests:jobActionRequests.length,allJobsView:Boolean(options.jobTargetAllView),
      listedSourcePinned:true,expectedSourceIdentity:item.spec.expected_source_identity,
      rateChangeInvalidatesBatchPreview:options.copyRateStage==='resume',
      payloadEstimateDisplayed:Boolean(options.transferEstimates && options.copyRateStage==='pause'),inactiveEstimateAbsent:options.transferEstimates ? true : null,
      lostReplyRecoveredWithoutDuplicate:recoveredLostReply,sameRequestAfterRestartVerified:restartRequestVerified,replay_request:replayRequest}));
  } else if (options.jobBatchMode) {
    let filterEvidence = null;
    const awaited = async expression => {
      const result = await request("Runtime.evaluate", {expression,returnByValue:true,awaitPromise:true});
      if (result.exceptionDetails) throw new Error("Bulk job browser operation failed: " + JSON.stringify(result.exceptionDetails));
      return result.result.value;
    };
    await until(() => evaluate("!jobsLoading"));
    if (!(await evaluate("document.querySelector('#jobs-pause').disabled && document.querySelector('#jobs-resume').disabled"))) throw new Error("Combined view allowed bulk mutation.");
    await evaluate("document.querySelector('#jobs-node').value='demo-b';document.querySelector('#jobs-node').dispatchEvent(new Event('change'))");
    await until(() => evaluate("!jobsLoading && displayedJobsIdentity.length === 64"));
    let ids;
    if (options.jobBatchStage === "pause") {
      ids = await awaited(`(async()=>{
        const identity=(await api('/api/uploads/target?node=demo-b')).receiver_identity;
        const ids=[];
        for(const name of ['bulk-a.bin','bulk-b.bin','bulk-c.bin']) {
          const job=await api('/api/jobs',{source:{node:'demo-a',share:'fixtures',path:name},target_node:'demo-b',target_share:'received'},undefined,{'X-NTM-Target-Identity':identity});
          ids.push(job.spec.id);
        }
        return ids;
      })()`);
      await until(async () => {
        const jobs=await awaited("api('/api/jobs?node=demo-b')");
        return jobs.some(job=>job.state==='running' && job.bytes>=2097152 && job.bytes<job.source_meta.size) && jobs.some(job=>job.state==='queued');
      });
      await awaited("refreshJobs()");
      await until(() => evaluate("!document.querySelector('#jobs-pause').disabled"));
      await evaluate("document.querySelector('#jobs-pause').click()");
      await until(async () => {
        const states=await awaited("api('/api/jobs?node=demo-b').then(jobs=>jobs.map(job=>job.state))");
        return states.length===3 && states.every(state=>['paused','complete'].includes(state)) && states.includes('paused');
      });
      await until(() => evaluate("!jobsPending && document.querySelector('#jobs-message').textContent.includes('상태 변경')"));
    } else {
      ids = await awaited("api('/api/jobs?node=demo-b').then(jobs=>jobs.map(job=>job.spec.id))");
      if (options.jobFilters) {
        const commands=[];
        await request('Network.enable');
        ws.addEventListener('message',event=>{
          const message=JSON.parse(event.data);
          if(message.method!=='Network.requestWillBeSent') return;
          const call=message.params.request;
          if(call.method==='POST' && new URL(call.url).pathname.startsWith('/api/jobs/')) commands.push({path:new URL(call.url).pathname,body:JSON.parse(call.postData),pin:call.headers['X-NTM-Target-Identity']});
        });
        const before = await awaited("api('/api/jobs?node=demo-b')");
        const chosen=before.find(job=>job.spec.name==='bulk-b.bin');
        if(chosen?.state!=='paused') throw new Error('Filtered resume requires a paused synthetic job.');
        const hidden=before.filter(job=>job.spec.id!==chosen.spec.id).map(job=>[job.spec.id,job.state,job.bytes]);
        await evaluate("window.staleJobButton=document.querySelector('#jobs li button');document.querySelector('#jobs-filter').value='no-matching-synthetic-job';document.querySelector('#jobs-filter').dispatchEvent(new Event('input'));window.staleJobButton?.click()");
        if(!await evaluate("displayedJobs.length===0 && document.querySelector('#jobs li.empty').textContent.includes('조건에 맞는') && document.querySelector('#jobs-pause').disabled && document.querySelector('#jobs-resume').disabled")) throw new Error('Empty filter allowed a bulk action.');
        await evaluate("document.querySelector('#jobs-filter').value='BULK-B';document.querySelector('#jobs-filter').dispatchEvent(new Event('input'));document.querySelector('#jobs-state').value='failed';document.querySelector('#jobs-state').dispatchEvent(new Event('change'))");
        if(!await evaluate("displayedJobs.length===0 && document.querySelector('#jobs-resume').disabled")) throw new Error('Status filter did not hide paused jobs.');
        await evaluate("document.querySelector('#jobs-state').value='paused';document.querySelector('#jobs-state').dispatchEvent(new Event('change'))");
        await until(()=>evaluate("!jobsLoading && displayedJobs.length===1 && displayedJobs[0].spec.name==='bulk-b.bin' && !document.querySelector('#jobs-resume').disabled && document.querySelector('#jobs-count').textContent.includes('3개 중 1개')"));
        if(commands.length) throw new Error('Filtering or a detached row issued a command.');
        if(!await evaluate("document.querySelector('#jobs-resume').click();['jobs-node','jobs-state','jobs-filter'].every(id=>document.getElementById(id).disabled)")) throw new Error('Filters remained editable during a pending batch.');
        await until(async()=>{
          const jobs=await awaited("api('/api/jobs?node=demo-b')");
          return jobs.find(job=>job.spec.id===chosen.spec.id)?.state==='complete';
        },40000);
        await until(()=>evaluate('!jobsPending && !jobsLoading'));
        const after=await awaited("api('/api/jobs?node=demo-b')");
        for(const [id,state,bytes] of hidden) {
          const job=after.find(job=>job.spec.id===id);
          if(job?.state!==state || job.bytes!==bytes) throw new Error('A hidden job changed during filtered resume.');
        }
        if(commands.length!==1 || commands[0].path!=='/api/jobs/batch' || commands[0].body.action!=='resume' || JSON.stringify(commands[0].body.ids)!==JSON.stringify([chosen.spec.id]) || !/^[a-f0-9]{64}$/.test(commands[0].pin)) throw new Error('Filtered resume command did not contain exactly the displayed pinned job.');
        await awaited('refreshJobs()');
        await evaluate("document.querySelector('#jobs-state').value='complete';document.querySelector('#jobs-state').dispatchEvent(new Event('change'))");
        if(!await evaluate("displayedJobs.length===1 && document.querySelector('#jobs').textContent.includes('SHA-256') && document.querySelector('#jobs-resume').disabled")) throw new Error('Completed filter did not retain verified result.');
        filterEvidence={nameAndStatus:true,noMatchesSafe:true,detachedRowCommandCount:0,filteredResumeIDs:commands[0].body.ids,hiddenJobStatesAndOffsetsPreserved:true,pinnedRequest:true};
        await evaluate("document.querySelector('#jobs-filter').value='';document.querySelector('#jobs-filter').dispatchEvent(new Event('input'));document.querySelector('#jobs-state').value='paused';document.querySelector('#jobs-state').dispatchEvent(new Event('change'))");
      }
      await until(() => evaluate("!document.querySelector('#jobs-resume').disabled"));
      await evaluate("document.querySelector('#jobs-resume').click()");
      await until(async () => {
        const states=await awaited("api('/api/jobs?node=demo-b').then(jobs=>jobs.map(job=>job.state))");
        return states.length===3 && states.every(state=>state==='complete');
      },40000);
      await awaited("refreshJobs()");
      if(options.jobFilters) await evaluate("document.querySelector('#jobs-state').value='';document.querySelector('#jobs-state').dispatchEvent(new Event('change'))");
      if (!(await evaluate("document.querySelector('#jobs-pause').disabled && document.querySelector('#jobs-resume').disabled && [...document.querySelectorAll('#jobs li')].every(row=>row.textContent.includes('검증 완료') && row.textContent.includes('SHA-256'))"))) throw new Error("Completed rows remained eligible for bulk commands.");
      await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
      await evaluate("document.querySelector('.job-controls').scrollIntoView()");
      if (!(await evaluate("document.documentElement.scrollWidth <= 390"))) throw new Error("Bulk job controls overflow mobile viewport.");
      if (options.screenshot) {
        const shot=await request("Page.captureScreenshot",{format:'png',captureBeyondViewport:false});
        await writeFile(options.screenshot,Buffer.from(shot.data,'base64'));
      }
    }
    console.log(JSON.stringify({browser:"Chrome headless",stage:options.jobBatchStage,ids,serverFilter:true,
      combinedViewActionsDisabled:true,displayedCopiesOnly:true,filterEvidence,mobileWidth:options.jobBatchStage==='resume'?390:null}));
  } else if (options.batchMode) {
    const jobRequests = [];
    ws.addEventListener("message",event=>{
      const message=JSON.parse(event.data);
      if (message.method!=="Network.requestWillBeSent") return;
      const call=message.params.request;
      if (call.method==="POST" && new URL(call.url).pathname==="/api/jobs") {
        const pin=Object.entries(call.headers).find(([key])=>key.toLowerCase()==="x-ntm-target-identity")?.[1];
        jobRequests.push({path:JSON.parse(call.postData).source.path,pinned:/^[a-f0-9]{64}$/.test(pin || "")});
      }
    });
    await request("Network.enable");
    const jobs=async()=>{
      const result=await request("Runtime.evaluate",{expression:"fetch('/api/jobs?node=demo-b').then(response=>response.json())",returnByValue:true,awaitPromise:true});
      if (result.exceptionDetails) throw new Error("Job query failed.");
      return result.result.value;
    };
    const check=async(expression,message)=>{if (!(await evaluate(expression))) throw new Error(message);};
    const open=async name=>{
      await until(()=>evaluate("[...document.querySelectorAll('#source .row')].some(row=>row.title==="+JSON.stringify(name)+")"));
      await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==="+JSON.stringify(name)+").click()");
    };
    const root=async()=>{
      await evaluate("document.querySelector('#source .share').dispatchEvent(new Event('change'))");
      await until(()=>evaluate("document.querySelector('#source .path').textContent==='/' && [...document.querySelectorAll('#source .row')].some(row=>row.title==='batch-fixtures')"));
    };
    const checkbox=async path=>evaluate("[...document.querySelectorAll('#source li[data-path]')].find(row=>row.dataset.path==="+JSON.stringify(path)+").querySelector('.select-file').click()");
    await open("batch-fixtures");
    await until(()=>evaluate("document.querySelectorAll('#source .row').length===4"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='a-large.bin').click()");
    await check("document.querySelectorAll('#source .select-file:checked').length===1 && !document.querySelector('#download').disabled","Single file selection regressed.");
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='b-small.txt').dispatchEvent(new MouseEvent('click',{ctrlKey:true,bubbles:true}))");
    await check("document.querySelectorAll('#source .select-file:checked').length===2 && document.querySelector('#download').disabled","Ctrl multi-selection failed.");
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='d-last.txt').dispatchEvent(new MouseEvent('click',{shiftKey:true,bubbles:true}))");
    await checkbox("batch-fixtures/c-tree");
    await check("document.querySelectorAll('#source .select-file:checked').length===4 && document.querySelector('#source .path').textContent==='/batch-fixtures'","Folder/range selection navigated or lost entries.");
    await evaluate("document.querySelector('#source .file-filter').value='a-large';document.querySelector('#source .file-filter').dispatchEvent(new Event('input'))");
    await check("document.querySelectorAll('#source .select-file:checked').length===0 && document.querySelector('#copy').disabled","Hidden selection survived filtering.");
    await evaluate("document.querySelector('#source .file-filter').value='';document.querySelector('#source .file-filter').dispatchEvent(new Event('input'));document.querySelector('#select-visible').click();document.querySelector('#copy').click()");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden"));
    await check("document.querySelectorAll('#copy-preview li').length===4 && document.querySelector('#copy-destination').textContent.includes('demo-b / received')","Batch destination preview was incomplete.");
    await evaluate("document.querySelector('#copy-cancel').click()");
    if (jobRequests.length || (await jobs()).length) throw new Error("Cancelling the preview submitted jobs.");
    await evaluate("document.querySelector('#copy').click()");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden"));
    await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='archive').click()");
    await until(()=>evaluate("document.querySelector('#copy-confirmation').hidden && document.querySelector('#target .path').textContent==='/archive'"));
    await evaluate("document.querySelector('#target .up').click()");
    await until(()=>evaluate("document.querySelector('#target .path').textContent==='/' && !document.querySelector('#copy').disabled"));
    await evaluate("document.querySelector('#copy').click()");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden"));
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    await check("document.documentElement.scrollWidth<=390","Batch preview overflowed the mobile viewport.");
    if (options.screenshot) {
      const layout=await request("Page.getLayoutMetrics");
      const shot=await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:true,
        clip:{x:0,y:0,width:390,height:Math.min(layout.cssContentSize.height,2000),scale:1}});
      await writeFile(options.screenshot,Buffer.from(shot.data,"base64"));
    }
    await evaluate("document.querySelector('#copy-confirm').click()");
    await until(()=>evaluate("document.querySelector('#notice').textContent.includes('4개 복사 작업')"));
    let sawQueued=false,maxRunning=0;
    await until(async()=>{
      const rows=await jobs();
      sawQueued ||= rows.some(row=>row.state==="queued");
      maxRunning=Math.max(maxRunning,rows.filter(row=>row.state==="running").length);
      if (rows.some(row=>row.state==="failed")) throw new Error("Bulk copy failed.");
      return rows.length===4 && rows.every(row=>row.state==="complete");
    });
    if (jobRequests.length!==4 || maxRunning>1) throw new Error("Unexpected batch submissions or concurrency.");
    const bulkPaths=jobRequests.map(row=>row.path);
    await root();await open("collision-fixtures");
    await until(()=>evaluate("document.querySelectorAll('#source .row').length===3"));
    await evaluate("document.querySelector('#select-visible').click();document.querySelector('#copy').click()");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden"));
    await evaluate("document.querySelector('#copy-confirm').click()");
    await until(()=>evaluate("document.querySelector('#notice').textContent.includes('등록 확인 1 / 3개') && document.querySelector('#notice').textContent.includes('이후 항목은 등록하지 않았고')"));
    await check("document.querySelectorAll('#source .select-file:checked').length===0 && document.querySelector('#copy').disabled","Partial batch failure retained an automatic repeat selection.");
    if (jobRequests.length!==6 || jobRequests.at(-1).path!=="collision-fixtures/b-existing.txt") throw new Error("Batch continued after a conflict.");
    await until(async()=>(await jobs()).filter(row=>row.state==="complete").length===5);
    await root();await open("duplicates");
    await until(()=>evaluate("document.querySelectorAll('#source .row').length===2"));
    await evaluate("document.querySelector('#source .search-open').click();document.querySelector('#source .search-query').value='same.bin';document.querySelector('#source .search-form').requestSubmit()");
    await until(()=>evaluate("document.querySelector('#source .list-status').textContent.startsWith('검색 결과 2 / 2개')"));
    await evaluate("document.querySelector('#select-visible').click();document.querySelector('#copy').click()");
    await until(()=>evaluate("document.querySelector('#notice').textContent.includes('같은 저장 이름')"));
    if (jobRequests.length!==6) throw new Error("Duplicate destination names were submitted.");
    await root();await open("selection-limit");
    await until(()=>evaluate("document.querySelectorAll('#source .row').length===101"));
    await check("document.querySelector('#select-visible').disabled","Unbounded select-all was offered.");
    await evaluate("[...document.querySelectorAll('#source .select-file')].slice(0,100).forEach(input=>input.click())");
    await evaluate("document.querySelectorAll('#source .select-file')[100].click()");
    await check("document.querySelectorAll('#source .select-file:checked').length===100 && document.querySelector('#notice').textContent.includes('최대 100개')","Selection cap was not enforced.");
    await request("Network.emulateNetworkConditions",{offline:false,latency:1500,downloadThroughput:-1,uploadThroughput:-1});
    await evaluate("document.querySelector('#copy').click()");
    await until(()=>evaluate("!document.querySelector('#copy-stop').hidden"));
    await evaluate("document.querySelector('#copy-stop').click()");
    await until(()=>evaluate("document.querySelector('#copy-stop').hidden && document.querySelector('#notice').textContent.includes('등록 준비를 중단')"));
    await request("Network.emulateNetworkConditions",{offline:false,latency:0,downloadThroughput:-1,uploadThroughput:-1});
    if (jobRequests.length!==6 || !jobRequests.every(row=>row.pinned)) throw new Error("Unpinned or cancelled requests were submitted.");
    await evaluate("document.querySelector('#logout').click()");
    await until(()=>evaluate("!document.querySelector('#login').hidden && document.querySelectorAll('#source li[data-path]').length===0 && document.querySelector('#jobs').children.length===0"));
    console.log(JSON.stringify({browser:"Chrome headless",bulk_paths:bulkPaths,multiSelect:true,ctrlShiftSelection:true,
      previewCancelNoWrites:true,targetChangeInvalidatesPreview:true,collisionStopsLaterSubmissions:true,duplicateNamesBlocked:true,
      maximumSelection:100,registrationAbort:true,allJobTargetsPinned:true,sawQueued,maxRunningObserved:maxRunning,mobileWidth:390}));
  } else if (options.explorerMode) {
    const titles = () => evaluate("Array.from(document.querySelectorAll('#source .row')).map(button=>button.title)");
    const setFilter = async (panel, value) => evaluate("document.querySelector('#" + panel + " .file-filter').value = " + JSON.stringify(value) + ";document.querySelector('#" + panel + " .file-filter').dispatchEvent(new Event('input'))");
    const sort = async value => evaluate("document.querySelector('#source .file-sort').value = " + JSON.stringify(value) + ";document.querySelector('#source .file-sort').dispatchEvent(new Event('change'))");
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button=>button.title==='browse-fixtures').click()");
    await until(() => evaluate("document.querySelector('#source .list-status').textContent === '현재 폴더 4 / 4개'"));
    const same = (actual, expected) => { if (JSON.stringify(actual) !== JSON.stringify(expected)) throw new Error("Incorrect folder ordering: " + JSON.stringify(actual)); };
    same(await titles(), ["z-folder", "자료 & file.txt", "a2.txt", "a10.txt"]);
    await sort("size"); same(await titles(), ["z-folder", "a10.txt", "자료 & file.txt", "a2.txt"]);
    await sort("modified"); same(await titles(), ["z-folder", "a2.txt", "자료 & file.txt", "a10.txt"]);
    await sort("name-desc"); same(await titles(), ["z-folder", "a10.txt", "a2.txt", "자료 & file.txt"]);
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button=>button.title==='a2.txt').click()");
    if (!(await evaluate("!document.querySelector('#copy').disabled"))) throw new Error("Selection was unavailable.");
    await setFilter("source", "A10"); same(await titles(), ["a10.txt"]);
    if (!(await evaluate("document.querySelector('#copy').disabled && document.querySelector('#download').disabled && document.querySelector('#file-details').textContent === '' && document.querySelector('#source .list-status').textContent === '현재 폴더 1 / 4개'"))) throw new Error("Hidden selection was retained.");
    await setFilter("target", "unmatched-target");
    same(await titles(), ["a10.txt"]);
    await setFilter("source", "없는 이름");
    if (!(await evaluate("document.querySelector('#source .files').textContent.includes('일치하는 항목이 없습니다')"))) throw new Error("Empty filter result missing.");
    await setFilter("source", "A10");
    await evaluate("document.querySelector('#source .reload-files').click()");
    await until(() => evaluate("document.querySelector('#source .list-status').textContent === '현재 폴더 1 / 4개'"));
    await setFilter("target", "");
    await evaluate("document.querySelector('#source .row').click();document.querySelector('#copy').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#jobs li')).some(row=>row.textContent.includes('a10.txt') && row.textContent.includes('검증 완료') && /SHA-256 [a-f0-9]{64}/.test(row.textContent))"));
    await evaluate("document.querySelector('#target .reload-files').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#target .row')).some(button=>button.title==='a10.txt')"));
    await setFilter("source", "");
    await evaluate("document.querySelector('#source .up').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#source .row')).some(button=>button.title==='limited-list')"));
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button=>button.title==='limited-list').click()");
    await until(() => evaluate("document.querySelector('#source .list-status').textContent.includes('처음 2,000개 안에서만')"));
    await setFilter("source", "item-000");
    if (!(await evaluate("document.querySelector('#source .list-status').textContent.startsWith('현재 폴더 10 / 2,000개')"))) throw new Error("Truncated filter scope was misleading.");
    await setFilter("source", "");
    await evaluate("document.querySelector('#source .up').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#source .row')).some(button=>button.title==='browse-fixtures')"));
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button=>button.title==='browse-fixtures').click()");
    await until(() => evaluate("document.querySelector('#source .list-status').textContent === '현재 폴더 4 / 4개'"));
    const search = async (panel, query) => {
      await evaluate("document.querySelector('#" + panel + " .search-open').click();document.querySelector('#" + panel + " .search-query').value=" + JSON.stringify(query) + ";document.querySelector('#" + panel + " .search-form').requestSubmit()");
      await until(() => evaluate("document.querySelector('#" + panel + " .list-status').textContent.startsWith('검색 결과')"));
    };
    await search("source", "자료");
    const searchedPath = "browse-fixtures/z-folder/nested/" + options.searchName;
    same((await titles()).map(title=>title.normalize("NFC")).sort(),["browse-fixtures/자료 & file.txt",searchedPath.normalize("NFC")].sort());
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button=>button.title===" + JSON.stringify(searchedPath) + ").click();document.querySelector('#copy').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#jobs li')).some(row=>row.textContent.includes(" + JSON.stringify(options.searchName) + ") && row.textContent.includes('검증 완료') && row.textContent.includes('원본 수정 시각 보존'))"));
    await search("target", "Needle");
    if (!(await evaluate("document.querySelector('#target .row').title === " + JSON.stringify(options.searchName)))) throw new Error("Remote search did not locate copied file.");
    if (!(await evaluate("document.querySelector('#source .list-status').textContent.startsWith('검색 결과 2 / 2개')"))) throw new Error("Searches in the two panes interfered.");
    await search("source", "cap-match");
    if (!(await evaluate("document.querySelector('#source .list-status').textContent.startsWith('검색 결과 200 / 200개') && document.querySelector('#source .list-status').textContent.includes('일부 범위만 검색: 결과 수')"))) throw new Error("Search match limit was hidden.");
    await search("source", "자료");
    await request("Emulation.setDeviceMetricsOverride", {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await until(() => evaluate("innerWidth === 390 && document.documentElement.scrollWidth <= innerWidth"));
    if (options.screenshot) {
      const layout = await request("Page.getLayoutMetrics");
      const captured = await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:true,
        clip:{x:0,y:0,width:layout.cssContentSize.width,height:Math.min(layout.cssContentSize.height,2000),scale:1}});
      await writeFile(options.screenshot, Buffer.from(captured.data,"base64"));
    }
    console.log(JSON.stringify({browser:"Chrome headless",nameFilter:true,naturalNameSort:true,sizeAndDateSort:true,directoriesFirst:true,hiddenSelectionCleared:true,independentPanes:true,filterRetainedOnRefresh:true,truncatedScopeVisible:true,filteredCopySHA256:true,recursiveSearch:true,canonicalUnicodeNames:true,searchResultCopy:true,remoteSearch:true,searchLimitVisible:true,mobileWidth:390,mobileOverflow:false}));
  } else if (options.uploadMode) {
    await evaluate("document.querySelector('#pc-upload').open=true");
    await request("Network.enable");
    await request("Network.emulateNetworkConditions",{offline:false,latency:20,downloadThroughput:8388608,uploadThroughput:8388608});
    const document = await request("DOM.getDocument");
    const input = await request("DOM.querySelector",{nodeId:document.root.nodeId,selector:"#upload-file"});
    await request("DOM.setFileInputFiles",{nodeId:input.nodeId,files:[options.uploadFile]});
    if (!(await evaluate("document.querySelector('#upload-file').files[0].lastModified === " + options.uploadModifiedMs))) throw new Error("Browser source modification time was not the expected value.");
    await until(() => evaluate("!document.querySelector('#upload-start').disabled && document.querySelector('#upload-name').value === " + JSON.stringify(options.uploadName)));
    await evaluate("document.querySelector('#upload-pane').value='source';document.querySelector('#upload-pane').dispatchEvent(new Event('change'))");
    if (!(await evaluate("source.destinationState==='read_only' && document.querySelector('#upload-start').disabled"))) throw new Error('Read-only left upload was enabled.');
    await evaluate("document.querySelector('#upload-pane').value='target';document.querySelector('#upload-pane').dispatchEvent(new Event('change'))");
    if (!(await evaluate("!document.querySelector('#upload-start').disabled"))) throw new Error('Writable right upload was not restored.');
    if (!(await evaluate("document.querySelector('#upload-name-label').hidden && !document.querySelector('#upload-rename').checked && !document.querySelector('#upload-name').required"))) throw new Error("Upload unexpectedly required entering a filename.");
    await evaluate("document.querySelector('#upload-rename').click()");
    if (!(await evaluate("!document.querySelector('#upload-name-label').hidden"))) throw new Error("Optional rename was unavailable.");
    await evaluate("document.querySelector('#upload-name').value='unsubmitted-rename.txt';document.querySelector('#upload-rename').click()");
    if (!(await evaluate("document.querySelector('#upload-name-label').hidden && document.querySelector('#upload-name').value==="+JSON.stringify(options.uploadName)))) throw new Error("Original file name was not restored.");
    await evaluate("document.querySelector('#upload-form').requestSubmit()");
    if (!(await evaluate("document.querySelector('#target').inert && !document.querySelector('#upload-stop').disabled"))) throw new Error("Upload destination was not held stable.");
    try { await until(() => evaluate("document.querySelector('#upload-status').textContent.startsWith('파일 보내는 중 ·')")); }
    catch(error) { console.error(await evaluate("document.querySelector('#upload-status').textContent")); throw error; }
    await evaluate("document.querySelector('#upload-stop').click()");
    await until(() => evaluate("!document.querySelector('#upload-start').disabled && document.querySelector('#upload-status').textContent.includes('중단')"));
    await until(async()=>{
      const reply=await request('Runtime.evaluate',{expression:"api('/api/jobs?'+new URLSearchParams({node:target.node.value})).then(rows=>rows.some(job=>job.spec.upload && job.spec.name==="+JSON.stringify(options.uploadName)+" && job.state==='paused'))",awaitPromise:true,returnByValue:true});
      return reply.result.value===true;
    });
    await evaluate("document.querySelector('#upload-form').requestSubmit()");
    await until(() => evaluate("document.querySelector('#upload-status').textContent.startsWith('파일 저장 완료') && Array.from(document.querySelectorAll('#target .row')).some(button => button.title === " + JSON.stringify(options.uploadName) + ")"));
    await until(() => evaluate("Array.from(document.querySelectorAll('#jobs li')).some(row => row.textContent.includes(" + JSON.stringify(options.uploadName) + ") && row.textContent.includes('검증 완료') && row.textContent.includes('PC 수정 시각 보존') && /SHA-256 [a-f0-9]{64}/.test(row.textContent))"));
    await evaluate("source.share.value='received';source.share.dispatchEvent(new Event('change'));document.querySelector('#upload-pane').value='source';document.querySelector('#upload-pane').dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.share.value==='received' && source.entries!==null && source.destinationState==='ready' && !document.querySelector('#upload-start').disabled"));
    if (!(await evaluate("document.querySelector('#upload-location').textContent.includes('받은 파일') && document.querySelector('#upload-location').textContent.includes('NAS A')"))) throw new Error('Selected upload destination was not visible.');
    await evaluate("document.querySelector('#upload-form').requestSubmit()");
    if (!(await evaluate("source.root.inert && !target.root.inert && document.querySelector('#upload-pane').disabled"))) throw new Error('Left upload did not hold its destination stable.');
    await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='archive').click()");
    await until(()=>evaluate("target.path==='archive' && target.entries!==null"));
    if (!(await evaluate("document.querySelector('#upload-location').textContent.includes('NAS A') && !document.querySelector('#upload-location').textContent.includes('archive')"))) throw new Error('Other-pane navigation changed upload destination display.');
    await until(()=>evaluate("document.querySelector('#upload-status').textContent.startsWith('파일 저장 완료') && [...document.querySelectorAll('#source .row')].some(row=>row.title==="+JSON.stringify(options.uploadName)+")"));
    if (options.screenshot) {
      const layout = await request("Page.getLayoutMetrics");
      const captured = await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:true,
        clip:{x:0,y:0,width:layout.cssContentSize.width,height:Math.min(layout.cssContentSize.height,1800),scale:1}});
      await writeFile(options.screenshot,Buffer.from(captured.data,"base64"));
    }
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    try { await until(() => evaluate("innerWidth === 390 && document.documentElement.scrollWidth <= innerWidth")); }
    catch(error) { console.error(await evaluate("JSON.stringify({width:innerWidth,scroll:document.documentElement.scrollWidth,overflow:Array.from(document.querySelectorAll('body *')).filter(el=>el.getBoundingClientRect().right>innerWidth+1).slice(0,12).map(el=>({tag:el.tagName,id:el.id,class:el.className,width:el.getBoundingClientRect().width,right:el.getBoundingClientRect().right}))})")); throw error; }
    await request("DOM.setFileInputFiles",{nodeId:input.nodeId,files:[options.logoutFile]});
    await until(()=>evaluate("!document.querySelector('#upload-start').disabled"));
    await evaluate(`window.logoutBaseFetch=window.fetch;window.staleUploadActions=0;window.releaseUpload=null;
      window.fetch=async (url,opts)=>{
        const path=new URL(url,location.href).pathname;
        if(path==='/api/jobs/action' && opts?.method==='POST') window.staleUploadActions++;
        const response=await window.logoutBaseFetch(url,opts);
        if(path==='/api/uploads/chunk' && !window.releaseUpload) await new Promise(resolve=>{window.releaseUpload=resolve});
        return response;
      };
      document.querySelector('#upload-form').requestSubmit();`);
    await until(()=>evaluate("typeof window.releaseUpload==='function'"));
    await evaluate("document.querySelector('#logout').click()");
    await until(()=>evaluate("!active && !document.querySelector('#login').hidden"));
    await setTimeout(1200);
    await evaluate("document.querySelector('#password').value="+JSON.stringify(options.password)+";document.querySelector('#sign-in').requestSubmit()");
    await until(()=>evaluate("active && !document.querySelector('#workspace').hidden"));
    await evaluate("window.releaseUpload()");
    await until(()=>evaluate("!uploadPending"));
    if (!(await evaluate("window.staleUploadActions===0 && document.querySelector('#upload-status').textContent===''"))) throw new Error('A previous login changed the new session after upload cancellation.');
    await evaluate("window.fetch=window.logoutBaseFetch");
    console.log(JSON.stringify({browser:"Chrome headless",streamedFullFileHash:true,uploadStoppedAndResumed:true,uploadPauseStateVerified:true,receiverSHA256Complete:true,destinationHeldStable:true,uploadToEitherPane:true,otherPaneNavigable:true,staleLoginUploadIgnored:true,mobileWidth:390,mobileOverflow:false}));
  } else if (options.downloadMode) {
    await request("Browser.setDownloadBehavior",{behavior:"allow",downloadPath:options.downloadDirectory});
    await evaluate(`window.mountedOnlyFetch=window.fetch;window.mountedOnlyScans=0;
      window.fetch=(url,opts)=>{if(url==='/api/discovery')return Promise.resolve(new Response(JSON.stringify({enabled:false,volumes:[],mounted_shares:[{id:'photos',dsm_path:'/volume1/photos'}]}),{status:200}));if(url==='/api/discovery/approved')return Promise.resolve(new Response('[]',{status:200}));if(url==='/api/discovery/mounted')return Promise.resolve(new Response(JSON.stringify({source:'mounted',shares:[{name:'photos',state:'candidate',dsm_path:'/volume1/photos',approval_token:'synthetic'}]}),{status:200}));if(url==='/api/discovery/scan')window.mountedOnlyScans++;return window.mountedOnlyFetch(url,opts)};
      document.querySelector('#discovery').click();`);
    await until(()=>evaluate("document.querySelector('#discovery-results [data-state=candidate] strong')?.textContent==='photos'"));
    if (!(await evaluate("document.querySelector('#discovery-origin').textContent==='연결된 폴더' && document.querySelector('#discovery-form button').disabled && window.mountedOnlyScans===0"))) throw new Error('Explicit mounted-only shares were not shown with DSM scanning disabled.');
    await evaluate("closeDiscovery();window.fetch=window.mountedOnlyFetch");
    await evaluate(`window.savedDiscoveryFetch=window.fetch;window.batchCalls=[];window.batchFail=false;window.approvalReads=0;
      window.fetch=async (url,opts)=>{if(url==='/api/discovery/approve'){const body=JSON.parse(opts.body);window.batchCalls.push(body.dsm_path);if(window.batchFail && window.batchCalls.length===2)return new Response(JSON.stringify({error:'synthetic error'}),{status:503,headers:{'Content-Type':'application/json'}});return new Response(JSON.stringify({id:'dsm-'+String(window.batchCalls.length).padStart(24,'0'),dsm_path:body.dsm_path}),{status:200,headers:{'Content-Type':'application/json'}})}if(url==='/api/discovery/approved'){window.approvalReads++;return new Response('[]',{status:200,headers:{'Content-Type':'application/json'}})}return window.savedDiscoveryFetch(url,opts)};
      window.batchFixtures={source:'mounted',shares:['one','two','three'].map(name=>({name,state:'candidate',dsm_path:'/volume1/'+name,approval_token:'synthetic-'+name}))};
      document.querySelector('#discovery-panel').hidden=false;renderDiscoveryResult(window.batchFixtures,discoveryToken);`);
    if (!(await evaluate("!document.querySelector('#discovery-batch').hidden && document.querySelector('#discovery-connect-selected').disabled"))) throw new Error('Bulk share connection lacked explicit selection.');
    await evaluate("document.querySelector('#discovery-select-all').click();document.querySelector('#discovery-connect-selected').click()");
    await until(()=>evaluate("!shareApprovalBusy && window.batchCalls.length===3 && document.querySelectorAll('#discovery-results [data-state=configured]').length===3"));
    if (!(await evaluate("document.querySelector('#discovery-message').textContent.includes('3개 폴더') && window.batchCalls.join(',')==='/volume1/one,/volume1/two,/volume1/three'"))) throw new Error('Bulk read-only approval did not finish in order.');
    await evaluate("window.batchCalls=[];window.approvalReads=0;window.batchFail=true;renderDiscoveryResult(window.batchFixtures,discoveryToken);document.querySelector('#discovery-select-all').click();document.querySelector('#discovery-connect-selected').click()");
    await until(()=>evaluate("!shareApprovalBusy && window.batchCalls.length===2 && document.querySelector('#discovery-message').textContent.includes('중단됨')"));
    if (!(await evaluate("document.querySelectorAll('#discovery-results [data-state=configured]').length===1 && document.querySelectorAll('#discovery-results [data-state=candidate]')[0].querySelector('.approve-share').disabled && window.batchCalls.length===2 && window.approvalReads===1"))) throw new Error('Bulk approval failed to refresh or continued after an uncertain result.');
    await evaluate(`window.batchCalls=[];window.releaseBatch=null;window.fetch=(url,opts)=>{if(url==='/api/discovery/approve'){const body=JSON.parse(opts.body);window.batchCalls.push(body.dsm_path);return new Promise(resolve=>{window.releaseBatch=()=>resolve(new Response(JSON.stringify({id:'dsm-000000000000000000000001',dsm_path:body.dsm_path}),{status:200,headers:{'Content-Type':'application/json'}}))})}return window.savedDiscoveryFetch(url,opts)};renderDiscoveryResult(window.batchFixtures,discoveryToken);document.querySelector('#discovery-select-all').click();document.querySelector('#discovery-connect-selected').click()`);
    await until(()=>evaluate("window.releaseBatch!==null && shareApprovalBusy"));
    await evaluate("closeDiscovery();document.querySelector('#discovery-panel').hidden=false;renderDiscoveryResult(window.batchFixtures,discoveryToken)");
    if (!(await evaluate("document.querySelector('#discovery-select-all').disabled"))) throw new Error('A second share batch could start while the first request was pending.');
    await evaluate("window.releaseBatch()");
    await until(()=>evaluate("!shareApprovalBusy && !document.querySelector('#discovery-select-all').disabled"));
    if (!(await evaluate("window.batchCalls.length===1 && document.querySelectorAll('#discovery-results [data-state=configured]').length===0"))) throw new Error('Closing share settings allowed stale requests or results.');
    await evaluate("window.fetch=window.savedDiscoveryFetch;closeDiscovery()");
    if (!(await evaluate("['source','target'].every(id=>document.querySelector('#'+id+' .history-back').textContent.includes('뒤로') && document.querySelector('#'+id+' .up').textContent.includes('위로'))"))) throw new Error("Navigation buttons did not show clear labels.");
    const safeShareClose=await (async()=>{
      const result=await request('Runtime.evaluate',{awaitPromise:true,returnByValue:true,expression:`(async()=>{
        const original=window.fetch; let removeCalls=0;
        window.fetch=(url,options)=>{
          if(url==='/api/discovery/approved') return Promise.resolve(new Response(JSON.stringify([{id:'synthetic',name:'시험',identity:'test',state:'active'}]),{status:200,headers:{'Content-Type':'application/json'}}));
          if(url==='/api/discovery/remove') {removeCalls++;throw Error('unexpected removal');}
          return original(url,options);
        };
        try {
          document.querySelector('#discovery-panel').hidden=false;
          document.querySelector('#dsm-password').value='synthetic';
          await refreshApprovedShares();
          const old=document.querySelector('#approved-shares .remove-share');
          old.click();
          const token=discoveryToken;
          closeDiscovery();old.click();
          return discoveryToken===token+1 && removeCalls===0 && document.querySelector('#dsm-password').value==='' && !old.isConnected;
        } finally {window.fetch=original;}
      })()`});
      if(result.exceptionDetails) throw Error('Share close fixture failed');
      return result.result.value;
    })();
    if (!safeShareClose) throw new Error('Closing share settings retained a stale removal confirmation.');
    await until(()=>evaluate("jobsSnapshot && !jobsLoading"));
    if (!(await evaluate(`(()=>{
      const original=jobsSnapshot, savedShow=showAllJobs;
      const result=original.results.find(row=>row.status==='fulfilled');
      if(!result) return false;
      try {
        const sample=(i,state)=>({spec:{id:i.toString(16).padStart(64,'0'),name:'sample-'+i,target_node:result.value.node,target_share:'received',target_path:'.'},state,bytes:1,source_meta:{size:1,sha256:'a'.repeat(64)},received_sha256:'a'.repeat(64),updated:new Date(1700000000000+i*1000).toISOString()});
        const records=[...Array.from({length:9},(_,i)=>sample(i+1,'complete')),sample(10,'running'),sample(11,'paused'),sample(12,'failed')];
        jobsSnapshot={...original,results:[{status:'fulfilled',value:{...result.value,jobs:records}}],requestedNodes:[result.value.node]};
        showAllJobs=false;renderJobs();
        const compact=displayedJobs.length===8 && ['running','paused','failed'].every(state=>displayedJobs.some(job=>job.state===state)) && !document.querySelector('#jobs-more').hidden;
        document.querySelector('#jobs-more').click();
        const expanded=displayedJobs.length===12 && document.querySelector('#jobs-more').textContent==='접기';
        document.querySelector('#jobs-more').click();
        document.querySelector('#jobs-state').value='complete';renderJobs();
        const filtered=displayedJobs.length===9 && document.querySelector('#jobs-more').hidden;
        document.querySelector('#jobs-state').value='';
        return compact && expanded && filtered;
      } finally {jobsSnapshot=original;showAllJobs=savedShow;document.querySelector('#jobs-state').value='';renderJobs();updateJobControls();}
    })()`))) throw new Error("Copy history did not keep active and failed work visible or reveal completed records.");
    await until(()=>evaluate("source.entries!==null && target.destinationState==='ready' && target.path==='.'"));
    await evaluate("document.querySelector('#target .row').focus();document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'a',ctrlKey:true,bubbles:true,cancelable:true}))");
    if (!(await evaluate("target.selected.size===target.visibleEntries.length && target.selected.size>1 && document.querySelector('#download-target').disabled"))) throw new Error('Right-pane Ctrl+A or multi-file download guard failed.');
    await evaluate("document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))");
    if (!(await evaluate("target.selected.size===0"))) throw new Error('Right-pane Escape failed.');
    await evaluate(`window.syntheticDrag=(name,destination)=>{
      const row=[...document.querySelectorAll('#source .row')].find(item=>item.title===name);
      const transfer=new DataTransfer();
      row.dispatchEvent(new DragEvent('dragstart',{bubbles:true,cancelable:true,dataTransfer:transfer}));
      destination.dispatchEvent(new DragEvent('dragover',{bubbles:true,cancelable:true,dataTransfer:transfer}));
      destination.dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:transfer}));
      row.dispatchEvent(new DragEvent('dragend',{bubbles:true,cancelable:true,dataTransfer:transfer}));
    }`);
    await evaluate(`window.dragFetch=window.fetch;window.dragRequests=0;window.fetch=(url,options)=>{
      if(typeof url==='string' && url==='/api/jobs' && options?.method==='POST') window.dragRequests++;
      return window.dragFetch(url,options);
    };
    const outside=new DataTransfer();outside.setData('application/x-ntm-selection','foreign');
    document.querySelector('#target .files').dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:outside}));
    syntheticDrag('drag-root.txt',[...document.querySelectorAll('#target .row')].find(row=>row.title==='drag-existing.txt'));
    const stale=new DataTransfer(),row=[...document.querySelectorAll('#source .row')].find(item=>item.title==='drag-root.txt');
    row.dispatchEvent(new DragEvent('dragstart',{bubbles:true,cancelable:true,dataTransfer:stale}));
    [...document.querySelectorAll('#source .row')].find(item=>item.title==='drag-folder.txt').click();
    document.querySelector('#target .files').dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:stale}));
    row.dispatchEvent(new DragEvent('dragend',{bubbles:true,cancelable:true,dataTransfer:stale}));
    window.savedDestinationState=target.destinationState;target.destinationState='read_only';updateCopy();
    syntheticDrag('drag-root.txt',document.querySelector('#target .files'));
    target.destinationState=window.savedDestinationState;updateCopy();`);
    await setTimeout(150);
    if (!(await evaluate("window.dragRequests===0"))) throw new Error("External, stale or file-target drag created a copy.");
    await evaluate(`window.delayedDragFetch=window.fetch;window.releaseDragListing=null;
      window.fetch=(url,options)=>{
        const parsed=typeof url==='string'?new URL(url,location.href):null;
        if(parsed?.pathname==='/api/files' && parsed.searchParams.get('node')==='demo-b' && parsed.searchParams.get('path')==='archive')
          return new Promise((resolve,reject)=>{window.releaseDragListing=()=>window.delayedDragFetch(url,options).then(resolve,reject)});
        return window.delayedDragFetch(url,options);
      };
      syntheticDrag('drag-root.txt',[...document.querySelectorAll('#target .row')].find(row=>row.title==='archive'));`);
    await until(()=>evaluate("typeof window.releaseDragListing==='function'"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='drag-folder.txt').click();window.fetch=window.delayedDragFetch;window.releaseDragListing()");
    await until(()=>evaluate("target.path==='archive' && target.entries!==null && !target.pageLoading"));
    await setTimeout(150);
    if (!(await evaluate("window.dragRequests===0"))) throw new Error("Changed selection was copied after delayed folder loading.");
    await evaluate("document.querySelector('#target .up').click()");
    await until(()=>evaluate("target.path==='.' && target.destinationState==='ready' && target.entries!==null"));
    await evaluate("window.fetch=window.dragFetch;clearFileSelection(source);updateSelection(source);document.querySelector('#source input[aria-label=\"drag-root.txt 복사 선택\"]').click();document.querySelector('#source input[aria-label=\"drag-folder.txt 복사 선택\"]').click();syntheticDrag('drag-root.txt',document.querySelector('#target .files'))");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden && document.querySelectorAll('#copy-preview li').length===2"));
    await evaluate("document.querySelector('#copy-cancel').click();clearFileSelection(source);updateSelection(source)");
    await evaluate("syntheticDrag('drag-root.txt',document.querySelector('#target .files'))");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-root.txt') && row.textContent.includes('검증 완료'))"));
    await evaluate("syntheticDrag('drag-tree',document.querySelector('#target .files'))");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-tree') && row.textContent.includes('검증 완료'))"));
    await evaluate("syntheticDrag('drag-folder.txt',[...document.querySelectorAll('#target .row')].find(row=>row.title==='archive'))");
    await until(()=>evaluate("target.path==='archive' && [...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-folder.txt') && row.textContent.includes('검증 완료'))"));
    await evaluate("document.querySelector('#target .up').click()");
    await until(()=>evaluate("target.path==='.' && target.destinationState==='ready' && target.entries!==null"));
    await evaluate("syntheticDrag('drag-existing.txt',document.querySelector('#target .files'))");
    await until(()=>evaluate("!copyPending && document.querySelector('#notice').textContent.includes('drag-existing.txt')"));
    if (!(await evaluate("copyRecovery===null"))) throw new Error("Destination conflict triggered an automatic retry.");
    await evaluate("clearFileSelection(source);updateSelection(source);document.querySelector('#notice').textContent=''");
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='drag-mouse.txt').scrollIntoView({block:'center'})");
    await evaluate("window.mouseDragEvents=[];for(const type of ['dragstart','dragover','drop','dragend'])document.addEventListener(type,event=>mouseDragEvents.push({type,types:[...(event.dataTransfer?.types||[])],target:event.target.closest('.pane')?.id}),{capture:true})");
    const dragPoints=await evaluate(`(()=>{
      const a=[...document.querySelectorAll('#source .row')].find(row=>row.title==='drag-mouse.txt').getBoundingClientRect();
      const b=document.querySelector('#target .destination-action').getBoundingClientRect();
      return {sx:a.left+a.width/2,sy:a.top+a.height/2,tx:b.left+b.width/2,ty:b.top+b.height/2};
    })()`);
    if (!(dragPoints.sy>0 && dragPoints.sy<900 && dragPoints.ty>0 && dragPoints.ty<900)) throw new Error('Mouse drag targets were offscreen');
    await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:dragPoints.sx,y:dragPoints.sy});
    await request('Input.dispatchMouseEvent',{type:'mousePressed',x:dragPoints.sx,y:dragPoints.sy,button:'left',buttons:1,clickCount:1});
    await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:dragPoints.sx+12,y:dragPoints.sy+8,button:'left',buttons:1});
    for(let step=1;step<=12;step++) {
      await setTimeout(25);
      await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:dragPoints.sx+(dragPoints.tx-dragPoints.sx)*step/12,y:dragPoints.sy+(dragPoints.ty-dragPoints.sy)*step/12,button:'left',buttons:1});
    }
    await setTimeout(100);
    await request('Input.dispatchMouseEvent',{type:'mouseReleased',x:dragPoints.tx,y:dragPoints.ty,button:'left',buttons:0,clickCount:1});
    try { await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-mouse.txt') && row.textContent.includes('검증 완료'))")); }
    catch(error) { console.error(JSON.stringify(await evaluate("({events:mouseDragEvents,notice:document.querySelector('#notice').textContent,selected:source.selected.size})"))); throw error; }
    await evaluate("clearFileSelection(source);updateSelection(source)");
    await evaluate("source.node.value='demo-b';source.node.dispatchEvent(new Event('change'));target.node.value='demo-a';target.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.node.value==='demo-b' && source.share.value==='fixtures' && source.entries!==null && target.node.value==='demo-a' && target.destinationState==='ready'"));
    await evaluate("syntheticDrag('drag-reverse.txt',document.querySelector('#target .files'))");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-reverse.txt') && row.textContent.includes('검증 완료'))"));
    await evaluate("source.node.value='demo-a';source.node.dispatchEvent(new Event('change'));target.node.value='demo-b';target.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.node.value==='demo-a' && source.share.value==='fixtures' && source.entries!==null && target.node.value==='demo-b' && target.destinationState==='ready'"));
    await evaluate("target.share.value='fixtures';target.share.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("target.share.value==='fixtures' && target.entries!==null && [...document.querySelectorAll('#target .row')].some(row=>row.title==='drag-right.txt')"));
    await evaluate("document.querySelector('#target input[aria-label=\"nested 복사 선택\"]').click()");
    if (!(await evaluate("document.querySelector('#download-target').disabled"))) throw new Error('Folder download was enabled in the right pane.');
    await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='drag-right.txt').click()");
    if (!(await evaluate("!document.querySelector('#download-target').disabled"))) throw new Error('Selected right-pane file could not be downloaded.');
    await evaluate("document.querySelector('#download-target').click()");
    await until(async()=> (await readFile(join(options.downloadDirectory,'drag-right.txt'),'utf8').catch(()=>null))==='synthetic right to left drag');
    await evaluate("document.querySelector('#clear-selection-target').click()");
    if (!(await evaluate("document.querySelector('#download-target').disabled"))) throw new Error('Right-pane download retained a cleared selection.');
    await evaluate(`window.rightDrag=(name='drag-right.txt',destination=document.querySelector('#source .files'))=>{
      const row=[...document.querySelectorAll('#target .row')].find(item=>item.title===name),transfer=new DataTransfer();
      row.dispatchEvent(new DragEvent('dragstart',{bubbles:true,cancelable:true,dataTransfer:transfer}));
      destination.dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:transfer}));
      row.dispatchEvent(new DragEvent('dragend',{bubbles:true,cancelable:true,dataTransfer:transfer}));
    };rightDrag()`);
    await until(()=>evaluate("document.querySelector('#notice').textContent.includes('복사할 수 없습니다')"));
    await evaluate("source.share.value='received';source.share.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.share.value==='received' && source.destinationState==='ready' && source.entries!==null"));
    await evaluate("document.querySelector('#clear-selection-target').click()");
    await evaluate("document.querySelector('#target input[aria-label=\"drag-multi-a.txt 복사 선택\"]').click();document.querySelector('#target input[aria-label=\"drag-multi-b.txt 복사 선택\"]').click();rightDrag('drag-multi-a.txt')");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden && document.querySelectorAll('#copy-preview li').length===2"));
    await evaluate("document.querySelector('#copy-confirm').click()");
    await until(()=>evaluate("['drag-multi-a.txt','drag-multi-b.txt'].every(name=>[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes(name) && row.textContent.includes('검증 완료')))"));
    await evaluate("rightDrag('right-folder.txt',[...document.querySelectorAll('#source .row')].find(row=>row.title==='archive'))");
    await until(()=>evaluate("source.path==='archive' && [...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('right-folder.txt') && row.textContent.includes('검증 완료'))"));
    await evaluate("document.querySelector('#source .up').click()");
    await until(()=>evaluate("source.path==='.' && source.destinationState==='ready' && source.entries!==null"));
    await evaluate("rightDrag('right-guard.txt')");
    await until(()=>evaluate("!copyPending && document.querySelector('#notice').textContent.includes('right-guard.txt')"));
    await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='drag-right.txt').scrollIntoView({block:'center'})");
    const rightPoints=await evaluate(`(()=>{
      source.root.addEventListener('dragover',event=>mouseDragEvents.push({type:'source-after',effect:event.dataTransfer?.dropEffect,valid:!!validDrag(dragSession),writable:writablePane(source),hit:event.target.className,x:event.clientX,y:event.clientY}));
      const a=[...document.querySelectorAll('#target .row')].find(row=>row.title==='drag-right.txt').getBoundingClientRect();
      const b=document.querySelector('#source .file-columns').getBoundingClientRect();
      return {sx:a.left+a.width/2,sy:a.top+a.height/2,tx:b.left+b.width/2,ty:b.top+b.height/2};
    })()`);
    if (!(rightPoints.sy>0 && rightPoints.sy<900 && rightPoints.ty>0 && rightPoints.ty<900)) throw new Error('Reverse mouse drag targets were offscreen');
    await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:rightPoints.sx,y:rightPoints.sy});
    await request('Input.dispatchMouseEvent',{type:'mousePressed',x:rightPoints.sx,y:rightPoints.sy,button:'left',buttons:1,clickCount:1});
    await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:rightPoints.sx-12,y:rightPoints.sy+8,button:'left',buttons:1});
    for(let step=1;step<=12;step++) {
      await setTimeout(25);
      await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:rightPoints.sx+(rightPoints.tx-rightPoints.sx)*step/12,y:rightPoints.sy+(rightPoints.ty-rightPoints.sy)*step/12,button:'left',buttons:1});
    }
    await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:rightPoints.tx-2,y:rightPoints.ty,button:'left',buttons:1});
    await setTimeout(100);
    await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:rightPoints.tx,y:rightPoints.ty,button:'left',buttons:1});
    await setTimeout(100);
    await request('Input.dispatchMouseEvent',{type:'mouseReleased',x:rightPoints.tx,y:rightPoints.ty,button:'left',buttons:0,clickCount:1});
    try { await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-right.txt') && row.textContent.includes('검증 완료'))")); }
    catch(error) { console.error(JSON.stringify(await evaluate("({events:mouseDragEvents.slice(-20),notice:document.querySelector('#notice').textContent,left:source.destinationState,right:target.selected.size,confirmation:!document.querySelector('#copy-confirmation').hidden})"))); throw error; }
    await request("Emulation.setDeviceMetricsOverride",{width:320,height:640,deviceScaleFactor:1,mobile:true});
    await evaluate("document.querySelector('#mobile-target').click();document.querySelector('#clear-selection-target').click();document.querySelector('#target input[aria-label=\"drag-mobile.txt 복사 선택\"]').click();document.querySelector('#mobile-source').click()");
    if (!(await evaluate("!document.querySelector('#reverse-copy-action').hidden && !document.querySelector('#copy-to-source').disabled && document.querySelector('#mobile-target').textContent.includes('1') && document.documentElement.scrollWidth<=320"))) throw new Error('Reverse mobile copy was unavailable.');
    if (!(await evaluate("document.querySelector('#reverse-copy-route').textContent.includes('선택한 1개 항목') && document.querySelector('#reverse-copy-route').textContent.includes(source.share.selectedOptions[0].textContent)"))) throw new Error('Reverse copy did not show its destination.');
    await evaluate("document.querySelector('#copy-to-source').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('drag-mobile.txt') && row.textContent.includes('검증 완료'))"));
    await request("Emulation.clearDeviceMetricsOverride");
    await evaluate("source.share.value='fixtures';source.share.dispatchEvent(new Event('change'));target.share.value='received';target.share.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.share.value==='fixtures' && source.entries!==null && target.share.value==='received' && target.destinationState==='ready'"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='sort-small.bin').click();window.originalSharesFetch=window.fetch;window.originalShareIdentity=source.identity;window.fetch=async (...args)=>{const response=await window.originalSharesFetch(...args);const url=new URL(args[0],location.href);if(url.pathname==='/api/shares' && url.searchParams.get('node')==='demo-a'){const shares=await response.json();shares.push({id:'synthetic-extra',name:'synthetic-extra',writable:false});return new Response(JSON.stringify(shares),{status:200,headers:{'Content-Type':'application/json'}})}return response;}");
    const shareRefresh = await request('Runtime.evaluate',{expression:"refreshSharesAfterDiscovery(source,discoveryToken)",awaitPromise:true,returnByValue:true});
    if (shareRefresh.exceptionDetails) throw new Error('Refreshing share choices failed.');
    if (!(await evaluate("source.selected.has('sort-small.bin') && source.identity===window.originalShareIdentity && source.path==='.' && [...source.share.options].some(option=>option.value==='synthetic-extra')"))) throw new Error('Refreshing shares reset an unrelated selection.');
    await evaluate("window.fetch=window.originalSharesFetch");
    const shareRestore = await request('Runtime.evaluate',{expression:"refreshSharesAfterDiscovery(source,discoveryToken)",awaitPromise:true,returnByValue:true});
    if (shareRestore.exceptionDetails || !(await evaluate("source.selected.has('sort-small.bin') && ![...source.share.options].some(option=>option.value==='synthetic-extra')"))) throw new Error('Refreshing shares did not preserve the existing pane.');
    await evaluate("window.fetch=async (...args)=>{const response=await window.originalSharesFetch(...args);const url=new URL(args[0],location.href);if(url.pathname==='/api/shares' && url.searchParams.get('node')==='demo-a'){const shares=await response.json();return new Response(JSON.stringify(shares.filter(share=>share.id!=='fixtures')),{status:200,headers:{'Content-Type':'application/json'}})}return response;}");
    const removedShare = await request('Runtime.evaluate',{expression:"refreshSharesAfterDiscovery(source,discoveryToken,'fixtures')",awaitPromise:true,returnByValue:true});
    if (removedShare.exceptionDetails || !(await evaluate("source.share.value==='received' && source.selected.size===0 && source.entries!==null"))) throw new Error('Removing the active share kept its old file selection or location.');
    await evaluate("window.fetch=window.originalSharesFetch;loadShares(source,{share:'fixtures',path:'.',query:null})");
    await until(()=>evaluate("source.share.value==='fixtures' && source.entries!==null && source.identity.length===64"));
    await evaluate("document.querySelector('#clear-selection').click()");
    if (!(await evaluate("document.querySelector('#download').disabled"))) throw new Error("Download was enabled without a selected file.");
    if (!(await evaluate("size(0)==='0 B' && size(1024)==='1.0 KB' && size(1024**2)==='1.0 MB' && size(1024**3)==='1.0 GB' && size(1024**4)==='1.0 TB' && size(1024**5)==='1.0 PB'"))) throw new Error("File-size units were incorrect.");
    if (!(await evaluate("(()=>{const job={state:'running',bytes:10,source_meta:{size:100},bytes_per_second:12.34567};return byteRate(125000000)==='125 MB/s' && byteRate(250000000)==='250 MB/s' && transferRateText({...job,source_meta:{size:0},pending_source:{size:100},bytes_per_second:25000000})===' · 현재 25 MB/s' && transferRateText(job)===' · 현재 <0.01 MB/s' && transferRateText({...job,bytes_per_second:0.2})===' · 현재 <0.01 MB/s' && transferRateText({...job,state:'paused'})==='' && transferRateText({...job,state:'complete'})==='' && transferRateText({...job,bytes:100})==='' && transferRateText({...job,bytes_per_second:0})==='';})()"))) throw new Error("Transfer speed displayed a misleading or overly precise value.");
    await request("Emulation.setDeviceMetricsOverride",{width:320,height:640,deviceScaleFactor:1,mobile:true});
    await evaluate("document.querySelector('#mobile-source').click()");
    if (!(await evaluate("(()=>{const row=[...document.querySelectorAll('#source .row')].find(item=>item.title.startsWith('long-name-'));const label=row?.querySelector('span');return !!label && label.textContent.includes(row.title) && label.scrollHeight===label.clientHeight && label.clientHeight>parseFloat(getComputedStyle(label).fontSize)*1.5 && document.documentElement.scrollWidth<=320})()"))) throw new Error("Long file name was clipped or overflowed on mobile.");
    await request("Emulation.clearDeviceMetricsOverride");
    if (!(await evaluate("/2023/.test([...document.querySelectorAll('#source .row')].find(row=>row.title==='sort-small.bin').querySelector('.file-date').textContent) && [...document.querySelectorAll('#source .row')].find(row=>row.title==='sort-small.bin').querySelector('.file-size').textContent==='1 B' && [...document.querySelectorAll('#source .row')].find(row=>row.title==='sort-large.bin').querySelector('.file-size').textContent==='4 B' && document.querySelectorAll('#target .column-sort').length===3"))) throw new Error("File sizes, dates or column headers were missing.");
    await evaluate("document.querySelector('#source .row').focus();document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'a',ctrlKey:true,bubbles:true,cancelable:true}))");
    if (!(await evaluate("source.selected.size===source.visibleEntries.length && source.selected.size>0"))) throw new Error("Ctrl+A did not select the visible files.");
    await evaluate("document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))");
    if (!(await evaluate("source.selected.size===0"))) throw new Error("Escape did not clear the file selection.");
    await evaluate("window.keyboardRows=[...document.querySelectorAll('#source .row')];keyboardRows[0].focus();document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true,cancelable:true}))");
    if (!(await evaluate("document.activeElement===keyboardRows[1] && source.selected.size===1 && source.selected.has(keyboardRows[1].closest('li').dataset.path)"))) throw new Error("Arrow navigation did not focus and select the next item.");
    await evaluate("document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:' ',bubbles:true,cancelable:true}))");
    if (!(await evaluate("source.selected.size===0"))) throw new Error("Space did not toggle the focused item.");
    await evaluate("keyboardRows[0].focus();document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'End',bubbles:true,cancelable:true}))");
    if (!(await evaluate("document.activeElement===keyboardRows.at(-1) && source.selected.size===1"))) throw new Error("End did not select the last visible item.");
    await evaluate("document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))");
    if (!(await evaluate("(()=>{const input=document.querySelector('#source .file-filter');const event=new KeyboardEvent('keydown',{key:'a',ctrlKey:true,bubbles:true,cancelable:true});input.dispatchEvent(event);return !event.defaultPrevented && source.selected.size===0})()"))) throw new Error("Ctrl+A interfered with text editing.");
    await evaluate("document.querySelector('#source input[aria-label=\"sort-small.bin 복사 선택\"]').click();document.querySelector('#source input[aria-label=\"sort-large.bin 복사 선택\"]').click()");
    if (!(await evaluate("document.querySelector('#selection-summary').textContent.includes('선택 2개 · 파일 합계 5 B')"))) throw new Error("Selected file sizes were not added.");
    await evaluate("document.querySelector('#source input[aria-label=\"large-list 복사 선택\"]').click()");
    if (!(await evaluate("document.querySelector('#selection-summary').textContent.includes('선택 3개 · 파일 합계 5 B')"))) throw new Error("Folder selection was incorrectly counted as file size.");
    await evaluate("document.querySelector('#clear-selection').click();[...document.querySelectorAll('#source .row')].find(row=>row.title==='sort-small.bin').click();document.querySelector('#source .column-sort[data-column=size]').click()");
    if (!(await evaluate("source.selected.size===1 && source.selected.has('sort-small.bin') && [...document.querySelectorAll('#source .row')].find(row=>row.title==='sort-small.bin').classList.contains('selected') && !document.querySelector('#download').disabled"))) throw new Error("Sorting lost the selected file.");
    if (!(await evaluate("source.sort.value==='size' && [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-large.bin') < [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-small.bin') && target.sort.value==='name'"))) throw new Error("Descending size sorting or pane independence failed.");
    await evaluate("document.querySelector('#source .column-sort[data-column=size]').click()");
    if (!(await evaluate("source.sort.value==='size-asc' && [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-small.bin') < [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-large.bin')"))) throw new Error("Ascending size sorting failed.");
    await evaluate("document.querySelector('#source .column-sort[data-column=modified]').click()");
    if (!(await evaluate("source.sort.value==='modified' && [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-large.bin') < [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-small.bin')"))) throw new Error("Newest-first sorting failed.");
    await evaluate("document.querySelector('#source .column-sort[data-column=modified]').click()");
    if (!(await evaluate("source.sort.value==='modified-asc' && [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-small.bin') < [...document.querySelectorAll('#source .row')].findIndex(row=>row.title==='sort-large.bin')"))) throw new Error("Oldest-first sorting failed.");
    await evaluate("document.querySelector('#source .column-sort[data-column=name]').click()");
    if (!(await evaluate("source.sort.value==='name' && document.querySelector('#source .column-sort[data-column=name]').getAttribute('aria-label').includes('오름차순')"))) throw new Error("Name sort header was not updated.");
    await evaluate("document.querySelector('#source .file-sort').value='size';document.querySelector('#source .file-sort').dispatchEvent(new Event('change'))");
    if (!(await evaluate("source.selected.size===1 && source.selected.has('sort-small.bin')"))) throw new Error("Sort menu lost the selected file.");
    await evaluate("document.querySelector('#source .file-filter').value='sort-large';document.querySelector('#source .file-filter').dispatchEvent(new Event('input'))");
    if (!(await evaluate("source.selected.size===0 && document.querySelector('#download').disabled"))) throw new Error("Filtering retained a hidden selection.");
    await evaluate("document.querySelector('#source .file-filter').value='';document.querySelector('#source .file-filter').dispatchEvent(new Event('input'));document.querySelector('#source .file-sort').value='name';document.querySelector('#source .file-sort').dispatchEvent(new Event('change'))");
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='large-list').click()");
    await until(()=>evaluate("source.entries?.length===500 && source.cursor && !source.pageLoading"));
    if (!(await evaluate("(()=>{const row=document.querySelector('#source .row');const event=new KeyboardEvent('keydown',{key:'a',ctrlKey:true,bubbles:true,cancelable:true});row.dispatchEvent(event);return event.defaultPrevented && source.selected.size===0 && document.querySelector('#notice').textContent.includes('100개')})()"))) throw new Error("Ctrl+A bypassed the selection limit.");
    await evaluate("source.list.scrollTop=1000;source.list.dispatchEvent(new Event('scroll'));window.savedHistoryScroll=source.list.scrollTop;document.querySelector('#source .up').click()");
    await until(()=>evaluate("source.entries!==null && source.path==='.'"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(()=>evaluate("source.entries?.length===500 && source.path==='large-list' && !source.pageLoading"));
    if (!(await evaluate("Math.abs(source.list.scrollTop-window.savedHistoryScroll)<2"))) throw new Error("Back navigation lost the previous list position.");
    await evaluate("document.querySelector('#source .up').click()");
    await until(()=>evaluate("source.entries!==null && source.path==='.'"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='large-list').click()");
    await until(()=>evaluate("source.entries?.length===500 && source.path==='large-list' && !source.pageLoading"));
    if (!(await evaluate("Math.abs(source.list.scrollTop-window.savedHistoryScroll)<2"))) throw new Error("Reopening a folder lost its previous list position.");
    await request("Emulation.setFocusEmulationEnabled", {enabled:true});
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='item-0000.txt').click();[...document.querySelectorAll('#source .row')].find(row=>row.title==='item-0000.txt').focus();source.list.scrollTop=source.list.scrollHeight;window.pageScroll=source.list.scrollTop;source.list.dispatchEvent(new Event('scroll'))");
    await until(()=>evaluate("source.entries?.length===510 && !source.cursor && !source.pageLoading"));
    if (!(await evaluate("source.selected.has('large-list/item-0000.txt') && source.list.scrollTop>=window.pageScroll-2 && document.activeElement?.title==='item-0000.txt'"))) throw new Error("Automatic listing lost selection, focus or scroll position.");
    await evaluate("source.list.scrollTop=source.list.scrollHeight;source.list.dispatchEvent(new Event('scroll'));window.deepHistoryScroll=source.list.scrollTop;document.querySelector('#source .up').click()");
    await until(()=>evaluate("source.entries!==null && source.path==='.'"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(()=>evaluate("source.entries?.length===510 && source.path==='large-list' && !source.pageLoading && !source.restoringPosition"));
    if (!(await evaluate("Math.abs(source.list.scrollTop-window.deepHistoryScroll)<2"))) throw new Error("Back navigation did not restore a position on a later page.");
    await evaluate("source.list.scrollTop=source.list.scrollHeight;source.list.dispatchEvent(new Event('scroll'));document.querySelector('#source .up').click()");
    await until(()=>evaluate("source.entries!==null && source.path==='.'"));
    await evaluate("window.deepFetch=window.fetch;window.deepAttempts=0;window.fetch=async (...args)=>{if(typeof args[0]==='string' && args[0].startsWith('/api/files?') && new URL(args[0],location.href).searchParams.has('cursor')){window.deepAttempts++;return new Response(JSON.stringify({error:'다시 시도하세요.'}),{status:503,headers:{'Content-Type':'application/json'}})}return window.deepFetch(...args)};document.querySelector('#source .history-back').click()");
    await until(()=>evaluate("source.pageError && !source.pageLoading && !source.restoringPosition"));
    await setTimeout(150);
    if (!(await evaluate("window.deepAttempts===1 && source.entries.length===500 && !document.querySelector('#source .more-files').hidden"))) throw new Error("Restoring a position retried a failed page automatically.");
    await evaluate("window.fetch=window.deepFetch;document.querySelector('#source .more-files').click()");
    await until(()=>evaluate("source.entries?.length===510 && !source.pageLoading"));
    await evaluate("source.list.scrollTop=0;source.list.dispatchEvent(new Event('scroll'));document.querySelector('#source .reload-files').click()");
    await until(()=>evaluate("source.entries?.length===500 && source.cursor && !source.pageLoading"));
    await evaluate("window.originalPageFetch=window.fetch;window.pageAttempts=0;window.fetch=async (...args)=>{if(typeof args[0]==='string' && args[0].startsWith('/api/files?') && new URL(args[0],location.href).searchParams.has('cursor')){window.pageAttempts++;if(window.pageAttempts===1)return new Response(JSON.stringify({error:'다시 시도하세요.'}),{status:503,headers:{'Content-Type':'application/json'}})}return window.originalPageFetch(...args)};source.list.scrollTop=source.list.scrollHeight;source.list.dispatchEvent(new Event('scroll'))");
    await until(()=>evaluate("source.pageError && !source.pageLoading && window.pageAttempts===1"));
    await evaluate("source.list.dispatchEvent(new Event('scroll'));source.list.dispatchEvent(new Event('scroll'))");
    await setTimeout(150);
    if (!(await evaluate("window.pageAttempts===1 && !document.querySelector('#source .more-files').hidden"))) throw new Error("Page failure triggered an automatic retry.");
    await evaluate("document.querySelector('#source .more-files').click()");
    await until(()=>evaluate("source.entries?.length===510 && !source.cursor && !source.pageLoading && window.pageAttempts===2"));
    await evaluate("window.fetch=window.originalPageFetch;source.list.scrollTop=0;source.list.dispatchEvent(new Event('scroll'));document.querySelector('#source .reload-files').click()");
    await until(()=>evaluate("source.entries?.length===500 && source.cursor && !source.pageLoading"));
    await request("Emulation.setDeviceMetricsOverride",{width:320,height:640,deviceScaleFactor:1,mobile:true});
    if (!(await evaluate("document.querySelector('#source .history-back').getBoundingClientRect().height>=40 && document.documentElement.scrollWidth<=320"))) throw new Error("Mobile back button was too small or overflowed.");
    await evaluate("document.querySelector('#mobile-source').click();source.list.scrollTop=source.list.scrollHeight;source.list.dispatchEvent(new Event('scroll'))");
    await until(()=>evaluate("source.entries?.length===510 && !source.cursor && !source.pageLoading"));
    await evaluate("document.querySelector('#mobile-target').click();target.node.value='demo-a';target.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("target.entries!==null && target.node.value==='demo-a' && target.share.options.length===2"));
    await evaluate("target.share.value='fixtures';target.share.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("target.entries!==null && target.share.value==='fixtures' && [...document.querySelectorAll('#target .row')].some(row=>row.title==='large-list')"));
    await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='large-list').click()");
    await until(()=>evaluate("target.entries?.length===500 && target.cursor && !target.pageLoading"));
    await evaluate("target.list.scrollTop=target.list.scrollHeight;target.list.dispatchEvent(new Event('scroll'))");
    await until(()=>evaluate("target.entries?.length===510 && !target.cursor && !target.pageLoading"));
    await evaluate("target.list.scrollTop=target.list.scrollHeight;target.list.dispatchEvent(new Event('scroll'));window.mobileHistoryScroll=target.list.scrollTop;document.querySelector('#target .up').click()");
    await until(()=>evaluate("target.entries!==null && target.path==='.'"));
    await evaluate("document.querySelector('#target .history-back').click();document.querySelector('#mobile-source').click()");
    await until(()=>evaluate("target.entries!==null && target.path==='large-list' && target.restoreWhenVisible"));
    await evaluate("document.querySelector('#mobile-target').click()");
    await until(()=>evaluate("target.entries?.length===510 && !target.pageLoading && !target.restoringPosition && !target.restoreWhenVisible"));
    if (!(await evaluate("Math.abs(target.list.scrollTop-window.mobileHistoryScroll)<2"))) throw new Error("Hidden mobile pane did not restore its later-page position.");
    await evaluate("target.node.value='demo-b';target.node.dispatchEvent(new Event('change'));document.querySelector('#mobile-source').click()");
    await until(()=>evaluate("target.entries!==null && target.node.value==='demo-b' && target.share.value==='received'"));
    await request("Emulation.setDeviceMetricsOverride",{width:1280,height:900,deviceScaleFactor:1,mobile:false});
    await evaluate("document.querySelector('#source .up').click()");
    await until(()=>evaluate("source.entries!==null && source.path==='.'"));
    if (!(await evaluate("(()=>{const hit=document.querySelector('#source input[aria-label=\"nested 복사 선택\"]').closest('.select-file-hit');const rect=hit.getBoundingClientRect();return rect.width>=40 && rect.height>=40})()"))) throw new Error("Folder selection touch target was too small.");
    await evaluate("document.querySelector('#source input[aria-label=\"nested 복사 선택\"]').closest('.select-file-hit').click()");
    if (!(await evaluate("source.path==='.' && source.selected.has('nested') && document.querySelector('#source input[aria-label=\"nested 복사 선택\"]').checked"))) throw new Error("Folder selection did not work from the larger hit area.");
    await evaluate("document.querySelector('#source input[aria-label=\"nested 복사 선택\"]').closest('.select-file-hit').click()");
    if (!(await evaluate("source.path==='.' && source.selected.size===0"))) throw new Error("Folder selection did not clear.");
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='hello-demo-a.txt').click()");
    if (!(await evaluate("source.selected.size===1 && !document.querySelector('#swap-panes').disabled"))) throw new Error("Swap was unavailable for the two open folders.");
    await evaluate("document.querySelector('#swap-panes').click()");
    await until(() => evaluate("source.node.value==='demo-b' && source.share.value==='received' && source.entries!==null && target.node.value==='demo-a' && target.share.value==='fixtures' && target.entries!==null && source.identity.length===64 && target.identity.length===64"));
    if (!(await evaluate("source.selected.size===0 && document.querySelector('#download').disabled && document.querySelector('#copy').disabled"))) throw new Error("Swap retained a selected source file.");
    await evaluate("document.querySelector('#swap-panes').click()");
    await until(() => evaluate("source.node.value==='demo-a' && source.share.value==='fixtures' && source.entries!==null && target.node.value==='demo-b' && target.share.value==='received' && target.entries!==null && source.identity.length===64 && target.identity.length===64"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='nested').click();[...document.querySelectorAll('#target .row')].find(row=>row.title==='archive').click()");
    await until(() => evaluate("source.entries!==null && source.path==='nested' && target.entries!==null && target.path==='archive' && !document.querySelector('#swap-panes').disabled"));
    await evaluate("document.querySelector('#swap-panes').click()");
    await until(() => evaluate("source.entries!==null && source.node.value==='demo-b' && source.path==='archive' && target.entries!==null && target.node.value==='demo-a' && target.path==='nested'"));
    await evaluate("document.querySelector('#swap-panes').click()");
    await until(() => evaluate("source.entries!==null && source.node.value==='demo-a' && source.path==='nested' && target.entries!==null && target.node.value==='demo-b' && target.path==='archive'"));
    await evaluate("document.querySelector('#source .up').click();document.querySelector('#target .up').click()");
    await until(() => evaluate("source.entries!==null && source.path==='.' && target.entries!==null && target.path==='.'"));
    for (const node of ["demo-a","demo-b"]) {
      await evaluate("document.querySelector('#source .node').value = " + JSON.stringify(node) + ";document.querySelector('#source .node').dispatchEvent(new Event('change'))");
      const name = "hello-" + node + ".txt";
      await until(() => evaluate("Array.from(document.querySelectorAll('#source .row')).some(button => button.title === " + JSON.stringify(name) + ")"));
      await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button => button.title === " + JSON.stringify(name) + ").click()");
      if (!(await evaluate("!document.querySelector('#download').disabled && document.querySelector('#file-details').textContent.includes('수정')"))) throw new Error("File download or metadata was unavailable.");
      await evaluate("document.querySelector('#download').click()");
      await until(async () => (await readFile(join(options.downloadDirectory,name),"utf8").catch(() => null)) === options.downloadExpected[node]);
    }
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-a'"));
    if (!(await evaluate("document.querySelector('#download').disabled"))) throw new Error("Changing history kept a selected file.");
    await evaluate("document.querySelector('#source .history-forward').click()");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b'"));
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button => button.title === 'nested').click()");
    await until(() => evaluate("source.entries !== null && source.path === 'nested'"));
    await evaluate("document.querySelector('#source .row').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowUp',altKey:true,bubbles:true,cancelable:true}))");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b' && source.path === '.'"));
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button => button.title === 'nested').click()");
    await until(() => evaluate("source.entries !== null && source.path === 'nested'"));
    await evaluate("document.querySelector('#source .row').dispatchEvent(new KeyboardEvent('keydown',{key:'Backspace',bubbles:true,cancelable:true}))");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b' && source.path === '.'"));
    await evaluate("Array.from(document.querySelectorAll('#source .row')).find(button => button.title === 'nested').click()");
    await until(() => evaluate("source.entries !== null && source.path === 'nested'"));
    if (!(await evaluate("(()=>{const input=document.querySelector('#source .file-filter');const event=new KeyboardEvent('keydown',{key:'ArrowUp',altKey:true,bubbles:true,cancelable:true});input.dispatchEvent(event);return !event.defaultPrevented && source.path==='nested'})()"))) throw new Error("Folder shortcuts interfered with text fields.");
    await evaluate("document.querySelector('#source .history-back').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowLeft',altKey:true,bubbles:true,cancelable:true}))");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b' && source.path === '.'"));
    await evaluate("document.querySelector('#source .history-forward').click()");
    await until(() => evaluate("source.entries !== null && source.path === 'nested'"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.path === '.'"));
    await evaluate("document.querySelector('#source .share').value='received';document.querySelector('#source .share').dispatchEvent(new Event('change'))");
    await until(() => evaluate("source.entries !== null && source.share.value === 'received' && source.path === '.'"));
    if (!(await evaluate("document.querySelector('#source .history-forward').disabled"))) throw new Error("A new location did not clear forward history.");
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b' && source.share.value === 'fixtures' && source.path === '.'"));
    await evaluate("document.querySelector('#source .history-forward').click()");
    await until(() => evaluate("source.entries !== null && source.share.value === 'received'"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.share.value === 'fixtures'"));
    await evaluate("document.querySelector('#source .search-open').click();document.querySelector('#source .search-query').value='hello';document.querySelector('#source .search-form').requestSubmit()");
    await until(() => evaluate("source.searchInfo?.query === 'hello' && source.entries !== null"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.searchInfo === null && source.path === '.'"));
    await evaluate("document.querySelector('#source .history-forward').click()");
    await until(() => evaluate("source.searchInfo?.query === 'hello' && source.entries !== null && document.querySelector('#source .search-query').value === 'hello'"));
    await evaluate("document.querySelector('#source .node').value='demo-a';document.querySelector('#source .node').dispatchEvent(new Event('change'))");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-a' && source.searchInfo === null"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b' && source.searchInfo?.query === 'hello' && document.querySelector('#source .path').textContent === '/'"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.searchInfo === null && source.share.value === 'fixtures'"));
    await evaluate("document.querySelector('#source .search-open').click();document.querySelector('#source .search-query').value='nested';document.querySelector('#source .search-form').requestSubmit()");
    await until(() => evaluate("source.searchInfo?.query === 'nested' && [...document.querySelectorAll('#source .row')].some(row=>row.title === 'nested')"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title === 'nested').click()");
    await until(() => evaluate("source.entries !== null && source.path === 'nested' && source.searchInfo === null"));
    await evaluate("document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.path === '.' && source.searchInfo?.query === 'nested'"));
    await evaluate("document.querySelector('#source .history-forward').click()");
    await until(() => evaluate("source.entries !== null && source.path === 'nested' && source.searchInfo === null"));
    await evaluate("document.querySelector('#source .history-back').click();");
    await until(() => evaluate("source.entries !== null && source.searchInfo?.query === 'nested'"));
    await evaluate("document.querySelector('#source .history-back').click();");
    await until(() => evaluate("source.entries !== null && source.path === '.' && source.searchInfo === null"));
    await evaluate("document.querySelector('#source .node').value='demo-a';document.querySelector('#source .node').dispatchEvent(new Event('change'))");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-a'"));
    await evaluate("window.removedHistoryNode=[...source.node.options].find(option=>option.value==='demo-b');window.removedHistoryNode.remove();document.querySelector('#source .history-back').click()");
    if (!(await evaluate("source.node.value === 'demo-a' && source.entries !== null && document.querySelector('#notice').textContent.includes('연결할 수 없습니다')"))) throw new Error("Missing history node changed the current location.");
    await evaluate("source.node.append(window.removedHistoryNode);document.querySelector('#source .history-back').click()");
    await until(() => evaluate("source.entries !== null && source.node.value === 'demo-b' && source.share.value === 'fixtures'"));
    if (!(await evaluate("document.querySelector('#notice').textContent===''"))) throw new Error("Resolved history error remained on screen.");
    if (!(await evaluate("target.node.value === 'demo-b' && target.path === '.'"))) throw new Error("History changed the other pane.");
    await evaluate("document.querySelector('#discovery-panel').hidden=false;renderDiscoveryResult({source:'mounted',shares:[{name:'Fixtures',state:'configured',export_id:'fixtures'}]},discoveryToken);document.querySelector('#discovery-results button').click()");
    await until(() => evaluate("document.querySelector('#discovery-panel').hidden && source.entries !== null && source.node.value==='demo-a' && source.share.value==='fixtures' && source.path==='.'"));
    await evaluate("document.querySelector('#discovery-panel').hidden=false;window.originalFetch=window.fetch;window.fetch=(...args)=>typeof args[0]==='string' && args[0].startsWith('/api/files?') ? Promise.resolve(new Response(JSON.stringify({error:'접근 권한이 없습니다.'}),{status:403,headers:{'Content-Type':'application/json'}})) : window.originalFetch(...args);renderDiscoveryResult({source:'mounted',shares:[{name:'Fixtures',state:'configured',export_id:'fixtures'}]},discoveryToken);document.querySelector('#discovery-results button').click()");
    await until(() => evaluate("!document.querySelector('#discovery-panel').hidden && document.querySelector('#discovery-message').textContent === '접근 권한이 없습니다.'"));
    await evaluate("window.fetch=window.originalFetch");
    await evaluate("document.querySelector('#discovery-panel').hidden=false;renderDiscoveryResult({source:'mounted',shares:[{name:'Missing',state:'configured',export_id:'missing'}]},discoveryToken);document.querySelector('#discovery-results button').click()");
    await until(() => evaluate("!document.querySelector('#discovery-panel').hidden && document.querySelector('#discovery-message').textContent === '공유 폴더를 열 수 없습니다.'"));
    await evaluate("document.querySelector('#discovery-panel').hidden=true;source.node.value='demo-b';source.node.dispatchEvent(new Event('change'))");
    await until(() => evaluate("source.entries !== null && source.node.value==='demo-b' && source.share.value==='fixtures'"));
    await evaluate("document.querySelector('#discovery-panel').hidden=false;window.originalFetch=window.fetch;window.fetch=async (...args)=>{if(typeof args[0]==='string' && args[0].startsWith('/api/shares?') && new URL(args[0],location.href).searchParams.get('node')==='demo-a'){window.waitingOpen=true;await new Promise(resolve=>window.releaseOpen=resolve)}return window.originalFetch(...args)};window.pendingOpen=openDiscoveredShare('fixtures',discoveryToken)");
    await until(() => evaluate("window.waitingOpen === true"));
    await evaluate("source.node.value='demo-b';source.node.dispatchEvent(new Event('change'))");
    await until(() => evaluate("source.entries !== null && source.node.value==='demo-b' && source.share.value==='fixtures'"));
    const pending = await request("Runtime.evaluate",{expression:"(async()=>{window.releaseOpen();await window.pendingOpen;window.fetch=window.originalFetch;return !document.querySelector('#discovery-panel').hidden && source.node.value==='demo-b' && source.share.value==='fixtures' && source.entries!==null})()",awaitPromise:true,returnByValue:true});
    if (pending.exceptionDetails || !pending.result.value) throw new Error("A stale share request changed the chosen server.");
    await evaluate("document.querySelector('#discovery-panel').hidden=true;window.originalFetch=window.fetch;window.fetch=async (...args)=>{const response=await window.originalFetch(...args);if(typeof args[0]==='string' && args[0].startsWith('/api/shares?') && new URL(args[0],location.href).searchParams.get('node')==='demo-a'){const shares=await response.json();for(let i=0;i<6;i++)shares.push({id:'example'+i,name:'Example '+i,writable:false});return new Response(JSON.stringify(shares),{status:200,headers:{'Content-Type':'application/json'}})}return response};source.node.value='demo-a';source.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.entries!==null && source.share.options.length===8 && document.querySelector('#source .share-shortcuts').children.length===0"));
    if (!(await evaluate("[...source.share.options].some(option=>option.value==='received') && document.querySelector('#source .share-shortcuts').getBoundingClientRect().height===0"))) throw new Error("Many shares were hidden or crowded the browser.");
    await evaluate("source.share.value='received';source.share.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.entries!==null && source.share.value==='received'"));
    await evaluate("window.fetch=window.originalFetch;source.node.value='demo-b';source.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.entries!==null && source.share.value==='fixtures' && document.querySelector('#source .share-shortcuts').children.length===2"));
    if (options.screenshot) {
      const layout = await request("Page.getLayoutMetrics");
      const captured = await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:true,
        clip:{x:0,y:0,width:layout.cssContentSize.width,height:Math.min(layout.cssContentSize.height,1400),scale:1}});
      await writeFile(options.screenshot,Buffer.from(captured.data,"base64"));
    }
    await evaluate("document.querySelector('#source input[aria-label=\"nested 복사 선택\"]').click()");
    if (!(await evaluate("document.querySelector('#download').disabled"))) throw new Error("Directory download was enabled without archive support.");
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    await until(() => evaluate("innerWidth === 390 && document.documentElement.scrollWidth <= innerWidth"));
    await request("Emulation.setDeviceMetricsOverride",{width:320,height:640,deviceScaleFactor:1,mobile:true});
    await until(() => evaluate("innerWidth === 320 && document.documentElement.scrollWidth <= innerWidth"));
    if (!(await evaluate("(()=>{const hit=document.querySelector('#source input[aria-label=\"nested 복사 선택\"]').closest('.select-file-hit');const rect=hit.getBoundingClientRect();return rect.width>=40 && rect.height>=40})()"))) throw new Error("Mobile selection target was too small.");
    if (!(await evaluate("document.querySelector('#source').getBoundingClientRect().width>0 && document.querySelector('#target').getBoundingClientRect().width===0 && document.querySelector('#mobile-source').getAttribute('aria-pressed')==='true'"))) throw new Error("Mobile source tab was not visible by default.");
    await evaluate("document.querySelector('#source input[aria-label=\"hello-demo-b.txt 복사 선택\"]').click();document.querySelector('#mobile-target').click()");
    if (!(await evaluate("source.selected.size===2 && document.querySelector('#mobile-source').textContent.includes('2') && !document.querySelector('#copy').disabled"))) throw new Error("Mobile destination tab did not preserve multiple selections.");
    await evaluate("document.querySelector('#copy').click()");
    await until(()=>evaluate("!document.querySelector('#copy-confirmation').hidden && document.querySelectorAll('#copy-preview li').length===2"));
    await evaluate("document.querySelector('#copy-cancel').click();document.querySelector('#mobile-source').click()");
    if (!(await evaluate("source.selected.size===2 && document.querySelector('#copy-confirmation').hidden"))) throw new Error("Cancelling mobile copy lost the selection.");
    await evaluate("window.expectedMobileSize=[...document.querySelectorAll('#source .row')].find(row=>row.title==='hello-demo-b.txt').querySelector('.file-size').textContent;[...document.querySelectorAll('#source .row')].find(row=>row.title==='hello-demo-b.txt').click();document.querySelector('#mobile-target').click()");
    if (!(await evaluate("document.querySelector('#source').getBoundingClientRect().width===0 && document.querySelector('#target').getBoundingClientRect().width>0 && document.querySelector('#mobile-target').getAttribute('aria-pressed')==='true' && document.querySelector('#mobile-source').textContent.includes('1') && !document.querySelector('#copy').disabled"))) throw new Error("Mobile destination tab did not preserve the selected file.");
    await evaluate("document.querySelector('#copy').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('hello-demo-b.txt') && row.textContent.includes('검증 완료'))"));
    await evaluate("document.querySelector('#target .reload-files').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#target .row')].some(row=>row.title==='hello-demo-b.txt' && row.querySelector('.file-size').textContent===window.expectedMobileSize)"));
    await evaluate("document.querySelector('#mobile-source').click()");
    if (!(await evaluate("source.selected.size===1 && document.querySelector('#source').getBoundingClientRect().width>0 && document.querySelector('#target').getBoundingClientRect().width===0"))) throw new Error("Returning to mobile source lost its selection.");
    await request("Emulation.setDeviceMetricsOverride",{width:1280,height:900,deviceScaleFactor:1,mobile:false});
    await until(()=>evaluate("document.querySelector('#source').getBoundingClientRect().width>0 && document.querySelector('#target').getBoundingClientRect().width>0 && document.querySelector('.mobile-panes').getBoundingClientRect().height===0"));
    await request("Emulation.setFocusEmulationEnabled", {enabled:true});
    await evaluate("document.activeElement?.blur();document.querySelector('#target .node').focus()");
    if (!(await evaluate("lastFocusedPane==='target' && target.root.contains(document.activeElement)"))) throw new Error("Desktop target focus was not captured: " + await evaluate("JSON.stringify({last:lastFocusedPane,tag:document.activeElement?.tagName,actualTarget:target.root.contains(document.activeElement),same:document.activeElement===target.node,rootId:target.root.id,inert:target.root.inert,disabled:target.node.disabled,width:target.node.getBoundingClientRect().width,inner:innerWidth,media:narrowView.matches})"));
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    try { await until(()=>evaluate("document.querySelector('#target').getBoundingClientRect().width>0 && document.querySelector('#source').getBoundingClientRect().width===0 && document.querySelector('#mobile-target').getAttribute('aria-pressed')==='true'")); }
    catch(error) { console.error(await evaluate("JSON.stringify({last:lastFocusedPane,active:document.activeElement?.tagName,src:document.querySelector('#source').getBoundingClientRect().width,dst:document.querySelector('#target').getBoundingClientRect().width,tab:document.querySelector('#mobile-target').getAttribute('aria-pressed'),inner:innerWidth,media:matchMedia('(max-width:720px)').matches})")); throw error; }
    await request("Emulation.setDeviceMetricsOverride",{width:1280,height:900,deviceScaleFactor:1,mobile:false});
    await until(()=>evaluate("document.querySelector('#source').getBoundingClientRect().width>0 && document.querySelector('#target').getBoundingClientRect().width>0"));
    console.log(JSON.stringify({browser:"Chrome headless",mouseDragBothDirections:true,simulatedDropOnFolderBothDirections:true,dragConflictPreserved:true,dragMultiSelectBothDirections:true,foreignAndStaleDragIgnored:true,mobileTabCopy:true,mobileReverseCopy:true,mobileBatchCancel:true,resizeKeepsFocusedPane:true,localFileDownloaded:true,remoteFileDownloaded:true,downloadFromEitherPane:true,fileMetadataVisible:true,folderDownloadDisabled:true,sortableFileColumns:true,autoPagedScrolling:true,mobileAutoPagedScrolling:true,bothPanesAutoPage:true,pageFailureNeedsRetry:true,scrollFocusAndSelectionPreserved:true,fileSizesVisibleOnBothSides:true,largerFolderSelectionTarget:true,manySharesRemainSelectable:true,historyAcrossFoldersSharesServersAndSearch:true,swapRestoresFoldersAndClearsSelection:true,configuredShareOpensDirectly:true,missingShareShowsError:true,deniedShareShowsError:true,staleShareOpenIgnored:true,mobileWidths:[320,390],mobileOverflow:false}));
  } else if (options.treeMode) {
    await until(() => evaluate("document.querySelector('#source input[aria-label=\"gui-tree 복사 선택\"]')"));
    await evaluate("document.querySelector('#source input[aria-label=\"gui-tree 복사 선택\"]').click()");
    if (!(await evaluate("!document.querySelector('#copy').disabled && document.querySelector('#copy').textContent.includes('복사')"))) throw new Error("Folder selection did not enable copy.");
    await evaluate("document.querySelector('#copy').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#jobs li')).some(row => row.textContent.includes('gui-tree') && row.textContent.includes('파일별 SHA-256 검증 완료'))"));
    await evaluate("document.querySelector('#refresh').click()");
    await until(() => evaluate("Array.from(document.querySelectorAll('#target .row')).some(button => button.title === 'gui-tree')"));
    if (options.screenshot) {
      const layout = await request("Page.getLayoutMetrics");
      const captured = await request("Page.captureScreenshot",{format:"png",captureBeyondViewport:true,
        clip:{x:0,y:0,width:layout.cssContentSize.width,height:Math.min(layout.cssContentSize.height,1600),scale:1}});
      await writeFile(options.screenshot,Buffer.from(captured.data,"base64"));
    }
    console.log(JSON.stringify({browser:"Chrome headless",folderSelection:true,folderCopy:true,perFileSHA256Complete:true}));
  } else if (options.discoveryMode) {
    if (options.folderPages) {
      const openLarge = async node => {
        await evaluate("document.querySelector('#source .node').value="+JSON.stringify(node)+";document.querySelector('#source .node').dispatchEvent(new Event('change'))");
        await until(()=>evaluate("source.entries!==null && [...document.querySelectorAll('#source .row')].some(button=>button.title==='많은 파일')"));
        await evaluate("[...document.querySelectorAll('#source .row')].find(button=>button.title==='많은 파일').click()");
        await until(()=>evaluate("source.entries?.length===500 && !document.querySelector('#source .more-files').hidden"));
        await evaluate("document.querySelector('#source .row').click()");
        for (const count of [1000,1500,2000,2107]) {
          await evaluate("document.querySelector('#source .more-files').click()");
          await until(()=>evaluate("source.entries?.length==="+count+" && !source.pageLoading"));
          if (!(await evaluate("source.selected.size===1 && document.querySelectorAll('#source .select-file:checked').length===1"))) throw new Error('More listing lost the selected file.');
        }
        if (!(await evaluate("new Set(source.entries.map(entry=>entry.name)).size===2107 && document.querySelector('#source .more-files').hidden && source.truncated===false"))) throw new Error('Large folder lost or duplicated files.');
      };
      await openLarge('demo-a'); await openLarge('demo-b');
      await evaluate("[...document.querySelectorAll('#source .row')].find(button=>button.title==='항목-02106.txt').click();document.querySelector('#copy').click()");
      await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('항목-02106.txt') && row.textContent.includes('검증 완료'))"));
      await evaluate("[...document.querySelectorAll('#target .row')].find(button=>button.title==='목록 변경 시험').click()");
      await until(()=>evaluate("target.entries?.length===500 && target.cursor.length>0"));
      await request('Runtime.evaluate',{expression:"api('/api/folders',{node:target.node.value,share:target.share.value,path:target.path,name:'새로 추가한 폴더'},undefined,{'X-NTM-Target-Identity':target.identity})",awaitPromise:true,returnByValue:true});
      await evaluate("document.querySelector('#target .more-files').click()");
      await until(()=>evaluate("target.entries===null && target.identity==='' && document.querySelector('#target .page-message').textContent.includes('폴더 내용이 바뀌었거나') && document.querySelector('#copy').disabled"));
      await evaluate("document.querySelector('#target .reload-files').click()");
      await until(()=>evaluate("target.entries?.length===500 && target.identity.length===64"));
      await evaluate("document.querySelector('#target .share-shortcuts button[data-share=received]').click();document.querySelector('#source .node').value='demo-a';document.querySelector('#source .node').dispatchEvent(new Event('change'))");
      await until(()=>evaluate("source.entries!==null && target.entries!==null && document.querySelector('#target .path').textContent==='/'"));
      console.log(JSON.stringify({pagedBrowse:true,entriesPerFolder:2107,localAndMTLSPeer:true,noDuplicatesOrMissing:true,selectionPreservedAcrossPages:true,lastPageFileCopied:true,changedFolderRejectedAndCopyDisabled:true,refreshRecovered:true}));
    }
    if (!(await evaluate("shareLabel({id:'fixtures',name:'fixtures'})==='연습용 파일' && shareLabel({id:'received',name:'received'})==='받은 파일' && nodeLabel('nas-a-mvp')==='nas-a'"))) throw new Error("Technical default location names were exposed.");
    if (!(await evaluate("document.querySelector('#workspace h1').textContent==='NAS 파일 탐색기' && !document.querySelector('#pc-upload').open && !document.querySelector('.copy-options').open && !document.querySelector('#source .file-options').open && document.querySelector('#target').contains(document.querySelector('#copy'))"))) throw new Error("Explorer-first default layout was missing.");
    await until(()=>evaluate("document.querySelectorAll('#source .share-shortcuts button').length===2 && [...document.querySelectorAll('#source .row')].some(button=>button.title==='예제 폴더')"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(button=>button.title==='예제 폴더').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#source .row')].some(button=>button.title==='하위 폴더')"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(button=>button.title==='하위 폴더').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#source .row')].some(button=>button.title==='안내.txt')"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(button=>button.title==='안내.txt').click()");
    if (!(await evaluate("!document.querySelector('#copy').disabled && document.querySelector('#copy-route').textContent.includes('선택한 1개') && document.querySelector('#source .folder-trail').textContent.includes('하위 폴더')"))) throw new Error("Click-only folder and file selection failed.");
    await evaluate("document.querySelector('#target .share-shortcuts button[data-share=fixtures]').click()");
    await until(()=>evaluate("target.entries!==null && document.querySelector('#copy').disabled && document.querySelector('#copy-route').textContent.includes('보기만')"));
    await evaluate("document.querySelector('#target .share-shortcuts button[data-share=received]').click()");
    await until(()=>evaluate("target.entries!==null && !document.querySelector('#copy').disabled"));
    if (options.screenshot) {
      const shot=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});
      await writeFile(options.screenshot+'.explorer.png',Buffer.from(shot.data,'base64'));
      await request('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
      if (!(await evaluate("document.documentElement.scrollWidth<=window.innerWidth"))) throw new Error('Explorer overflows mobile width.');
      const mobile=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});
      await writeFile(options.screenshot+'.mobile.png',Buffer.from(mobile.data,'base64'));
      await request('Emulation.clearDeviceMetricsOverride');
    }
    await evaluate("[...document.querySelectorAll('#source .folder-trail button')].find(button=>button.textContent==='예제 폴더').click()");
    await until(()=>evaluate("document.querySelector('#source .path').textContent==='/예제 폴더' && source.entries!==null"));
    await evaluate("document.querySelector('#source .share-shortcuts button[data-share=fixtures]').click()");
    await until(()=>evaluate("document.querySelector('#source .path').textContent==='/' && source.entries!==null"));
    console.log(JSON.stringify({explorerFirst:true,clickOnlyFolderNavigation:true,clickableAncestors:true,shareFolderButtons:true,readonlyDestinationBlocked:true,namesNotRequired:true,technicalOptionsCollapsed:true}));
    await evaluate("document.querySelector('#discovery').click()");
    await until(() => evaluate("!document.querySelector('#discovery-form button').disabled"));
    await evaluate("document.querySelector('#dsm-account').value = " + JSON.stringify(options.dsmCredentials.account) +
      ";document.querySelector('#dsm-password').value = " + JSON.stringify(options.dsmCredentials.password) +
      ";document.querySelector('#discovery-form').requestSubmit()");
    await until(() => evaluate("document.querySelectorAll('#discovery-results li').length === " + Number(options.discoveryExpected) + " && document.querySelector('#discovery-message').textContent.includes('DSM 로그아웃 완료')"));
    if (!(await evaluate("document.querySelector('#dsm-password').value === '' && document.querySelector('#dsm-otp').value === '' && document.querySelector('#source .share').options.length === 2"))) throw new Error("Discovery retained credentials or expanded file access.");
    if (!(await evaluate("document.querySelector('#discovery-results [data-state=candidate]')?.textContent.includes('new-photos') && document.querySelector('#discovery-results [data-state=unmapped]')"))) throw new Error("Candidate and mount mapping results were missing.");
    if (options.scopedDiscovery) {
      if (!(await evaluate("document.querySelectorAll('#discovery-volumes li').length === " + (options.batchDiscovery ? 4 : 3) + " && [...document.querySelectorAll('#discovery-volumes li')].every(row=>row.textContent.includes('지정 공유'))"))) throw new Error("Scoped share mapping was not shown.");
      await evaluate("[...document.querySelectorAll('#discovery-results li[data-state=configured]')].find(row=>row.querySelector('strong').textContent==='received').querySelector('button').click()");
      await until(()=>evaluate("document.querySelector('#discovery-panel').hidden && document.querySelector('#source .share').value==='received' && source.entries!==null && source.identity.length===64"));
      await evaluate("document.querySelector('#discovery').click()");
      await until(()=>evaluate("!document.querySelector('#discovery-panel').hidden && document.querySelector('#discovery-results [data-state=candidate] .approve-share')"));
    }
      if (!(await evaluate("document.querySelector('#discovery-results [data-state=candidate] .approve-share').disabled"))) throw new Error("Share confirmation gate missing.");
      if (options.batchDiscovery) {
        await evaluate("document.querySelector('#discovery-select-all').click();document.querySelector('#discovery-connect-selected').click()");
        await until(()=>evaluate("!shareApprovalBusy && [...document.querySelectorAll('#discovery-results [data-state=configured] strong')].filter(x=>['new-photos','new-videos'].includes(x.textContent)).length===2"));
        await evaluate("[...document.querySelectorAll('#discovery-results [data-state=configured]')].find(row=>row.querySelector('strong').textContent==='new-photos').querySelector('button').click()");
      } else {
        await evaluate("document.querySelector('#discovery-results [data-state=candidate] input[type=checkbox]').click();document.querySelector('#discovery-results [data-state=candidate] .approve-share').click()");
      }
      await until(() => evaluate("document.querySelector('#discovery-panel').hidden && source.entries!==null && document.querySelector('#source .share').options.length === " + (options.batchDiscovery ? 4 : 3)));
      await until(() => evaluate("Array.from(document.querySelectorAll('#source .files button')).some(button => button.title === 'approved-source.bin')"));
      await evaluate("Array.from(document.querySelectorAll('#source .files button')).find(button => button.title === 'approved-source.bin').click();document.querySelector('#copy').click()");
      await until(() => evaluate("Array.from(document.querySelectorAll('#jobs li')).some(row => row.textContent.includes('approved-source.bin') && row.textContent.includes('검증 완료') && /SHA-256 [a-f0-9]{64}/.test(row.textContent))"));
      if (!(await evaluate("(()=>{const row=[...document.querySelectorAll('#jobs li')].find(row=>row.textContent.includes('approved-source.bin'));const proof=row.querySelector('.job-proof');if(proof.open)return false;proof.open=true;renderJobs();return [...document.querySelectorAll('#jobs li')].find(row=>row.textContent.includes('approved-source.bin')).querySelector('.job-proof').open;})()"))) throw new Error("Verification details were not optional or closed during refresh.");
    if (options.screenshot) {
      const layout = await request("Page.getLayoutMetrics");
      const captured = await request("Page.captureScreenshot", {format:"png",captureBeyondViewport:true,
        clip:{x:0,y:0,width:layout.cssContentSize.width,height:Math.min(layout.cssContentSize.height,2200),scale:1}});
      await writeFile(options.screenshot, Buffer.from(captured.data,"base64"));
    }
      await evaluate("document.querySelector('#discovery').click()");
      await until(()=>evaluate("!document.querySelector('#discovery-panel').hidden && document.querySelector('#approved-shares .remove-share')"));
      await evaluate("document.querySelector('#approved-shares .remove-share').click();document.querySelector('#approved-shares .remove-share').click()");
      if (options.batchDiscovery) {
        await until(()=>evaluate("document.querySelectorAll('#approved-shares .remove-share').length===1"));
        await evaluate("document.querySelector('#approved-shares .remove-share').click();document.querySelector('#approved-shares .remove-share').click()");
      }
      await until(() => evaluate("document.querySelectorAll('#approved-shares li').length === 0 && document.querySelector('#source .share').options.length === 2"));
      console.log(JSON.stringify({browser:"Chrome headless",discoveryFromUI:true,credentialsCleared:true,explicitApprovalRequired:true,approvedSourceCopied:true,removalFromUI:true,mountMappingVisible:true}));
  } else if (options.threeNodeMode) {
    if (!(await evaluate("['demo-a','demo-b','demo-c'].every(id=>[...document.querySelector('#source .node').options].some(option=>option.value===id))"))) throw new Error("Three servers were not available in the browser.");
    await evaluate("document.querySelector('#connections').click()");
    await until(()=>evaluate("['demo-b','demo-c'].every(id=>document.querySelector('#connection-list li[data-node='+id+']')?.dataset.state==='connected')"));
    if (!(await evaluate("[...document.querySelectorAll('#connection-list li[data-node]')].every(row=>!row.querySelector('.peer-details').open)"))) throw new Error("Server details were not compact.");
    await request("Emulation.setDeviceMetricsOverride",{width:320,height:640,deviceScaleFactor:1,mobile:true});
    await until(()=>evaluate("innerWidth===320 && document.documentElement.scrollWidth<=innerWidth"));
    await evaluate("document.querySelector('#connections').click();document.querySelector('#mobile-source').click();source.node.value='demo-b';source.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.entries!==null && source.node.value==='demo-b' && source.share.value==='fixtures'"));
    await evaluate("document.querySelector('#mobile-target').click();target.node.value='demo-c';target.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("target.entries!==null && target.node.value==='demo-c' && target.share.value==='received'"));
    await evaluate("document.querySelector('#mobile-source').click();[...document.querySelectorAll('#source .row')].find(row=>row.title==='hello-demo-b.txt').click();document.querySelector('#mobile-target').click();document.querySelector('#copy').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('hello-demo-b.txt') && row.textContent.includes('검증 완료'))"));
    await evaluate("document.querySelector('#mobile-source').click();source.node.value='demo-c';source.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("source.entries!==null && source.node.value==='demo-c' && source.share.value==='fixtures'"));
    await evaluate("document.querySelector('#mobile-target').click();target.node.value='demo-b';target.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("target.entries!==null && target.node.value==='demo-b' && target.share.value==='received'"));
    await evaluate("document.querySelector('#mobile-source').click();[...document.querySelectorAll('#source .row')].find(row=>row.title==='third-node.txt').click();document.querySelector('#mobile-target').click();document.querySelector('#copy').click()");
    await until(()=>evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('third-node.txt') && row.textContent.includes('검증 완료'))"));
    console.log(JSON.stringify({browser:"Chrome headless",threeRealLocalNodes:true,compactPeerList:true,thirdNodeTransfersBothDirections:true,mobileWidth:320}));
  } else if (options.pairIdentity) {
    await evaluate("document.querySelector('#connections').click()");
    await until(() => evaluate("document.querySelector('#local-identity').value.includes('demo-a')"));
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async value=>{window.copiedIdentity=value}}});document.querySelector('#copy-identity').click()");
    await until(() => evaluate("window.copiedIdentity === document.querySelector('#local-identity').value && document.querySelector('#notice').textContent.includes('복사했습니다')"));
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async()=>{throw new Error('denied')}}});document.querySelector('#copy-identity').click()");
    await until(() => evaluate("document.activeElement === document.querySelector('#local-identity') && document.querySelector('#local-identity').selectionEnd === document.querySelector('#local-identity').value.length"));
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{readText:async()=>{throw new Error('denied')}}});document.querySelector('#paste-peer').click()");
    await until(() => evaluate("document.activeElement === document.querySelector('#peer-identity') && document.querySelector('#pair-preview').textContent.includes('직접')"));
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{readText:async()=> 'x'.repeat(16385)}});document.querySelector('#paste-peer').click()");
    await until(() => evaluate("document.querySelector('#pair-preview').textContent.includes('너무 깁니다') && document.querySelector('#register-peer').disabled"));
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{readText:()=>new Promise(resolve=>window.resolvePeerClipboard=resolve)}});document.querySelector('#paste-peer').click()");
    await until(() => evaluate("typeof window.resolvePeerClipboard === 'function'"));
    await evaluate("document.querySelector('#peer-identity').value='직접 입력';document.querySelector('#peer-identity').dispatchEvent(new Event('input',{bubbles:true}));window.resolvePeerClipboard('이전 내용')");
    await setTimeout(100);
    if (!(await evaluate("document.querySelector('#peer-identity').value === '직접 입력' && document.querySelector('#register-peer').disabled"))) throw new Error("A stale clipboard response replaced newer input.");
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{readText:async()=>" + JSON.stringify(JSON.stringify(options.pairIdentity)) + "}});document.querySelector('#paste-peer').click()");
    await until(() => evaluate("document.querySelector('#peer-identity').value.includes('demo-b') && !document.querySelector('#confirm-peer').disabled && document.querySelector('#register-peer').disabled"));
    await evaluate("document.querySelector('#confirm-peer').click();document.querySelector('#connections').click();document.querySelector('#connections').click()");
    if (!(await evaluate("document.querySelector('#peer-identity').value==='' && !document.querySelector('#confirm-peer').checked && document.querySelector('#confirm-peer').disabled && document.querySelector('#register-peer').disabled"))) throw new Error("Closing connection settings kept a previous confirmation.");
    await evaluate("document.querySelector('#paste-peer').click()");
    await until(() => evaluate("document.querySelector('#peer-identity').value.includes('demo-b') && !document.querySelector('#confirm-peer').disabled && document.querySelector('#register-peer').disabled"));
    await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='hello-demo-a.txt').click();[...document.querySelectorAll('#target .row')].find(row=>row.title==='archive').click()");
    await until(()=>evaluate("source.selected.size===1 && target.path==='archive' && target.entries!==null"));
    const registerFromUI = async (preloaded = false) => {
    if (!preloaded) await evaluate("document.querySelector('#peer-identity').value = " + JSON.stringify(JSON.stringify(options.pairIdentity)) +
      ";document.querySelector('#peer-identity').dispatchEvent(new Event('input', {bubbles:true}))");
    if (!(await evaluate("document.querySelector('#register-peer').disabled && !document.querySelector('#confirm-peer').disabled"))) throw new Error("Fingerprint confirmation gate was missing.");
    if (preloaded) await evaluate(`window.originalPairFetch=window.fetch;window.releasePair=null;
      window.fetch=(url,options)=>url==='/api/peers' ? new Promise(resolve=>{window.releasePair=()=>resolve(window.originalPairFetch(url,options))}) : window.originalPairFetch(url,options)`);
    await evaluate("document.querySelector('#confirm-peer').click();document.querySelector('#register-peer').click()");
    if (preloaded) {
      await until(()=>evaluate("window.releasePair!==null && pairingPending"));
      if (!(await evaluate("document.querySelector('#peer-identity').disabled && document.querySelector('#confirm-peer').disabled && document.querySelector('#register-peer').disabled"))) throw new Error("A pending connection allowed its confirmation to be edited.");
      await evaluate("window.fetch=window.originalPairFetch;window.releasePair()");
    }
    await until(() => evaluate("Array.from(document.querySelector('#source .node').options).some(option => option.value === 'demo-b') && document.querySelector('#connection-list li[data-node=demo-b]')?.dataset.state === 'connected'"));
    };
    await registerFromUI(true);
    if (!(await evaluate("source.node.value==='demo-a' && source.selected.has('hello-demo-a.txt') && target.node.value==='demo-a' && target.path==='archive' && target.entries!==null"))) throw new Error("Adding a server reset an existing pane or selection.");
    if (!(await evaluate("(()=>{const row=document.querySelector('#connection-list li[data-node=demo-b]');return row.querySelector('.connection-state').textContent==='연결됨' && !row.querySelector('.peer-details').open})()"))) throw new Error("Peer list was not compact.");
    await evaluate("window.originalPeerFetch=window.fetch;window.fetch=async (...args)=>{const url=new URL(args[0],location.href);if(url.pathname==='/api/settings'){const response=await window.originalPeerFetch(...args), settings=await response.json();for(const id of ['demo-c','demo-d'])settings.peers.push({id,origin:'https://127.0.0.1:1',fingerprint:'a'.repeat(64),removable:false});return new Response(JSON.stringify(settings),{status:200,headers:{'Content-Type':'application/json'}})}if(url.pathname==='/api/peers/status' && ['demo-c','demo-d'].includes(url.searchParams.get('node')))return new Response(JSON.stringify({state:'unavailable'}),{status:200,headers:{'Content-Type':'application/json'}});return window.originalPeerFetch(...args)};loadConnectionSettings()");
    await until(()=>evaluate("document.querySelectorAll('#connection-list li[data-node]').length===3 && document.querySelector('#connection-list li[data-node=demo-d]')?.dataset.state==='unavailable'"));
    if (!(await evaluate("[...document.querySelectorAll('#connection-list li[data-node]')].every(row=>!row.querySelector('.peer-details').open)"))) throw new Error("Multiple server details were not compact.");
    if (options.pairScreenshot) {
      await evaluate("document.querySelector('#connection-settings').scrollIntoView({block:'start'})");
      const shot=await request('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});
      await writeFile(options.pairScreenshot,Buffer.from(shot.data,'base64'));
    }
    await evaluate("window.fetch=window.originalPeerFetch;loadConnectionSettings()");
    await until(()=>evaluate("document.querySelectorAll('#connection-list li[data-node]').length===1 && document.querySelector('#connection-list li[data-node=demo-b]')?.dataset.state==='connected'"));
    await evaluate("document.querySelector('#connection-list .peer-details').open=true");
    if (!(await evaluate("document.querySelector('#connection-list .peer-fingerprint').textContent.includes(" + JSON.stringify(options.pairIdentity.fingerprint) + ") && document.querySelector('#connection-list .peer-details').open"))) throw new Error("Peer verification details were unavailable.");
    await evaluate("document.querySelector('#connection-list .remove-peer').click()");
    if (!(await evaluate("document.querySelector('#connection-list .remove-peer').textContent === '해제 확인'"))) throw new Error("Peer removal confirmation was missing.");
    await evaluate("document.querySelector('#connection-list .peer-details').open=false");
    await until(()=>evaluate("document.querySelector('#connection-list .remove-peer').textContent==='등록 해제'"));
    await evaluate("document.querySelector('#connection-list .peer-details').open=true;document.querySelector('#connection-list .remove-peer').click();document.querySelector('#connection-list .peer-details summary').click();document.querySelector('#connection-list .peer-details summary').click()");
    if (!(await evaluate("document.querySelector('#connection-list .remove-peer').textContent==='등록 해제'"))) throw new Error("Rapid collapse kept removal confirmation armed.");
    await evaluate("target.node.value='demo-b';target.node.dispatchEvent(new Event('change'))");
    await until(()=>evaluate("target.node.value==='demo-b' && target.entries!==null"));
    await evaluate("document.querySelector('#connection-list .remove-peer').click();document.querySelector('#connection-list .remove-peer').click()");
    await until(() => evaluate("!Array.from(document.querySelector('#source .node').options).some(option => option.value === 'demo-b') && !document.querySelector('#connection-list li[data-node=demo-b]') && target.node.value==='demo-a' && target.entries!==null"));
    if (!(await evaluate("source.selected.has('hello-demo-a.txt') && source.node.value==='demo-a'"))) throw new Error("Removing another server reset the unaffected pane.");
    await registerFromUI();
    await request("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});
    await until(()=>evaluate("innerWidth===390 && document.documentElement.scrollWidth<=innerWidth"));
    await request("Emulation.setDeviceMetricsOverride",{width:320,height:640,deviceScaleFactor:1,mobile:true});
    await evaluate("document.querySelector('#connection-list .peer-details').open=true");
    await until(()=>evaluate("innerWidth===320 && document.documentElement.scrollWidth<=innerWidth && document.querySelector('#connection-list .peer-details').open"));
    await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:{readText:()=>new Promise(resolve=>window.resolveLogoutClipboard=resolve)}});document.querySelector('#paste-peer').click()");
    await until(()=>evaluate("typeof window.resolveLogoutClipboard === 'function'"));
    await evaluate("document.querySelector('#logout').click()");
    await until(()=>evaluate("document.querySelector('#workspace').hidden && document.querySelector('#peer-identity').value === '' && document.querySelector('#register-peer').disabled"));
    await evaluate("window.resolveLogoutClipboard('오래된 연결 정보')");
    await setTimeout(100);
    if (!(await evaluate("document.querySelector('#peer-identity').value === '' && document.querySelector('#register-peer').disabled"))) throw new Error("Clipboard response repopulated the logged-out form.");
    console.log(JSON.stringify({browser:"Chrome headless",registrationFromUI:true, compactMultipleServers:true, removalConfirmationResets:true, clipboardPasteAndFallback:true, staleClipboardIgnored:true, oversizeClipboardRejected:true, mobileWidths:[320,390], clearOnLogout:true, fingerprintConfirmationRequired:true,removalAndReregistrationFromUI:true,authenticatedPeerConnected:true}));
  } else {
  await until(() => evaluate("Array.from(document.querySelectorAll('#target .files button')).some(button => button.title === 'archive')"));
  await evaluate("Array.from(document.querySelectorAll('#target .files button')).find(button => button.title === 'archive').click()");
  await until(() => evaluate("document.querySelector('#target .path').textContent === '/archive' && target.entries !== null"));
  await evaluate("document.querySelector('#target .history-back').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowLeft',altKey:true,bubbles:true,cancelable:true}))");
  await until(() => evaluate("target.entries !== null && target.path === '.' && target.node.value === 'demo-b'"));
  await evaluate("document.querySelector('#target .history-forward').click()");
  await until(() => evaluate("target.entries !== null && target.path === 'archive' && target.node.value === 'demo-b'"));
  await evaluate("document.querySelector('#target .node').value='demo-a';document.querySelector('#target .node').dispatchEvent(new Event('change'))");
  await until(() => evaluate("target.entries !== null && target.path === '.' && target.node.value === 'demo-a'"));
  await evaluate("document.querySelector('#target .history-back').click()");
  await until(() => evaluate("target.entries !== null && target.path === 'archive' && target.node.value === 'demo-b' && target.share.value === 'received'"));
  await evaluate("document.querySelector('#target .history-forward').click()");
  await until(() => evaluate("target.entries !== null && target.path === '.' && target.node.value === 'demo-a'"));
  await evaluate("document.querySelector('#target .history-back').click()");
  await until(() => evaluate("target.entries !== null && target.path === 'archive' && target.node.value === 'demo-b'"));
  if (!(await evaluate("source.node.value === 'demo-a' && source.path === '.'"))) throw new Error("History changed the other pane.");
  await evaluate("document.querySelector('#new-folder').click(); document.querySelector('#folder-name').value = 'unsubmitted'");
  if (!(await evaluate("document.querySelector('#swap-panes').disabled"))) throw new Error("Swap remained enabled during folder creation.");
  await evaluate("document.querySelector('#target .up').click()");
  await until(() => evaluate("document.querySelector('#target .path').textContent === '/' && document.querySelector('#folder-form').hidden && Array.from(document.querySelectorAll('#target .files button')).some(button => button.title === 'archive')"));
  if (!(await evaluate("document.querySelector('#target .history-forward').disabled"))) throw new Error("A new path did not clear forward history.");
  await evaluate("Array.from(document.querySelectorAll('#target .files button')).find(button => button.title === 'archive').click()");
  await until(() => evaluate("document.querySelector('#target .path').textContent === '/archive' && target.entries !== null"));
  await evaluate("document.querySelector('#new-folder').click(); document.querySelector('#folder-name').value = 'gui-created'; document.querySelector('#folder-form').requestSubmit()");
  await until(() => evaluate("document.querySelector('#folder-form').hidden && Array.from(document.querySelectorAll('#target .files button')).some(button => button.title === 'gui-created')"));
  await evaluate("Array.from(document.querySelectorAll('#target .files button')).find(button => button.title === 'gui-created').click()");
  // The loading placeholder also has class=empty. Wait for the verified server
  // identity and completed listing, not just that temporary DOM placeholder.
  await until(() => evaluate("document.querySelector('#target .path').textContent === '/archive/gui-created' && document.querySelector('#target .files .empty') && target.entries !== null && target.identity.length === 64 && !folderPending"));
  await evaluate("Array.from(document.querySelectorAll('#source .files button')).find(button => button.title === 'hello-demo-a.txt').click()");
  if (!(await evaluate("!document.querySelector('#copy').disabled"))) throw new Error("Copy action did not become available.");
  await evaluate("document.querySelector('#copy').click()");
  await until(() => evaluate(
    "Array.from(document.querySelectorAll('#jobs li')).some(row => row.textContent.includes('hello-demo-a.txt') && " +
    "row.textContent.includes('검증 완료') && row.textContent.includes('원본 수정 시각 보존') && /SHA-256 [a-f0-9]{64}/.test(row.textContent))"
  ));
  await evaluate("document.querySelector('#refresh').click()");
  await until(() => evaluate("Array.from(document.querySelectorAll('#target .files button')).some(button => button.title === 'hello-demo-a.txt')"));
  if (options.screenshot) {
    const captured = await request("Page.captureScreenshot", { format: "png", captureBeyondViewport: false });
    await writeFile(options.screenshot, Buffer.from(captured.data, "base64"));
  }
  await evaluate("source.share.value='received';source.share.dispatchEvent(new Event('change'));target.share.value='fixtures';target.share.dispatchEvent(new Event('change'))");
  await until(() => evaluate("source.entries!==null && source.node.value==='demo-a' && source.share.value==='received' && target.entries!==null && target.node.value==='demo-b' && target.share.value==='fixtures' && !document.querySelector('#swap-panes').disabled"));
  await until(() => evaluate("source.destinationState==='ready' && !document.querySelector('#new-folder-source').disabled"));
  if (!(await evaluate("document.querySelector('#new-folder').disabled"))) throw new Error("Read-only pane allowed folder creation.");
  await evaluate("document.querySelector('#new-folder-source').click(); document.querySelector('#folder-name').value='discarded'; document.querySelector('#folder-name').dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))");
  if (!(await evaluate("document.querySelector('#folder-form').hidden && document.activeElement.id==='new-folder-source' && document.querySelector('#folder-name').value===''"))) throw new Error("Escape did not cancel the folder form and restore focus.");
  await evaluate(`window.folderFetch=window.fetch; window.releaseFolder=null;
    window.fetch=(url,options)=>url==='/api/folders' ? new Promise(resolve=>{window.releaseFolder=()=>resolve(window.folderFetch(url,options))}) : window.folderFetch(url,options);
    document.querySelector('#new-folder-source').click(); document.querySelector('#folder-name').value='left-gui-created'; document.querySelector('#folder-form').requestSubmit()`);
  await until(() => evaluate("window.releaseFolder !== null && folderPending"));
  if (!(await evaluate("document.querySelector('#folder-cancel').disabled && document.querySelector('#folder-name').disabled && !document.querySelector('#folder-form').hidden"))) throw new Error("A pending folder request looked cancellable.");
  await evaluate("window.fetch=window.folderFetch; window.releaseFolder()");
  await until(() => evaluate("document.querySelector('#folder-form').hidden && Array.from(document.querySelectorAll('#source .files button')).some(button=>button.title==='left-gui-created') && !folderPending"));
  if (!(await evaluate("target.share.value==='fixtures' && target.node.value==='demo-b'"))) throw new Error("Creating a left folder changed the right pane.");
  await evaluate("document.querySelector('#swap-panes').click()");
  await until(() => evaluate("source.entries!==null && source.node.value==='demo-b' && source.share.value==='fixtures' && target.entries!==null && target.node.value==='demo-a' && target.share.value==='received'"));
  await evaluate("[...document.querySelectorAll('#source .row')].find(row=>row.title==='hello-demo-b.txt').click()");
  if (!(await evaluate("!document.querySelector('#copy').disabled"))) throw new Error("Reverse copy was not ready after swapping.");
  await evaluate("document.querySelector('#copy').click()");
  await until(() => evaluate("[...document.querySelectorAll('#jobs li')].some(row=>row.textContent.includes('hello-demo-b.txt') && row.textContent.includes('검증 완료'))"));
  await evaluate("document.querySelector('#refresh').click()");
  await until(() => evaluate("[...document.querySelectorAll('#target .row')].some(row=>row.title==='hello-demo-b.txt')"));
  await evaluate("window.prompt=()=> 'renamed-file.txt'; window.confirm=()=> true; [...document.querySelectorAll('#target .row')].find(row=>row.title==='hello-demo-b.txt').click(); document.querySelector('#rename-target').click()");
  await until(() => evaluate("[...document.querySelectorAll('#target .row')].some(row=>row.title==='renamed-file.txt')"));
  await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='renamed-file.txt').click(); document.querySelector('#remove-target').click()");
  await until(() => evaluate("![...document.querySelectorAll('#target .row')].some(row=>row.title==='renamed-file.txt')"));
  await evaluate("document.querySelector('#trash').click()");
  await until(() => evaluate("[...document.querySelectorAll('#trash-list li')].some(row=>row.textContent.includes('renamed-file.txt'))"));
  await evaluate("document.querySelector('#trash-list li button').click()");
  await until(() => evaluate("![...document.querySelectorAll('#trash-list li')].some(row=>row.textContent.includes('renamed-file.txt')) && [...document.querySelectorAll('#target .row')].some(row=>row.title==='renamed-file.txt')"));
  await evaluate("[...document.querySelectorAll('#target .row')].find(row=>row.title==='renamed-file.txt').click(); document.querySelector('#remove-target').click()");
  await until(() => evaluate("![...document.querySelectorAll('#target .row')].some(row=>row.title==='renamed-file.txt')"));
  await evaluate("document.querySelector('#trash').click(); window.confirm=()=> true");
  await until(() => evaluate("[...document.querySelectorAll('#trash-list li')].some(row=>row.textContent.includes('renamed-file.txt'))"));
  await evaluate("[...document.querySelectorAll('#trash-list li')].find(row=>row.textContent.includes('renamed-file.txt')).querySelector('button:last-child').click()");
  await until(() => evaluate("![...document.querySelectorAll('#trash-list li')].some(row=>row.textContent.includes('renamed-file.txt'))"));
  console.log(JSON.stringify({ browser: "Chrome headless", login: true, twoPanes: true,
    folderCreationFromUI: true, targetChangeClosesForm: true, copyFromUI: true, destinationSubfolder: "archive/gui-created", remoteFileAppeared: true, completedSHA256Visible: true, modificationTimePreservationVisible: true, reverseCopyAfterSwap: true, renameDeleteRestoreFromUI: true, permanentTrashDeleteFromUI: true }));
  }
} finally {
  if (closeBrowser) await Promise.race([closeBrowser().catch(() => {}), setTimeout(1500)]);
  ws?.close();
  await Promise.race([chromeExited, setTimeout(1500)]);
  if (chrome.exitCode === null) chrome.kill();
  await Promise.race([chromeExited, setTimeout(3000)]);
}

async function until(fn, timeout = 18_000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    const result = await fn();
    if (result) return result;
    await setTimeout(75);
  }
  throw new Error("Browser state did not reach the expected condition.");
}
