import { OfflineSyncSession } from '../dist/offline/syncSession.js';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { createHash, generateKeyPairSync, sign } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { IDBFactory } from 'fake-indexeddb';
import { OfflineDownloadManager, OfflineAccountSession, IndexedDBOfflineStorage, createOfflineDownloadTransport, createClient } from '../dist/index.js';

// Independent HTTP/crypto implementations supply real ranges and signed grants;
// neither implements the SDK's persistence, resume, admission or cleanup rules.
const bytes = Buffer.alloc(4*1024*1024+17);
for (let i=0;i<bytes.length;i++) bytes[i] = i%251;
const digest = value => createHash('sha256').update(value).digest('hex');
const { privateKey, publicKey } = generateKeyPairSync('ec', {namedCurve:'prime256v1'});
const der = publicKey.export({type:'spki',format:'der'});
const context = {version:'v1',serverId:digest(der),subject:'a'.repeat(64),environment:'production',publicKey:der.toString('base64url'),maximumLifetimeSeconds:3600};
const media = {libraryId:'11111111-1111-4111-8111-111111111111',sceneId:'22222222-2222-4222-8222-222222222222',editionId:'33333333-3333-4333-8333-333333333333',presentationId:'44444444-4444-4444-8444-444444444444',renditionId:'55555555-5555-4555-8555-555555555555',sha256:digest(bytes),sizeBytes:bytes.length};
function token(exp=4600) {
 const header = Buffer.from(JSON.stringify({alg:'ES256',typ:'velvet-offline+jwt',kid:context.serverId})).toString('base64url');
 const payload = Buffer.from(JSON.stringify({...media,version:'v1',iss:context.serverId,sub:context.subject,environment:'production',iat:1000,exp,policyRevision:template.revision,permissions:{immersive:true,passthrough:false,mixedReality:false}})).toString('base64url');
 const input = `${header}.${payload}`;
 return `${input}.${sign('sha256',Buffer.from(input),{key:privateKey,dsaEncoding:'ieee-p1363'}).toString('base64url')}`;
}
const template = JSON.parse(await readFile(new URL('../../../api/fixtures/offline-cache-policy.json',import.meta.url),'utf8'));
const selectedScene = JSON.parse(await readFile(new URL('../../../api/fixtures/canonical-scene.json',import.meta.url),'utf8'));
selectedScene.id=media.sceneId;selectedScene.library.id=media.libraryId;
selectedScene.editions[0].id=media.editionId;selectedScene.editions[0].presentations[0].id=media.presentationId;
selectedScene.editions[0].presentations[0].renditions[0].id=media.renditionId;
selectedScene.editions[0].presentations[0].renditions[0].blob.sha256=media.sha256;
selectedScene.editions[0].presentations[0].renditions[0].blob.sizeBytes=media.sizeBytes;
let policy = {...template,expiresAt:'1970-01-01T00:30:00Z',rules:{...template.rules,downloadsAllowed:true,originalMediaAllowed:true,maxDownloadBytes:bytes.length*3,allowedRenditionClasses:['offline','original']}};
let now=1000_000, mode='resume', firstFailure=true;
const requests=[];
const server=createServer((req,res)=>{
 const match=/^bytes=(\d+)-(\d+)$/.exec(req.headers.range??'');
 if(!match) {res.writeHead(400).end();return;}
 const start=Number(match[1]),end=Number(match[2]);requests.push({start,end,ifRange:req.headers['if-range']});
 if(mode==='resume' && start>0 && firstFailure) {firstFailure=false;res.writeHead(503).end();return;}
 if(mode==='denial') {res.writeHead(401,{'Content-Length':'1000'});res.flushHeaders();return;}
 if(mode==='ignore') {res.writeHead(200,{'Content-Length':bytes.length}).end(bytes);return;}
 const part=Buffer.from(bytes.subarray(start,end+1));
 if(mode==='corrupt') part[0]^=1;
 res.writeHead(206,{'Content-Range':`bytes ${start}-${end}/${bytes.length}`,'Content-Length':part.length,'ETag':`"${media.sha256}"`});res.end(part);
});
await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
const base=`http://127.0.0.1:${server.address().port}`;
const scope={server:base,environment:'production',account:'session-a'};
const storage=new IndexedDBOfflineStorage('downloads-fixture',new IDBFactory());
const authority=()=>policy;
const client=createClient({baseUrl:base});
const transport=createOfflineDownloadTransport(client,scope);
let manager=new OfflineDownloadManager(scope,storage,{clock:()=>now,maximumBytes:bytes.length*3});
try {
 await manager.pinContext(context,authority);
 for (const change of [
   scene=>{scene.library.id='99999999-9999-4999-8999-999999999999';},
   scene=>{scene.editions[0].presentations[0].renditions[0].blob.sha256='0'.repeat(64);},
   scene=>{scene.title='x'.repeat(513*1024);},
 ]) {
   const invalid=structuredClone(selectedScene);change(invalid);
   await assert.rejects(manager.add(media,token(),authority,invalid),error=>['identity','invalid'].includes(error.code));
 }
 const id=await manager.add(media,token(),authority,selectedScene);
 selectedScene.title='Changed after enqueue';
 await manager.run(id,transport,authority);
 let [row]=await manager.list();
 assert.equal(row.state,'failed');assert.equal(row.downloadedBytes,4*1024*1024);
 manager=new OfflineDownloadManager(scope,storage,{clock:()=>now,maximumBytes:bytes.length*3});
 await manager.retry(id,authority);await manager.run(id,transport,authority);
 [row]=await manager.list();assert.equal(row.state,'complete');assert.equal(row.downloadedBytes,bytes.length);
 assert.equal(row.scene.title,'Canonical Fixture Scene');assert.equal(row.scene.editions.length,1);
 assert.equal(row.scene.editions[0].presentations[0].stereoLayout,'side_by_side');
 assert.equal(row.scene.editions[0].presentations[0].renditions.length,1);
 assert.deepEqual(requests.map(r=>r.start),[0,4*1024*1024,4*1024*1024]);
 assert.equal(requests.at(-1).ifRange,`"${media.sha256}"`);
 // Recovery/retirement must stop a known player immediately, before a slow
 // protected-storage cleanup can finish. The adapter still uses real IDB CAS.
 let delayReads=false, resumeStorage;
 const delayedStorage={
   async read(...args) {const value=await storage.read(...args);if(delayReads){delayReads=false;await new Promise(resolve=>{resumeStorage=resolve;});}return value;},
   replace:(...args)=>storage.replace(...args),payload:(...args)=>storage.payload(...args),
 };
 const retiring=new OfflineDownloadManager(scope,delayedStorage,{clock:()=>now});
 let retiredStop=0;
 const retiredPlayer=await retiring.open(id,'theater',()=>{retiredStop++;},authority);
 const originalPolicy=policy;
 policy={...policy,rules:{...policy.rules,downloadsAllowed:false}};
 delayReads=true;
 const retirement=retiring.reconcile(authority);
 assert.equal(retiredStop,1,'policy denial waited for storage cleanup before stopping the player');
 while(!resumeStorage) await new Promise(resolve=>setImmediate(resolve));
 resumeStorage();await retirement;retiredPlayer.close();
 policy=originalPolicy;
 await manager.renew(id,token(),authority);await manager.retry(id,authority);await manager.run(id,transport,authority);
 let stopped=0;
 // Normal browse-policy expiry suspends transfers; the separately signed grant
 // still admits a completed offline movie without contacting the server.
 now=1800_001;
 const local=await manager.open(id,'theater',()=>{stopped++;},authority);
 assert.equal(local.sizeBytes,bytes.length);
 assert.equal(local.scene.editions[0].presentations[0].projection,'equirectangular_180');
 assert.deepEqual(Buffer.from(await local.read(4*1024*1024-5,20)),bytes.subarray(4*1024*1024-5,4*1024*1024+15));
 const priorRequests=requests.length;await local.read(0,1);assert.equal(requests.length,priorRequests,'offline admission performed an online probe');
 const denied={...policy,expiresAt:'1970-01-01T01:00:00Z',rules:{...policy.rules,offlineStorageAllowed:false}};
 policy=denied;await manager.reconcile(authority);
 assert.equal(stopped,1);assert.equal((await manager.list())[0].state,'denied');
 await assert.rejects(local.read(0,10));

 // Ignored Range and incorrect bytes never become playable, regardless of a
 // nominally successful HTTP status or matching ETag.
 policy={...denied,rules:{...denied.rules,offlineStorageAllowed:true}};
 await manager.cancel(id);
 mode='ignore';const ignored=await manager.add(media,token(),authority);await manager.run(ignored,transport,authority);
 assert.equal((await manager.list())[0].failure,'range');
 await assert.rejects(manager.open(ignored,'theater',()=>{},authority));
 await manager.cancel(ignored);
 mode='denial';const unauthorized=await manager.add(media,token(),authority);
 await Promise.race([manager.run(unauthorized,transport,authority),new Promise((_,reject)=>{const timer=setTimeout(()=>reject(new Error('authorization waited for stalled error body')),1000);timer.unref();})]);
 assert.equal((await manager.list())[0].failure,'authentication');await manager.cancel(unauthorized);
 mode='corrupt';const corrupt=await manager.add(media,token(),authority);await manager.run(corrupt,transport,authority);
 assert.equal((await manager.list())[0].failure,'integrity');assert.equal((await manager.list())[0].downloadedBytes,0);
 await manager.cancel(corrupt);

 mode='resume';const good=await manager.add(media,token(),authority);await manager.run(good,transport,authority);
 // Typical player reads must not reload/hash an entire 4MiB chunk for each
 // 8KiB request. Count actual durable payload I/O through the storage contract.
 let payloadBytes=0;
 const meteredStorage={read:(...args)=>storage.read(...args),replace:(...args)=>storage.replace(...args),async payload(...args) {const value=await storage.payload(...args);payloadBytes+=value?.length??0;return value;}};
 const bufferedOwner=new OfflineDownloadManager(scope,meteredStorage,{clock:()=>now});
 const bufferedMovie=await bufferedOwner.open(good,'theater',()=>{},authority);
 for(let offset=0;offset<512*1024;offset+=8192) assert.deepEqual(await bufferedMovie.read(offset,8192),new Uint8Array(bytes.subarray(offset,offset+8192)));
 assert.ok(payloadBytes<=4*1024*1024,'small sequential playback reads repeatedly reloaded the same durable chunk');
 bufferedMovie.close();

 // A transport can leave its body pending even when it ignores AbortSignal.
 // Pause must close the SDK-owned reader rather than waiting for that transport.
 // Use a distinct account so exact grant/media identity remains canonical.
 const bodyOwner=new OfflineDownloadManager({...scope,account:'body-cancellation'},storage,{clock:()=>now});
 await bodyOwner.pinContext(context,authority);const bodyID=await bodyOwner.add(media,token(),authority);
 let bodyCancelled=false,bodyWaiting=false;
 const stalledBody=bodyOwner.run(bodyID,async request=>new Response(new ReadableStream({pull(){bodyWaiting=true;},cancel(){bodyCancelled=true;}}),{status:206,headers:{'Content-Range':`bytes ${request.offset}-${request.offset+request.length-1}/${media.sizeBytes}`,'Content-Length':String(request.length),'ETag':`"${media.sha256}"`}}),authority);
 while(!bodyWaiting)await new Promise(resolve=>setImmediate(resolve));
 await bodyOwner.pause(bodyID);
 await Promise.race([stalledBody,new Promise((_,reject)=>{const timer=setTimeout(()=>reject(new Error('pause left a custom response body pending')),1000);timer.unref();})]);
 assert.equal(bodyCancelled,true);assert.equal((await bodyOwner.list())[0].state,'paused');await bodyOwner.close();
 let rejectRead;let heldStarted;
 const heldScope={...scope,account:'session-b'};
 const held=new OfflineDownloadManager(heldScope,storage,{clock:()=>now});await held.pinContext(context,authority);
 const heldID=await held.add(media,token(),authority);
 const writing=held.run(heldID,(_input,signal)=>new Promise((_resolve,reject)=>{rejectRead=reject;heldStarted=true;signal.addEventListener('abort',()=>reject(new Error('cancelled')),{once:true});}),authority);
 while(!heldStarted) await new Promise(resolve=>setImmediate(resolve));
 await held.pause(heldID);await writing;
 assert.equal((await held.list())[0].state,'paused');
 await held.retry(heldID,authority);
 const attempts=[];
 const pendingTransport=(input,signal)=>new Promise(resolve=>attempts.push({input,signal,resolve}));
 const firstAttempt=held.run(heldID,pendingTransport,authority);
 while(attempts.length<1) await new Promise(resolve=>setImmediate(resolve));
 now+=120001;
 const secondAttempt=held.run(heldID,pendingTransport,authority);
 while(attempts.length<2) await new Promise(resolve=>setImmediate(resolve));
 await held.close();
 assert.equal(attempts.every(attempt=>attempt.signal.aborted),true,'retirement forgot a superseded transfer attempt');
 for(const attempt of attempts) attempt.resolve(new Response(bytes.subarray(0,4*1024*1024),{status:206,headers:{'Content-Range':`bytes 0-${4*1024*1024-1}/${bytes.length}`,'ETag':`"${media.sha256}"`}}));
 await Promise.all([firstAttempt,secondAttempt]);

 await assert.rejects(new OfflineDownloadManager(heldScope,storage,{clock:()=>now}).list(),error=>error.code==='closed');
 // A sync-only client must revoke a previous download-capable session's files on sign-out.
 const previousScope={...scope,account:'sync-only'};
 const previous=new OfflineAccountSession(previousScope,storage,{clock:()=>now});
 await previous.downloads.pinContext(context,authority);
 const saved=await previous.downloads.add(media,token(),authority);
 await previous.downloads.run(saved,transport,authority);
 previous.retire();
 const key=JSON.stringify([previousScope.server,previousScope.environment,previousScope.account]);
 const readDownloads=async()=>JSON.parse(new TextDecoder().decode((await storage.read(key,'downloads')).data));
 const chunk=(await readDownloads()).jobs[0].chunks[0].id;
 assert.ok((await storage.payload(key,'downloads',chunk))?.length);
 const syncOnly=new OfflineSyncSession(previousScope,storage,{clock:()=>now});
 await syncOnly.close();
 assert.equal((await readDownloads()).retired,true);
 assert.equal((await readDownloads()).jobs.length,0);
 assert.ok(!await storage.payload(key,'downloads',chunk));
 // One retained account owner retires every driver and pending publication
 // before a protected outbox cleanup is allowed to finish.
 const accountScope={...scope,account:'coordinated-session'};
 let delayCleanup=false,releaseCleanup,finishWrite,writeSignal;
 const accountStorage={
   async read(...args) {const value=await storage.read(...args);if(delayCleanup&&args[1]==='outbox'){delayCleanup=false;await new Promise(resolve=>{releaseCleanup=resolve;});}return value;},
   replace:(...args)=>storage.replace(...args),payload:(...args)=>storage.payload(...args),
 };
 const account=new OfflineAccountSession(accountScope,accountStorage,{clock:()=>now});
 await account.downloads.pinContext(context,authority);
 const accountID=await account.downloads.add(media,token(),authority);await account.downloads.run(accountID,transport,authority);
 let accountStops=0;
 const accountMovie=await account.downloads.open(accountID,'theater',()=>{accountStops++;},authority);
 await account.cache.put({library:'library-a',resource:'scene-a'},'metadata',new Uint8Array([9]),policy,{now,freshForMs:1000,retainForMs:2000});
 const syncAuthority={policy,serverStorage:true};
 await account.sync.enqueue({kind:'setting',id:'visual'},{value:{theme:'dark'}},'v1:'+'a'.repeat(32)+':'+'1'.repeat(64),syncAuthority, now, 0);
 const pendingWrite=account.sync.flush((_input,signal)=>new Promise(resolve=>{finishWrite=resolve;writeSignal=signal;}),()=>syncAuthority,()=>now);
 while(!finishWrite) await new Promise(resolve=>setImmediate(resolve));
 delayCleanup=true;const closing=account.close();
 assert.equal(accountStops,1,'sign-out waited for outbox cleanup before stopping local playback');
 assert.equal(writeSignal.aborted,true);assert.equal(account.isActive,false);
 while(!releaseCleanup) await new Promise(resolve=>setImmediate(resolve));
 const rejectedWrite=assert.rejects(pendingWrite,error=>error.code==='closed');
 finishWrite({status:'applied',revision:'v1:'+'a'.repeat(32)+':'+'2'.repeat(64)});await rejectedWrite;
 releaseCleanup();await closing;
 await assert.rejects(accountMovie.read(0,1));
 await assert.rejects(new OfflineAccountSession(accountScope,storage,{clock:()=>now}).cache.usage(),error=>error.code==='closed');
 now=1800_000;
 await assert.rejects(manager.open(good,'theater',()=>{},authority),error=>error.code==='clock');
 now=4600_000;await manager.reconcile(authority);
 assert.equal((await manager.list())[0].state,'expired');assert.equal((await manager.list())[0].downloadedBytes,0);
 console.log('managed downloads: real HTTP resume, independent SHA-256, offline grant admission, policy retirement, cancellation and expiry passed');
} finally {await manager.close();await storage.close();await new Promise(resolve=>server.close(resolve));}
