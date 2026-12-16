package app.velvet.sdk

import app.velvet.sdk.models.AccountSyncMutation
import app.velvet.sdk.models.AccountSyncResult
import app.velvet.sdk.models.AccountSyncTarget
import app.velvet.sdk.models.EffectiveClientPolicy
import app.velvet.sdk.apis.DefaultApi
import com.fasterxml.jackson.module.kotlin.jacksonObjectMapper
import com.fasterxml.jackson.module.kotlin.readValue
import com.sun.net.httpserver.HttpServer
import io.kotlintest.shouldBe
import io.kotlintest.specs.StringSpec
import okhttp3.OkHttpClient
import java.io.IOException
import java.net.InetSocketAddress
import java.nio.file.Files
import java.util.UUID
import java.util.concurrent.CancellationException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

class AccountSyncOutboxFixtureTest : StringSpec({
    fun revision(digit: String) = "v1:" + "a".repeat(32) + ":" + digit.repeat(64)
    val mapper=jacksonObjectMapper().findAndRegisterModules()
    val scope=OfflineScope("https://velvet.example","production","actor-a")
    val favorite=AccountSyncTarget(AccountSyncTarget.Kind.scene_favorite,"scene-a",libraryId="library-a")
    // The sessions in these tests are bound to this account, and the fixture policy names it.
    val sessionAccount="a".repeat(64)
    fun grant(): AccountSyncAuthority = AccountSyncAuthority(mapper.readValue<EffectiveClientPolicy>(javaClass.getResourceAsStream("/offline-cache-policy.json")).copy(accountId=sessionAccount),true)

    "offline progress survives restart without allowing expired sync or crossing clears" {
        val storage=MemoryOfflineStorage()
        val first=OfflineAccountSession(scope,storage,accountId=sessionAccount)
        val permit=OfflineProgressPermit("library-a","scene-a",0,0,sessionAccount,first.downloads.installationId(),"production",0,3600)
        val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a")
        val history=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a")
        for(target in listOf(resume,history)) {
            first.sync.refresh(target,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),
                if(target==resume) mapOf("positionMs" to 12000) else null)},{grant()},{1000})
        }
        first.offlineResume(permit,1002) shouldBe 12000L
        first.sync.purge(null,80000)
        first.offlineResume(permit,80001) shouldBe 12000L
        for(session in listOf(null,"play-one","play-one")) {
            first.recordOfflineProgress(permit,35000,120000,false,session,81000) { true }
        }
        fun refused(operation: ()->Unit): String? = try { operation();null } catch(error:AccountSyncException){error.code}
        refused { first.sync.pending(grant(),81001) } shouldBe "denied"
        first.retire()
        val second=OfflineAccountSession(scope,storage,accountId=sessionAccount)
        second.offlineResume(permit,82000) shouldBe 35000L
        refused { second.recordOfflineProgress(permit,60000,120000,false,null,82001) { false } } shouldBe "refused"
        second.sync.adoptClearGenerations(mapOf(AccountSyncCategory.RESUME to 4L), epochs=second.sync.clearEpochs())
        refused { second.offlineResume(permit,83000) } shouldBe "cleared"
        refused { second.recordOfflineProgress(permit,90000,120000,false,null,83001) { true } } shouldBe "cleared"
        val fresh=grant().let { it.copy(policy=it.policy.copy(expiresAt=it.policy.expiresAt.plusDays(1))) }
        second.sync.pending(fresh,83002).single().value?.get("plays") shouldBe 1
        refused { second.offlineResume(permit,3600000) } shouldBe "denied"
    }

    "generated HTTP sync preserves null deletion and authoritative denial before a stalled body" {
        val mode=java.util.concurrent.atomic.AtomicInteger(200)
        val release=CountDownLatch(1)
        val server=com.sun.net.httpserver.HttpServer.create(java.net.InetSocketAddress("127.0.0.1",0),0)
        server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            val input=mapper.readTree(exchange.requestBody)
            check(exchange.requestHeaders.getFirst("Authorization")=="Bearer synthetic-fixture")
            if(mode.get()!=200) {
                exchange.sendResponseHeaders(mode.get(),1000);exchange.responseBody.write(32);exchange.responseBody.flush()
                release.await(3,TimeUnit.SECONDS);exchange.close()
            } else {
                val read=exchange.requestURI.path=="/api/v1/account-sync/read"
                check(input["target"]["id"].asText()=="visual")
                if(!read)check(input.has("value") && input["value"].isNull)
                val value=if(read)"\"value\":null," else ""
                val result=("{"+value+"\"clearGenerations\":{},\"status\":\""+(if(read)"read" else "applied")+"\",\"revision\":\""+revision("1")+"\"}").toByteArray()
                exchange.sendResponseHeaders(200,result.size.toLong());exchange.responseBody.use {it.write(result)}
            }
        }
        server.start()
        val client=okhttp3.OkHttpClient.Builder().readTimeout(2,TimeUnit.SECONDS).build()
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=app.velvet.sdk.apis.DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            val target=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
            transport.read(target,AccountSyncCancellation()).status shouldBe AccountSyncResult.Status.read
            transport.apply(AccountSyncMutation(target,0,java.util.UUID.randomUUID().toString(),revision("1"),null),AccountSyncCancellation()).status shouldBe AccountSyncResult.Status.applied
            for(status in listOf(401,403)) {
                mode.set(status)
                val started=System.nanoTime()
                val error=runCatching {transport.read(target,AccountSyncCancellation())}.exceptionOrNull()
                (error as? AccountSyncTransportException)?.code shouldBe if(status==401)"authentication" else "permission"
                check(TimeUnit.NANOSECONDS.toMillis(System.nanoTime()-started)<1000) {"Denial waited for the optional body"}
            }
        } finally {release.countDown();server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    "the account pin helper names every account-pin case as Core does" {
        val cases=mapper.readTree(javaClass.getResourceAsStream("/account-pin-cases.json"))["cases"]
        check(cases.size()>0)
        for(case in cases) {
            // The claims as a JSON decoder gives them: iss and sub when they are strings.
            val claims=mapper.readTree(case["claims"].asText())
            val issuer=claims["iss"]?.takeIf {it.isTextual}?.asText();val subject=claims["sub"]?.takeIf {it.isTextual}?.asText()
            val pin=if(issuer!=null && subject!=null) AccountSyncHttpTransport.expectedAccount(issuer,subject) else null
            Pair(case["name"].asText(),pin) shouldBe Pair(case["name"].asText(),case["accountPin"].takeUnless {it.isNull}?.asText())
        }
        // Core's blank test is Go's strings.TrimSpace: U+0085 and U+3000 are space, U+200B and U+001C are not.
        AccountSyncHttpTransport.expectedAccount("https://id.example","\u0085　 \t") shouldBe null
        (AccountSyncHttpTransport.expectedAccount("https://id.example","​")!=null) shouldBe true
        (AccountSyncHttpTransport.expectedAccount("https://id.example","\u001c")!=null) shouldBe true
        AccountSyncHttpTransport.expectedAccount("","alice") shouldBe null
        (AccountSyncHttpTransport.expectedAccount(" ","alice")!=null) shouldBe true
    }

    "a 409 account_mismatch suspends replay until resume; other 409s stay invalid; reads carry expectedAccount" {
        val account=requireNotNull(AccountSyncHttpTransport.expectedAccount("https://id.example","alice"))
        // The 409 code, the 409 body's exact size (padded), or a 409 whose body never arrives.
        val conflictCode=AtomicReference<String?>(null);val conflictSize=AtomicInteger(0);val truncated=AtomicBoolean(false)
        val bodies=LinkedBlockingQueue<com.fasterxml.jackson.databind.JsonNode>()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0)
        server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            bodies.add(mapper.readTree(exchange.requestBody))
            val code=conflictCode.get()
            if(truncated.get()) {
                exchange.sendResponseHeaders(409,1000);exchange.responseBody.write("{\"error\"".toByteArray());exchange.responseBody.flush();exchange.close()
                return@createContext
            }
            val (status,body)=if(code!=null) {
                val head="{\"error\":{\"code\":\"$code\",\"requestId\":\"r\",\"message\":\"";val tail="\"}}"
                409 to head+"x".repeat(maxOf(0,conflictSize.get()-head.length-tail.length))+tail
            } else 200 to "{\"clearGenerations\":$ZERO_GENERATIONS,\"value\":null,\"status\":\"${if(exchange.requestURI.path.endsWith("/read"))"read" else "applied"}\",\"revision\":\"${revision("2")}\"}"
            val bytes=body.toByteArray();exchange.responseHeaders.add("Content-Type","application/json")
            exchange.sendResponseHeaders(status,bytes.size.toLong());exchange.responseBody.use {it.write(bytes)}
        }
        server.start()
        val client=OkHttpClient.Builder().readTimeout(2,TimeUnit.SECONDS).build()
        fun failure(block: ()->Unit)=(runCatching(block).exceptionOrNull() as? AccountSyncTransportException)?.code
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            val target=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
            // Reads and writes name the account when given one, and nothing by default.
            transport.read(target,AccountSyncCancellation(),account).status shouldBe AccountSyncResult.Status.read
            bodies.take()["expectedAccount"].asText() shouldBe account
            transport.read(target,AccountSyncCancellation())
            bodies.take().has("expectedAccount") shouldBe false
            transport.apply(AccountSyncMutation(target,0,UUID.randomUUID().toString(),revision("1"),null),AccountSyncCancellation(),account)
            bodies.take()["expectedAccount"].asText() shouldBe account
            failure {transport.read(target,AccountSyncCancellation(),"A".repeat(64))} shouldBe "invalid"
            failure {transport.apply(AccountSyncMutation(target,0,UUID.randomUUID().toString(),revision("1"),null,"b".repeat(64)),AccountSyncCancellation(),account)} shouldBe "invalid"
            bodies.isEmpty() shouldBe true

            // An answer the app refuses (made for another account) fails as accountMismatch before its body is read.
            val refusing=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client) {it.code!=200}
            failure {refusing.read(target,AccountSyncCancellation(),account)} shouldBe "accountMismatch"
            bodies.take()["expectedAccount"].asText() shouldBe account
            val admitting=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client) {true}
            admitting.read(target,AccountSyncCancellation(),account).status shouldBe AccountSyncResult.Status.read
            bodies.take()["expectedAccount"].asText() shouldBe account

            // The 409 body is read up to exactly 64 KiB; one byte more is invalid.
            conflictCode.set("account_mismatch")
            failure {transport.read(target,AccountSyncCancellation(),account)} shouldBe "accountMismatch"
            conflictSize.set(64*1024)
            failure {transport.read(target,AccountSyncCancellation(),account)} shouldBe "accountMismatch"
            conflictSize.set(64*1024+1)
            failure {transport.read(target,AccountSyncCancellation(),account)} shouldBe "invalid"
            conflictSize.set(0)
            // A 409 whose body never arrives is a network failure, not an outcome.
            truncated.set(true)
            (runCatching {transport.read(target,AccountSyncCancellation(),account)}.exceptionOrNull() is IOException) shouldBe true
            truncated.set(false)
            bodies.clear()

            val authority=grant();val storage=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,storage)
            val first=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            box.enqueue(target,mapOf("value" to mapOf("theme" to "dark")),revision("1"),0,authority,1001)
            fun flush(now: Long)=failure {box.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{now})}
            // The flush stops at the mismatch and says so; the second operation was never sent.
            flush(1002) shouldBe "accountMismatch"
            bodies.size shouldBe 1
            box.pending(authority,1003).first {it.id==first}.let {
                it.state shouldBe AccountSyncState.PENDING
                it.failure shouldBe "accountMismatch"
                it.nextAttemptAt shouldBe 1002L
            }
            box.pending(authority,1003).none {it.state==AccountSyncState.BLOCKED} shouldBe true
            // The entry keeps the failure as a string the earlier entry schema knows (the version 2 journal around it
            // is refused by earlier builds as a whole).
            val old=jacksonObjectMapper().configure(com.fasterxml.jackson.databind.DeserializationFeature.FAIL_ON_UNKNOWN_PROPERTIES,false)
                .readValue<OldOutboxDocument>(storage.document("outbox").single())
            old.entries.first {it.id==first}.failure shouldBe "accountMismatch"
            // Replay stays suspended, whatever Core would answer now, until resume.
            conflictCode.set(null);bodies.clear()
            flush(1004) shouldBe "accountMismatch"
            flush(30_000) shouldBe "accountMismatch"
            bodies.isEmpty() shouldBe true
            box.resume(authority,30_001)
            box.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{30_002}) shouldBe 2
            bodies.size shouldBe 2

            // A 409 whose body never arrives stays network, with backoff, and never ends a suspension.
            bodies.clear();truncated.set(true)
            val lost=AccountSyncOutbox(scope.copy(account="actor-c"),MemoryOfflineStorage())
            lost.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            lost.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{1001}) shouldBe 0
            lost.pending(authority,1002).single().let {it.failure shouldBe "network";(it.nextAttemptAt>1001) shouldBe true}
            truncated.set(false);conflictCode.set("account_mismatch")
            failure {lost.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{30_000})} shouldBe "accountMismatch"
            conflictCode.set(null);truncated.set(true);bodies.clear()
            failure {lost.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{50_000})} shouldBe "accountMismatch"
            bodies.isEmpty() shouldBe true
            truncated.set(false)
            // retry of the refused operation also ends the suspension.
            lost.retry(lost.pending(authority,50_001).single().id,authority,50_001)
            lost.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{50_002}) shouldBe 1

            // Any other 409 stays invalid: blocked, and the flush goes on.
            conflictCode.set("conflict")
            failure {transport.read(target,AccountSyncCancellation(),account)} shouldBe "invalid"
            bodies.clear()
            val other=AccountSyncOutbox(scope.copy(account="actor-b"),MemoryOfflineStorage())
            other.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            other.enqueue(target,mapOf("value" to mapOf("theme" to "dark")),revision("1"),0,authority,1001)
            other.flush({input,cancel->transport.apply(input,cancel,account)},{authority},{1002}) shouldBe 0
            bodies.size shouldBe 2
            other.pending(authority,1003).map {it.state to it.failure} shouldBe List(2) {AccountSyncState.BLOCKED to "invalid"}
        } finally {server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    "file-backed outbox preserves retry identity order conflicts replay and retirement" {
        val root=Files.createTempDirectory("velvet-outbox").toFile()
        try {
            val authority=grant();val storage=FileOfflineStorage(root);val box=AccountSyncOutbox(scope,storage)
            val first=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            box.enqueue(favorite,mapOf("favorite" to false),revision("1"),0,authority,1001)
            val requests=mutableListOf<AccountSyncMutation>()
            box.flush({input,_->requests+=input;throw AccountSyncTransportException("network")},{authority},{1002}) shouldBe 0
            val restarted=AccountSyncOutbox(scope,FileOfflineStorage(root))
            restarted.pending(authority,1003).first().id shouldBe first
            restarted.pending(authority,1003).first().attempts shouldBe 1
            restarted.flush({_,_->throw AssertionError("Backoff was not retained")},{authority},{1003}) shouldBe 0
            restarted.retry(first,authority,1004)
            restarted.flush({input,_->requests+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1004},1) shouldBe 1
            restarted.pending(authority,1005).single().expectedRevision shouldBe revision("2")
            restarted.flush({input,_->requests+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("3"))},{authority},{1005}) shouldBe 1
            requests[0].operationId shouldBe requests[1].operationId
            requests[2].expectedRevision shouldBe revision("2")
            requests.map { mapper.valueToTree<com.fasterxml.jackson.databind.JsonNode>(it.value)["favorite"].asBoolean() } shouldBe listOf(true,true,false)
            val settings=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
            val conflict=restarted.enqueue(settings,mapOf("value" to mapOf("theme" to "dark", "optional" to null)),revision("1"),0,authority,2000)
            restarted.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("4"),mapOf("value" to mapOf("theme" to "light")))},{authority},{2001}) shouldBe 0
            restarted.flush({_,_->throw AssertionError("Conflict silently rebased")},{authority},{2002}) shouldBe 0
            restarted.resolve(conflict,true,authority,2003)
            restarted.flush({input,_->
                (input.operationId==conflict) shouldBe false
                input.expectedRevision shouldBe revision("4")
                val wire=app.velvet.sdk.infrastructure.Serializer.jacksonObjectMapper.readTree(app.velvet.sdk.infrastructure.Serializer.jacksonObjectMapper.writeValueAsBytes(input))
                wire["value"]["value"].has("optional") shouldBe true
                wire["value"]["value"]["optional"].isNull shouldBe true
                AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("5"))
            },{authority},{2004}) shouldBe 1
            val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a")
            restarted.enqueue(resume,mapOf("positionMs" to 100000,"durationMs" to 200000),revision("1"),0,authority,3000)
            restarted.enqueue(resume,mapOf("positionMs" to 5000,"durationMs" to 200000),revision("1"),0,authority,3001)
            restarted.pending(authority,3002).single().value?.get("positionMs") shouldBe 5000
            val device=authority.copy(serverStorage=false)
            (runCatching { restarted.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,device,3003) }.exceptionOrNull() as? AccountSyncException)?.code shouldBe "denied"
            AccountSyncOutbox(scope.copy(account="actor-b"),storage).pending(authority,3003) shouldBe emptyList()
            restarted.close()
            (runCatching { AccountSyncOutbox(scope,storage).pending(authority,3004) }.exceptionOrNull() as? AccountSyncException)?.code shouldBe "closed"
        } finally {root.deleteRecursively()}
    }
    "durable observations fence passive reads after offline edits and acknowledgments" {
        val root=Files.createTempDirectory("velvet-outbox-observations").toFile()
        val executor=Executors.newSingleThreadExecutor()
        try {
            val authority=grant();val storage=FileOfflineStorage(root);val box=AccountSyncOutbox(scope,storage)
            val visual=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
            val light=mapOf("value" to mapOf("theme" to "light"));val dark=mapOf("value" to mapOf("theme" to "dark"))
            box.refresh(visual,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),light)},{authority},{1000})?.value shouldBe light
            val restarted=AccountSyncOutbox(scope,FileOfflineStorage(root))
            restarted.snapshot(visual,authority,1001)?.valueKnown shouldBe true
            restarted.enqueue(visual,dark,null,0,authority,1002)
            box.snapshot(visual,authority,1003)?.localValue shouldBe dark
            val readStarted=CountDownLatch(1);val release=CountDownLatch(1)
            val stale=executor.submit<AccountSyncSnapshot?> {box.refresh(visual,{_,_->readStarted.countDown();check(release.await(5,TimeUnit.SECONDS));AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),light)},{authority},{1004})}
            readStarted.await(3,TimeUnit.SECONDS) shouldBe true
            restarted.flush({input,_->input.expectedRevision shouldBe revision("1");AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1005}) shouldBe 1
            release.countDown();stale.get(3,TimeUnit.SECONDS)?.revision shouldBe revision("2")
            val committed=box.snapshot(visual,authority,1006)
            // The applied write stays readable as this device's latest value until a new read.
            committed?.value shouldBe light
            committed?.needsRefresh shouldBe true
            committed?.hasLocalIntent shouldBe true
            committed?.hasPendingIntent shouldBe false
            committed?.localValue shouldBe dark
            val id=box.enqueue(visual,null,null,0,authority,1007)
            box.flush({input,_->input.expectedRevision shouldBe revision("2");AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("3"),light)},{authority},{1008}) shouldBe 0
            box.resolve(id,false,authority,1009)
            box.snapshot(visual,authority,1010)?.value shouldBe light
            box.snapshot(visual,authority,1010)?.hasLocalIntent shouldBe false
            val unknown=AccountSyncTarget(AccountSyncTarget.Kind.history,"unknown-scene")
            (runCatching {box.enqueue(unknown,null,null,0,authority,1011)}.exceptionOrNull() as? AccountSyncException)?.code shouldBe "unobserved"
            val expiring=authority.copy(policy=authority.policy.copy(expiresAt=java.time.OffsetDateTime.parse("1970-01-10T00:00:00Z")))
            val expiredID=box.enqueue(visual,dark,null,0,expiring,2000)
            box.enqueue(visual,null,null,0,expiring,2001)
            box.flush({_,_->throw AssertionError("Expired intent sent")},{expiring},{7*86_400_000L+2002}) shouldBe 0
            box.pending(expiring,7*86_400_000L+2003).first().state shouldBe AccountSyncState.EXPIRED
            box.discard(expiredID,expiring,7*86_400_000L+2004)
            // Discard drops only that record; the later (also expired) one stays.
            val remaining=box.pending(expiring,7*86_400_000L+2005)
            remaining.size shouldBe 1
            (remaining.single().id==expiredID) shouldBe false
            remaining.single().state shouldBe AccountSyncState.EXPIRED
        } finally {executor.shutdownNow();root.deleteRecursively()}
    }
    "expired lease completion cannot replace a newer attempt on the same owner" {
        val root=Files.createTempDirectory("velvet-outbox-leases").toFile()
        val executor=Executors.newFixedThreadPool(2)
        try {
            val authority=grant();val box=AccountSyncOutbox(scope,FileOfflineStorage(root));val now=AtomicLong(1000)
            box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            val oldStarted=CountDownLatch(1);val newStarted=CountDownLatch(1);val finishOld=CountDownLatch(1);val finishNew=CountDownLatch(1)
            val old=executor.submit<Int> {box.flush({_,_->oldStarted.countDown();check(finishOld.await(5,TimeUnit.SECONDS));throw AccountSyncTransportException("network")},{authority},{now.get()},1)}
            oldStarted.await(3,TimeUnit.SECONDS) shouldBe true
            now.set(31001)
            val next=executor.submit<Int> {box.flush({_,_->newStarted.countDown();check(finishNew.await(5,TimeUnit.SECONDS));AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{now.get()},1)}
            newStarted.await(3,TimeUnit.SECONDS) shouldBe true
            finishOld.countDown();old.get(3,TimeUnit.SECONDS) shouldBe 0
            finishNew.countDown();next.get(3,TimeUnit.SECONDS) shouldBe 1
            box.pending(authority,31002) shouldBe emptyList()
        } finally {executor.shutdownNow();root.deleteRecursively()}
    }

    fun waitFor(condition: ()->Boolean) { repeat(300) { if(condition()) return; Thread.sleep(10) }; error("Timed out") }
    fun position(ms: Int) = mapOf("positionMs" to ms,"durationMs" to 1_000_000)
    fun view(plays: Int, seconds: Int) = mapOf("plays" to plays,"watchedSeconds" to seconds)

    // The policy expires, or stops allowing offline storage, while the
    // replay waits on storage. Nothing is sent and the operation stays queued unsent.
    "replay revalidates authority after a blocked storage step" {
        for(change in listOf("expired","offline storage disallowed")) {
            val executor=Executors.newSingleThreadExecutor()
            try {
                val base=grant();val storage=MemoryOfflineStorage()
                val armed=AtomicBoolean(false);val entered=CountDownLatch(1);val release=CountDownLatch(1)
                val gated=object: OfflineDocumentStorage by storage {
                    override fun read(scope: String, collection: String): OfflineRecord {
                        if(armed.getAndSet(false)) {entered.countDown();check(release.await(5,TimeUnit.SECONDS))}
                        return storage.read(scope,collection)
                    }
                }
                val box=AccountSyncOutbox(scope,gated);val now=AtomicLong(1000);val current=AtomicReference(base);val sent=AtomicInteger()
                val id=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,base,1000)
                armed.set(true)
                val flush=executor.submit<Int> {box.flush({_,_->sent.incrementAndGet();AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{current.get()},{now.get()})}
                entered.await(3,TimeUnit.SECONDS) shouldBe true
                if(change=="expired") now.set(60001) // The fixture policy expires at 60 s.
                else current.set(base.copy(policy=base.policy.copy(rules=base.policy.rules.copy(offlineStorageAllowed=false))))
                release.countDown()
                (runCatching {flush.get(3,TimeUnit.SECONDS)}.exceptionOrNull()?.cause as? AccountSyncException)?.code shouldBe "denied"
                sent.get() shouldBe 0
                val row=box.pending(base,1001).single()
                row.id shouldBe id;row.state shouldBe AccountSyncState.PENDING;row.attempts shouldBe 0
            } finally {executor.shutdownNow()}
        }
    }

    // Canceling the caller's signal, or interrupting the waiting thread,
    // cancels the OkHttp call on the wire and stops the replay between operations.
    "cancellation and interruption cancel the in-flight call and stop the replay" {
        val requests=AtomicInteger();val closed=LinkedBlockingQueue<Boolean>()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            exchange.requestBody.readBytes();requests.incrementAndGet()
            exchange.sendResponseHeaders(200,1000)
            // A slow, incomplete body: only a canceled client closes the connection early.
            try {repeat(250) {exchange.responseBody.write(32);exchange.responseBody.flush();Thread.sleep(20)};closed.add(false)}
            catch(_: IOException) {closed.add(true)} finally {runCatching {exchange.close()}}
        }
        server.start()
        val client=OkHttpClient.Builder().readTimeout(30,TimeUnit.SECONDS).build()
        val executor=Executors.newFixedThreadPool(2)
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            val visual=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
            val input=AccountSyncMutation(visual,0,UUID.randomUUID().toString(),revision("1"),null)
            val signal=AccountSyncCancellation()
            val signalled=executor.submit<AccountSyncResult> {transport.apply(input,signal)}
            waitFor {requests.get()==1}
            val cancelledAt=System.nanoTime();signal.cancel()
            (runCatching {signalled.get(2,TimeUnit.SECONDS)}.exceptionOrNull()?.cause is CancellationException) shouldBe true
            (TimeUnit.NANOSECONDS.toMillis(System.nanoTime()-cancelledAt)<1000) shouldBe true
            closed.poll(3,TimeUnit.SECONDS) shouldBe true
            val interrupted=executor.submit<AccountSyncResult> {transport.apply(input,AccountSyncCancellation())}
            waitFor {requests.get()==2}
            interrupted.cancel(true)
            closed.poll(3,TimeUnit.SECONDS) shouldBe true

            val authority=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
            val first=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            box.enqueue(visual,null,revision("1"),0,authority,1001)
            val stop=AccountSyncCancellation();val sent=java.util.Collections.synchronizedList(mutableListOf<String>())
            val flush=executor.submit<Int> {box.flush({mutation,cancellation->sent+=mutation.operationId;transport.apply(mutation,cancellation)},{authority},{1002},10,stop)}
            waitFor {requests.get()==3}
            stop.cancel()
            (runCatching {flush.get(3,TimeUnit.SECONDS)}.exceptionOrNull()?.cause is CancellationException) shouldBe true
            closed.poll(3,TimeUnit.SECONDS) shouldBe true
            sent.toList() shouldBe listOf(first)
            val rows=box.pending(authority,1003)
            rows.size shouldBe 2;rows.first().id shouldBe first;rows.first().state shouldBe AccountSyncState.PENDING;rows.first().attempts shouldBe 1
            val replayed=mutableListOf<String>()
            box.flush({mutation,_->replayed+=mutation.operationId;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1004}) shouldBe 2
            replayed.first() shouldBe first
        } finally {executor.shutdownNow();server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    // The outbox owns no list projection; an acknowledgment tells the
    // app, which invalidates the cached list it keeps.
    "an acknowledgment lets the app invalidate its projection" {
        val authority=grant();val account=OfflineAccountSession(scope,MemoryOfflineStorage(),accountId=sessionAccount)
        val lists=OfflineCacheKey("_account","playlists")
        account.cache.put(lists,OfflineCacheKind.METADATA,"[{\"id\":\"list-a\",\"name\":\"Old\"}]".toByteArray(),authority.policy,1000,10000,10000)
        val playlist=AccountSyncTarget(AccountSyncTarget.Kind.playlist,"list-a");val renamed=mapOf("name" to "New")
        val operation=account.sync.enqueue(playlist,renamed,revision("1"),0,authority,1001)
        account.sync.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1002)
        val acknowledged=mutableListOf<AccountSyncAcknowledgement>()
        account.sync.flush({input,_->
            if(input.target.kind==AccountSyncTarget.Kind.playlist) AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))
            else AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("3"),mapOf("favorite" to false))
        },{authority},{1003},onAcknowledged={ack->acknowledged+=ack;if(ack.target.kind==AccountSyncTarget.Kind.playlist) account.cache.remove(lists,OfflineCacheKind.METADATA)}) shouldBe 1
        acknowledged.size shouldBe 1 // A conflict is not an acknowledgment.
        acknowledged.single().operationId shouldBe operation
        acknowledged.single().revision shouldBe revision("2")
        acknowledged.single().value shouldBe renamed
        account.cache.get(lists,OfflineCacheKind.METADATA,authority.policy,1004) shouldBe null
    }

    // One call purges what the policy no longer allows. Expiry drops the
    // canonical values the journal holds; disallowing offline storage drops everything.
    "enforcePolicy purges the journal and the cache" {
        val authority=grant();val account=OfflineAccountSession(scope,MemoryOfflineStorage(),accountId=sessionAccount)
        val later=authority.policy.copy(expiresAt=java.time.OffsetDateTime.parse("1970-01-10T00:00:00Z"));val fresh=authority.copy(policy=later)
        val playlist=AccountSyncTarget(AccountSyncTarget.Kind.playlist,"list-a");val visual=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
        val key=OfflineCacheKey("_account","playlists")
        account.sync.refresh(playlist,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),mapOf("name" to "Saved"))},{authority},{1000})
        account.sync.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1001)
        val conflict=account.sync.enqueue(visual,mapOf("value" to mapOf("theme" to "dark")),revision("1"),0,authority,1002)
        account.sync.flush({input,_->
            if(input.target.kind==AccountSyncTarget.Kind.setting) AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("2"),mapOf("value" to mapOf("theme" to "light")))
            else throw AccountSyncTransportException("network")
        },{authority},{1003})
        account.cache.put(key,OfflineCacheKind.METADATA,"[]".toByteArray(),authority.policy,1004,10000,10000)

        account.enforcePolicy(authority.policy,60001) // Expired at 60 s.
        val observed=account.sync.snapshot(playlist,fresh,60002)
        observed?.value shouldBe null;observed?.valueKnown shouldBe false;observed?.needsRefresh shouldBe true;observed?.revision shouldBe revision("1")
        val kept=account.sync.pending(fresh,60003)
        kept.size shouldBe 2 // Unsent intents are the user's own and stay.
        val reopened=kept.single {it.id==conflict}
        reopened.state shouldBe AccountSyncState.PENDING;reopened.remoteValue shouldBe null;reopened.remoteRevision shouldBe null
        account.cache.usage().entries shouldBe 0

        account.cache.put(key,OfflineCacheKind.METADATA,"[]".toByteArray(),later,60004,10000,10000)
        account.enforcePolicy(null,60005)
        account.cache.usage().entries shouldBe 0

        account.enforcePolicy(later.copy(rules=later.rules.copy(offlineStorageAllowed=false)),60006)
        account.sync.pending(fresh,60007) shouldBe emptyList()
        account.sync.snapshot(playlist,fresh,60008) shouldBe null
    }

    // Progress ticks after a failed flush coalesce instead of growing the
    // queue, and at the journal cap the newest position replaces the queued one.
    "resume and history coalesce after a failed flush and the cap keeps the newest position" {
        val authority=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a");val history=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a")
        val head=box.enqueue(resume,position(1000),revision("1"),0,authority,1000)
        box.enqueue(history,view(1,10),revision("1"),0,authority,1000)
        box.flush({_,_->throw AccountSyncTransportException("network")},{authority},{1001})
        for(tick in 0 until 50) {
            box.enqueue(resume,position(2000+tick),null,0,authority,1002L+tick)
            box.enqueue(history,view(1,20+tick),null,0,authority,1002L+tick)
        }
        var rows=box.pending(authority,1100)
        val positions=rows.filter {it.target.kind==AccountSyncTarget.Kind.resume};val views=rows.filter {it.target.kind==AccountSyncTarget.Kind.history}
        positions.size shouldBe 2 // A sent operation is kept; one follower holds the latest value.
        positions.first().id shouldBe head;positions.first().attempts shouldBe 1
        positions.last().value?.get("positionMs") shouldBe 2049;positions.last().predecessor shouldBe head
        views.size shouldBe 2;(views.last().value?.get("plays") as Number).toInt() shouldBe 50;views.last().value?.get("watchedSeconds") shouldBe 69

        // Fill the journal to its cap, then end the follower so the attempted head is the tail.
        box.discard(positions.last().id,authority,1101)
        for(index in 0 until 1000-3) // Ten targets: the journal also keeps at most 500 observed targets.
            box.enqueue(AccountSyncTarget(AccountSyncTarget.Kind.scene_favorite,"scene-${index%10}",libraryId="library-a"),mapOf("favorite" to (index%2==0)),revision("1"),0,authority,1102)
        box.pending(authority,1103).size shouldBe 1000
        val newest=box.enqueue(resume,position(9000),null,0,authority,1104)
        rows=box.pending(authority,1105)
        rows.size shouldBe 1000
        val kept=rows.filter {it.target.kind==AccountSyncTarget.Kind.resume}
        kept.map {it.id} shouldBe listOf(newest);kept.single().value?.get("positionMs") shouldBe 9000;kept.single().expectedRevision shouldBe revision("1")
        (runCatching {box.enqueue(favorite,mapOf("favorite" to false),revision("1"),0,authority,1106)}.exceptionOrNull() as? AccountSyncException)?.code shouldBe "capacity"
    }

    // An operation that expires leaves a record but no longer blocks the
    // edits queued behind it, or new ones.
    "an expired head no longer wedges its target" {
        val base=grant();val authority=base.copy(policy=base.policy.copy(expiresAt=java.time.OffsetDateTime.parse("1970-01-10T00:00:00Z")))
        val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val visual=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual");val week=7*86_400_000L
        val old=box.enqueue(visual,mapOf("value" to mapOf("theme" to "dark")),revision("1"),0,authority,1000)
        box.flush({_,_->throw AccountSyncTransportException("network")},{authority},{1001})
        val newer=box.enqueue(visual,mapOf("value" to mapOf("theme" to "light")),null,0,authority,week-1000)
        val sent=mutableListOf<AccountSyncMutation>()
        box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{week+1000}) shouldBe 1
        sent.map {it.operationId} shouldBe listOf(newer);sent.single().expectedRevision shouldBe revision("1")
        var rows=box.pending(authority,week+1001)
        rows.map {it.id} shouldBe listOf(old);rows.single().state shouldBe AccountSyncState.EXPIRED
        val later=box.enqueue(visual,null,null,0,authority,week+1002)
        rows=box.pending(authority,week+1003)
        rows.single {it.id==later}.predecessor shouldBe null;rows.single {it.id==later}.expectedRevision shouldBe revision("2")
        box.discard(old,authority,week+1004)
        box.pending(authority,week+1005).map {it.id} shouldBe listOf(later)
    }

    // "use server" and discard settle one edit; later edits still apply.
    "use server and discard keep later edits" {
        val authority=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val sent=mutableListOf<AccountSyncMutation>()
        val playlist=AccountSyncTarget(AccountSyncTarget.Kind.playlist,"list-a")
        fun named(name: String)=mapOf("name" to name,"items" to emptyList<Any>())
        val first=box.enqueue(playlist,named("A"),revision("1"),0,authority,1000)
        val second=box.enqueue(playlist,named("B"),null,0,authority,1001)
        box.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("2"),named("Server"))},{authority},{1002})
        box.resolve(first,false,authority,1003)
        val state=box.snapshot(playlist,authority,1004)
        state?.value shouldBe named("Server");state?.localValue shouldBe named("B");state?.hasPendingIntent shouldBe true
        var rows=box.pending(authority,1005)
        rows.map {it.id} shouldBe listOf(second);rows.single().predecessor shouldBe null;rows.single().expectedRevision shouldBe revision("2")
        box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("3"))},{authority},{1006})
        val third=box.enqueue(playlist,named("C"),null,0,authority,1007)
        val fourth=box.enqueue(playlist,named("D"),null,0,authority,1008)
        box.discard(third,authority,1009)
        rows=box.pending(authority,1010)
        rows.map {it.id} shouldBe listOf(fourth);rows.single().predecessor shouldBe null;rows.single().expectedRevision shouldBe revision("3")
        box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("4"))},{authority},{1011})
        sent.map {it.operationId} shouldBe listOf(second,fourth);sent.map {it.expectedRevision} shouldBe listOf(revision("2"),revision("3"))
        sent.map {mapper.valueToTree<com.fasterxml.jackson.databind.JsonNode>(it.value)["name"].asText()} shouldBe listOf("B","D")
    }

    // After an applied write, a read that fails during an outage still
    // finds the value this device synced, not absence.
    "an applied write stays readable during an outage" {
        val authority=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a")
        val canonical=mapOf("positionMs" to 100,"durationMs" to 1_000_000,"updatedAt" to "1970-01-01T00:00:01Z")
        box.refresh(resume,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),canonical)},{authority},{1000})
        box.enqueue(resume,position(500),null,0,authority,1001)
        box.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1002})
        (runCatching {box.refresh(resume,{_,_->throw AccountSyncTransportException("network")},{authority},{1003})}.exceptionOrNull() as? AccountSyncTransportException)?.code shouldBe "network"
        val offline=box.snapshot(resume,authority,1004)
        offline?.revision shouldBe revision("2");offline?.hasLocalIntent shouldBe true;offline?.hasPendingIntent shouldBe false
        offline?.localValue shouldBe position(500);offline?.needsRefresh shouldBe true;offline?.value shouldBe canonical
        val reread=mapOf("positionMs" to 500,"durationMs" to 1_000_000,"updatedAt" to "1970-01-01T00:00:02Z")
        val online=box.refresh(resume,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("2"),reread)},{authority},{1005})
        online?.value shouldBe reread;online?.hasLocalIntent shouldBe false;online?.needsRefresh shouldBe false

        val history=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a");val aggregate=mapOf("playCount" to 3)
        box.refresh(history,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),aggregate)},{authority},{1006})
        box.enqueue(history,view(1,30),null,0,authority,1007)
        box.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1008})
        val viewed=box.snapshot(history,authority,1009)
        viewed?.hasLocalIntent shouldBe false // An increment is not a value.
        viewed?.value shouldBe aggregate;viewed?.needsRefresh shouldBe true
    }

    // One playback session counts one play, across a process restart.
    "a playback session counts one play across restarts" {
        val authority=grant();val storage=MemoryOfflineStorage();val sent=mutableListOf<AccountSyncMutation>()
        val history=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a")
        val box=AccountSyncOutbox(scope,storage)
        box.enqueue(history,view(1,10),revision("1"),0,authority,1000,"session-a")
        box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1001})
        val restarted=AccountSyncOutbox(scope,storage)
        restarted.enqueue(history,view(1,20),null,0,authority,1002,"session-a")
        (restarted.pending(authority,1003).single().value?.get("plays") as Number).toInt() shouldBe 0
        restarted.enqueue(history,view(1,5),null,0,authority,1004,"session-b")
        val row=restarted.pending(authority,1005).single()
        (row.value?.get("plays") as Number).toInt() shouldBe 1;row.value?.get("watchedSeconds") shouldBe 5
        mapper.valueToTree<com.fasterxml.jackson.databind.JsonNode>(sent.single().value)["plays"].asInt() shouldBe 1
        (runCatching {restarted.enqueue(AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a"),position(1),revision("1"),0,authority,1006,"session-a")}
            .exceptionOrNull() as? AccountSyncException)?.code shouldBe "invalid"
    }

    val week=7*86_400_000L
    fun weekAuthority()=grant().let {it.copy(policy=it.policy.copy(expiresAt=java.time.OffsetDateTime.parse("1970-01-10T00:00:00Z")))}

    // An older journal loads, its expired records are detached,
    // and the edits queued behind them (and unrelated ones) are sent.
    "a legacy journal with chained expired records migrates on load" {
        val authority=weekAuthority();val storage=MemoryOfflineStorage();val sent=mutableListOf<String>()
        val name=mapper.writeValueAsString(listOf(scope.server,scope.environment,scope.account))
        storage.replace(name,"outbox",0,LEGACY_CHAINED_JOURNAL.toByteArray(),emptyMap(),emptySet()) shouldBe true
        // As if a helper with clear generations had kept this journal (without a sidecar the first
        // open drops every entry; see "entries from before the sidecar are dropped on the first open").
        storage.replace(name,"outbox-clear",0,"{\"version\":1,\"generations\":$ZERO_GENERATIONS,\"adopting\":[]}".toByteArray(),emptyMap(),emptySet()) shouldBe true
        val box=AccountSyncOutbox(scope,storage)
        val rows=box.pending(authority,week+2000)
        rows.size shouldBe 4
        rows.filter {it.state==AccountSyncState.EXPIRED}.all {it.predecessor==null} shouldBe true
        val light=rows.single {it.id=="59f8fe22-6ad7-4539-9ad8-075ad7c1c770"}
        light.predecessor shouldBe null;light.expectedRevision shouldBe revision("1")
        val unrelated=box.enqueue(AccountSyncTarget(AccountSyncTarget.Kind.playlist,"list-b"),mapOf("name" to "New","items" to emptyList<Any>()),revision("1"),0,authority,week+2001)
        box.flush({input,_->sent+=input.operationId;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{week+2002}) shouldBe 2
        sent shouldBe listOf("59f8fe22-6ad7-4539-9ad8-075ad7c1c770",unrelated)
        box.pending(authority,week+2003).map {it.state} shouldBe List(3) {AccountSyncState.EXPIRED}
    }

    // Discarding an expired record whose follower was since applied keeps
    // the follower's acknowledged value.
    "discarding an expired record keeps the newer acknowledged value" {
        val authority=weekAuthority();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        val visual=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual");val light=mapOf("value" to mapOf("theme" to "light"))
        val old=box.enqueue(visual,mapOf("value" to mapOf("theme" to "dark")),revision("1"),0,authority,1000)
        box.flush({_,_->throw AccountSyncTransportException("network")},{authority},{1001})
        box.enqueue(visual,light,null,0,authority,week-1000)
        box.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{week+1000})
        box.discard(old,authority,week+1001)
        val state=box.snapshot(visual,authority,week+1002)
        state?.revision shouldBe revision("2");state?.localValue shouldBe light;state?.hasLocalIntent shouldBe true
    }

    // A lapsed policy clears server values in every
    // state, including a conflict that has since expired; with keepUnsentEdits false it
    // removes the unsent edits too.
    "a lapsed policy clears server values in every state and can drop unsent edits" {
        val authority=weekAuthority();val account=OfflineAccountSession(scope,MemoryOfflineStorage(),accountId=sessionAccount)
        val visual=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
        account.sync.enqueue(visual,mapOf("value" to mapOf("theme" to "dark")),revision("1"),0,authority,1000)
        account.sync.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("2"),mapOf("value" to mapOf("theme" to "server")))},{authority},{1001})
        account.sync.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,week+500)
        account.sync.flush({_,_->throw AccountSyncTransportException("network")},{authority},{week+1000})
        var rows=account.sync.pending(authority,week+1001)
        rows.first().state shouldBe AccountSyncState.EXPIRED;(rows.first().remoteValue!=null) shouldBe true
        account.enforcePolicy(null,week+1002)
        rows=account.sync.pending(authority,week+1003)
        rows.size shouldBe 2;rows.first().remoteValue shouldBe null;rows.first().remoteRevision shouldBe null
        account.enforcePolicy(null,week+1004,keepUnsentEdits=false)
        account.sync.pending(authority,week+1005) shouldBe emptyList()
    }

    // An interrupted flush on file-backed storage returns its operation to
    // the queue instead of leaving it sending until the lease runs out.
    "an interrupted flush releases its operation through file storage" {
        val requests=AtomicInteger()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            exchange.requestBody.readBytes();requests.incrementAndGet();exchange.sendResponseHeaders(200,1000)
            try {repeat(250) {exchange.responseBody.write(32);exchange.responseBody.flush();Thread.sleep(20)}} catch(_: IOException) {} finally {runCatching {exchange.close()}}
        }
        server.start()
        val client=OkHttpClient.Builder().readTimeout(30,TimeUnit.SECONDS).build()
        val executor=Executors.newSingleThreadExecutor();val root=Files.createTempDirectory("velvet-outbox-interrupt").toFile()
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            val authority=grant();val box=AccountSyncOutbox(scope,FileOfflineStorage(root))
            val id=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,authority,1000)
            val flush=executor.submit<Int> {box.flush({mutation,cancellation->transport.apply(mutation,cancellation)},{authority},{1001})}
            waitFor {requests.get()==1}
            flush.cancel(true)
            executor.shutdown();executor.awaitTermination(5,TimeUnit.SECONDS) shouldBe true
            val row=AccountSyncOutbox(scope,FileOfflineStorage(root)).pending(authority,1002).single()
            row.id shouldBe id;row.state shouldBe AccountSyncState.PENDING;row.attempts shouldBe 1
        } finally {executor.shutdownNow();server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow();root.deleteRecursively()}
    }

    // The user's own applied write stays sealed through a lapsed
    // policy, so a failed read afterwards still finds it.
    "an applied value stays sealed through a lapsed policy" {
        val authority=weekAuthority();val account=OfflineAccountSession(scope,MemoryOfflineStorage(),accountId=sessionAccount)
        val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a")
        val canonical=mapOf("positionMs" to 100,"durationMs" to 1_000_000,"updatedAt" to "1970-01-01T00:00:01Z")
        account.sync.refresh(resume,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),canonical)},{authority},{1000})
        account.sync.enqueue(resume,position(500),null,0,authority,1001)
        account.sync.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1002})
        account.enforcePolicy(null,1003)
        (runCatching {account.sync.refresh(resume,{_,_->throw AccountSyncTransportException("network")},{authority},{1004})}.exceptionOrNull() as? AccountSyncTransportException)?.code shouldBe "network"
        val state=account.sync.snapshot(resume,authority,1005)
        state?.value shouldBe null;state?.needsRefresh shouldBe true // The server-read value was purged.
        state?.hasLocalIntent shouldBe true;state?.localValue shouldBe position(500);state?.revision shouldBe revision("2")
    }

    // Authority lost while the request is out returns the operation to the queue
    // instead of leaving it sending until its lease runs out.
    "authority lost during the request returns the operation to the queue" {
        val base=grant() // Expires at 60 s.
        for(change in listOf("expired","server storage off")) {
            val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val current=AtomicReference(base);val now=AtomicLong(1000)
            val id=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,base,1000)
            val outcome=runCatching {box.flush({_,_->
                if(change=="expired") now.set(60001) else current.set(base.copy(serverStorage=false))
                AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))
            },{current.get()},{now.get()})}
            if(change=="expired") (outcome.exceptionOrNull() as? AccountSyncException)?.code shouldBe "denied" else outcome.getOrNull() shouldBe 0
            val row=box.pending(base,1001).single()
            row.id shouldBe id;row.state shouldBe AccountSyncState.PENDING;row.attempts shouldBe 1
        }
    }

    // At the cap, a resume behind an in-flight operation keeps exactly one
    // successor, and newer positions replace it.
    "a resume keeps one successor behind an in-flight operation at the cap" {
        val authority=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val executor=Executors.newSingleThreadExecutor()
        try {
            val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a")
            val head=box.enqueue(resume,position(1000),revision("1"),0,authority,1000)
            for(index in 0 until 999) // Ten targets: the journal also keeps at most 500 observed targets.
                box.enqueue(AccountSyncTarget(AccountSyncTarget.Kind.scene_favorite,"scene-${index%10}",libraryId="library-a"),mapOf("favorite" to (index%2==0)),revision("1"),0,authority,1001)
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val flush=executor.submit<Int> {box.flush({_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS));AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1002},1)}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            box.enqueue(resume,position(2000),null,0,authority,1003)
            val newest=box.enqueue(resume,position(3000),null,0,authority,1004)
            var rows=box.pending(authority,1005)
            rows.size shouldBe 1001
            val positions=rows.filter {it.target.kind==AccountSyncTarget.Kind.resume}
            positions.map {it.id} shouldBe listOf(head,newest);positions.last().predecessor shouldBe head;positions.last().value?.get("positionMs") shouldBe 3000
            (runCatching {box.enqueue(AccountSyncTarget(AccountSyncTarget.Kind.scene_favorite,"scene-x",libraryId="library-a"),mapOf("favorite" to true),revision("1"),0,authority,1006)}
                .exceptionOrNull() as? AccountSyncException)?.code shouldBe "capacity"
            finish.countDown();flush.get(3,TimeUnit.SECONDS) shouldBe 1
            rows=box.pending(authority,1007)
            rows.size shouldBe 1000
            val successor=rows.single {it.id==newest};successor.predecessor shouldBe null;successor.expectedRevision shouldBe revision("2")
        } finally {executor.shutdownNow()}
    }

    // Final re-check finding 3: replacing a queued resume adds no entry, so the cap never
    // refuses it, even with the journal past 1000 after two in-flight heads got successors.
    "replacing a queued resume is never refused by the cap" {
        val authority=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val executor=Executors.newFixedThreadPool(2)
        try {
            val first=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a");val second=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-b",libraryId="library-a")
            box.enqueue(first,position(1000),revision("1"),0,authority,1000)
            box.enqueue(second,position(1000),revision("1"),0,authority,1000)
            val history=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a");val third=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-c",libraryId="library-a")
            box.enqueue(history,view(1,10),revision("1"),0,authority,1000)
            box.enqueue(third,position(1000),revision("1"),0,authority,1000)
            for(index in 0 until 996) // Ten targets: the journal also keeps at most 500 observed targets.
                box.enqueue(AccountSyncTarget(AccountSyncTarget.Kind.scene_favorite,"scene-${index%10}",libraryId="library-a"),mapOf("favorite" to (index%2==0)),revision("1"),0,authority,1001)
            // Two flushes, one per in-flight head: the first claims scene-a, the second scene-b.
            val started=listOf(CountDownLatch(1),CountDownLatch(1));val finish=listOf(CountDownLatch(1),CountDownLatch(1))
            val flushes=(0..1).map {index->
                val flush=executor.submit<Int> {box.flush({_,_->started[index].countDown();check(finish[index].await(10,TimeUnit.SECONDS));AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{1002},1)}
                started[index].await(3,TimeUnit.SECONDS) shouldBe true;flush
            }
            box.enqueue(first,position(2000),null,0,authority,1003)
            box.enqueue(second,position(2000),null,0,authority,1003)
            box.pending(authority,1004).size shouldBe 1002
            // Review A: above 1000, coalescing a queued history increment or another scene's queued
            // resume (tails that aren't in flight) adds nothing and is admitted.
            box.enqueue(history,view(1,20),null,0,authority,1004)
            val thirdNewest=box.enqueue(third,position(5000),null,0,authority,1004)
            val above=box.pending(authority,1004)
            above.size shouldBe 1002
            val views=above.filter {it.target.kind==AccountSyncTarget.Kind.history};views.size shouldBe 1
            (views.single().value?.get("plays") as Number).toInt() shouldBe 2 // The queued plays are kept.
            val thirds=above.filter {it.target.kind==AccountSyncTarget.Kind.resume && it.target.id=="scene-c"}
            thirds.map {it.id} shouldBe listOf(thirdNewest);thirds.single().value?.get("positionMs") shouldBe 5000
            finish[0].countDown();flushes[0].get(3,TimeUnit.SECONDS) shouldBe 1
            box.pending(authority,1005).size shouldBe 1001
            val newest=box.enqueue(first,position(3000),null,0,authority,1006)
            val rows=box.pending(authority,1007)
            rows.size shouldBe 1001
            val kept=rows.filter {it.target.kind==AccountSyncTarget.Kind.resume && it.target.id=="scene-a"}
            kept.map {it.id} shouldBe listOf(newest);kept.single().value?.get("positionMs") shouldBe 3000;kept.single().predecessor shouldBe null
            finish[1].countDown();flushes[1].get(3,TimeUnit.SECONDS) shouldBe 1
        } finally {executor.shutdownNow()}
    }

    // Review B: a refusal after the send is what the caller sees, even when releasing the
    // operation fails too; the release failure is kept as a suppressed exception.
    "a post-send refusal is thrown even when the release fails" {
        val base=grant();val storage=MemoryOfflineStorage();val failing=AtomicBoolean(false) // Expires at 60 s.
        val gated=object: OfflineDocumentStorage by storage {
            override fun replace(scope: String, collection: String, revision: Long, data: ByteArray, payloads: Map<String,ByteArray>, livePayloads: Set<String>): Boolean =
                if(failing.get()) throw OfflineStorageException("denied") else storage.replace(scope,collection,revision,data,payloads,livePayloads)
        }
        val box=AccountSyncOutbox(scope,gated);val now=AtomicLong(1000)
        box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,base,1000)
        val error=runCatching {box.flush({_,_->now.set(60001);failing.set(true);AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{base},{now.get()})}.exceptionOrNull()
        (error as? AccountSyncException)?.code shouldBe "denied"
        error!!.suppressed.any {it is OfflineStorageException} shouldBe true
    }

    // A counted playback session is remembered for exactly seven days.
    "playback session dedup ends at the seven-day boundary" {
        val authority=weekAuthority();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val sent=mutableListOf<AccountSyncMutation>()
        val history=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a")
        for((index,now) in listOf(1000L,1000+week-1,1000+week).withIndex()) {
            box.enqueue(history,view(1,index),if(index==0) revision("1") else null,0,authority,now,"session-a")
            box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{authority},{now})
        }
        sent.map {mapper.valueToTree<com.fasterxml.jackson.databind.JsonNode>(it.value)["plays"].asInt()} shouldBe listOf(1,0,1)
    }
    // Clear generations.
    val historyTarget=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-a")
    val playlistTarget=AccountSyncTarget(AccountSyncTarget.Kind.playlist,"list-a")
    val visualTarget=AccountSyncTarget(AccountSyncTarget.Kind.setting,"visual")
    fun storageName(scope: OfflineScope)=mapper.writeValueAsString(listOf(scope.server,scope.environment,scope.account))
    fun categoryMap(node: com.fasterxml.jackson.databind.JsonNode?): Map<AccountSyncCategory,Long> =
        node?.properties()?.mapNotNull { (key,value) -> AccountSyncCategory.fromKey(key)?.let { it to value.asLong() } }?.toMap() ?: emptyMap()
    fun failure(block: ()->Unit)=runCatching(block).exceptionOrNull().let { (it as? AccountSyncException)?.code ?: (it as? AccountSyncTransportException)?.code }
    fun plays(entry: AccountSyncEntry?)=(entry?.value?.get("plays") as? Number)?.toInt()
    /** The fixture's settle cases: a lower refusal pending, then a status read adopted with the epochs read before it
     * was sent (before the refusal, or after it). */
    fun runSettleCases(cases: com.fasterxml.jackson.databind.JsonNode) {
        (cases.size()>0) shouldBe true
        for((index,item) in cases.withIndex()) {
            val name=item["name"].asText();val refused=categoryMap(item["refused"])
            val box=AccountSyncOutbox(scope.copy(account="settle-$index"),MemoryOfflineStorage())
            box.adoptNow(categoryMap(item["held"]))
            val before=box.clearEpochs()
            Pair(name,box.adoptNow(refused,refused.keys.first()).lowerRefusals) shouldBe Pair(name,refused)
            val after=box.clearEpochs()
            box.adoptClearGenerations(categoryMap(item["status"]),epochs=if(item["statusSent"].asText()=="before") before else after)
            Pair(name,box.clearGenerations()) shouldBe Pair(name,categoryMap(item["result"]))
            Pair(name,box.pendingLowerRefusals().map { it.generation }) shouldBe Pair(name,item["pending"].map { it.asLong() })
        }
    }
    /** The fixture's forget cases, on a history target (the forgotten category) and a playlist edit (kept). */
    fun runForgetCases(cases: com.fasterxml.jackson.databind.JsonNode, auth: AccountSyncAuthority) {
        (cases.size()>0) shouldBe true
        val executor=Executors.newCachedThreadPool()
        try {
            for((index,item) in cases.withIndex()) {
                val name=item["name"].asText();val inFlight=item["inFlight"]?.takeUnless { it.isNull }?.asText()
                Pair(name,item["category"].asText()) shouldBe Pair(name,AccountSyncCategory.HISTORY.key)
                val held=categoryMap(item["held"]);val heldMap=held.mapKeys { it.key.key }
                val answer=categoryMap(item["answer"]).mapKeys { it.key.key }
                val box=AccountSyncOutbox(scope.copy(account="forget-$index"),MemoryOfflineStorage())
                box.adoptNow(held)
                val before=mapOf("server" to "before");val after=mapOf("server" to "after")
                box.refresh(historyTarget,{_,_->AccountSyncResult(heldMap,AccountSyncResult.Status.read,revision("1"),before)},{auth},{1000})
                val edit=box.enqueue(historyTarget,view(1,10),null,held.getValue(AccountSyncCategory.HISTORY),auth,1001,"session-a")
                val kept=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),held.getValue(AccountSyncCategory.PLAYLISTS),auth,1001)
                val started=CountDownLatch(1);val finish=CountDownLatch(1)
                val sending=if(inFlight=="send") executor.submit<Int> {
                    box.flush({_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS));AccountSyncResult(answer,AccountSyncResult.Status.applied,revision("2"))},{auth},{1002},maximum=1)
                } else null
                val reading=if(inFlight=="read") executor.submit<AccountSyncSnapshot?> {
                    box.refresh(historyTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS));AccountSyncResult(answer,AccountSyncResult.Status.read,revision("2"),after)},{auth},{1002})
                } else null
                if(sending!=null || reading!=null) Pair(name,started.await(3,TimeUnit.SECONDS)) shouldBe Pair(name,true)
                Pair(name,box.forgetClearGeneration(AccountSyncCategory.HISTORY).map { it.id }) shouldBe Pair(name,listOf(edit))
                // Learned again (and edited) before the request made earlier answers.
                val survivor=item["relearn"]?.let { relearn ->
                    Pair(name,box.adoptNow(categoryMap(relearn)).isEmpty) shouldBe Pair(name,true)
                    box.enqueue(historyTarget,view(1,15),null,categoryMap(relearn).getValue(AccountSyncCategory.HISTORY),auth,1002,"session-a")
                }
                finish.countDown()
                sending?.let { Pair(name,it.get(5,TimeUnit.SECONDS)) shouldBe Pair(name,0) } // The send's answer was not acknowledged.
                reading?.let { Pair(name,it.get(5,TimeUnit.SECONDS)?.value) shouldBe Pair(name,null) }
                if(inFlight=="readAfter") {
                    val answered=box.refresh(historyTarget,{_,_->AccountSyncResult(answer,AccountSyncResult.Status.read,revision("2"),after)},{auth},{1002})
                    Pair(name,answered?.value) shouldBe Pair(name,after)
                } else {
                    val state=box.snapshot(historyTarget,auth,1003)
                    Pair(name,state?.value) shouldBe Pair(name,null);Pair(name,state?.valueKnown) shouldBe Pair(name,false)
                }
                Pair(name,box.clearGenerations()) shouldBe Pair(name,categoryMap(item["afterForget"]))
                Pair(name,box.pending(auth,1003).map { it.id }.toSet()) shouldBe Pair(name,setOfNotNull(kept,survivor))
                Pair(name,box.clearEpochs().filterValues { it>0 }) shouldBe Pair(name,categoryMap(item["epochs"]))
                for(token in item["refusedTokens"]) {
                    Pair(name,failure {box.enqueue(historyTarget,view(1,20),null,token.asLong(),auth,1003)}) shouldBe Pair(name,"cleared")
                }
                val learned=categoryMap(item["learned"])
                if(learned.isNotEmpty()) Pair(name,box.adoptNow(learned).isEmpty) shouldBe Pair(name,true) // A first learn drops and changes nothing.
                Pair(name,box.clearGenerations()) shouldBe Pair(name,categoryMap(item["result"]))
                val queued=box.enqueue(historyTarget,view(1,20),null,item["enqueueAt"].asLong(),auth,1004,"session-a")
                val rows=box.pending(auth,1005)
                Pair(name,rows.map { it.id }.toSet()) shouldBe Pair(name,setOf(kept,queued))
                Pair(name,plays(rows.firstOrNull { it.id==queued })) shouldBe Pair(name,1) // The forgotten session counts again.
            }
        } finally {executor.shutdownNow()}
    }

    // The shared fixture (api/fixtures/clear-generation-cases.json): mapping, header, adoption and effects.
    "the shared clear-generation fixture" {
        val fixture=mapper.readTree(javaClass.getResourceAsStream("/clear-generation-cases.json"))
        fixture["header"].asText() shouldBe AccountSyncClearGenerations.HEADER
        fixture["maximum"].asLong() shouldBe AccountSyncClearGenerations.MAXIMUM
        fixture["categories"].map { it.asText() } shouldBe AccountSyncCategory.entries.map { it.key }
        for(item in fixture["operations"]) {
            val category=AccountSyncCategory.ofOperation(item["operationId"].asText(),item["kind"]?.asText(),item["action"]?.asText(),item["operation"]?.asText())
            Pair(item.toString(),category?.key) shouldBe Pair(item.toString(),item["category"].takeUnless { it.isNull }?.asText())
        }
        for(item in fixture["syncTargets"]) {
            val target=AccountSyncTarget(AccountSyncTarget.Kind.entries.single { it.value==item["kind"].asText() },"x",
                entityKind=item["entityKind"]?.let { kind -> AccountSyncTarget.EntityKind.entries.single { it.value==kind.asText() } })
            Pair(item.toString(),AccountSyncCategory.of(target)?.key) shouldBe Pair(item.toString(),item["category"].asText())
        }
        AccountSyncCategory.of(AccountSyncTarget(AccountSyncTarget.Kind.entity_favorite,"x")) shouldBe null
        for(item in fixture["clears"]) {
            AccountSyncCategory.ofOperation(item["operationId"].asText(),item["kind"]?.asText(),item["action"]?.asText(),item["operation"]?.asText()) shouldBe null
            item["bumps"].all { AccountSyncCategory.fromKey(it.asText())!=null } shouldBe true
        }
        for(item in fixture["parse"]) {
            val parsed=AccountSyncClearGenerations.parse(item["header"].asText())
            Pair(item["name"].asText(),parsed) shouldBe Pair(item["name"].asText(),if(item["valid"].asBoolean()) categoryMap(item["generations"]) else null)
        }
        for(item in fixture["serialize"]) {
            AccountSyncClearGenerations.serialize(categoryMap(item["generations"])) shouldBe item["header"].asText()
            AccountSyncClearGenerations.parse(item["header"].asText()) shouldBe categoryMap(item["generations"])
        }
        val auth=grant()
        for((index,item) in fixture["adopt"].withIndex()) {
            val name=item["name"].asText();val held=categoryMap(item["held"]);val learned=categoryMap(item["learned"])
            val refused=if(item["source"].asText()=="refusal") AccountSyncCategory.fromKey(item["category"].asText()) else null
            val changed=item["changed"].map { it.asText() }
            val pure=AccountSyncClearGenerations.adopt(held,learned,refused)
            Pair(name,pure.generations) shouldBe Pair(name,categoryMap(item["result"]));Pair(name,pure.changed.map { it.key }) shouldBe Pair(name,changed)
            Pair(name,pure.lowerRefusals) shouldBe Pair(name,categoryMap(item["lowerRefusals"]))
            // The journal adopts the same way, and drops exactly the changed categories' edits.
            val box=AccountSyncOutbox(scope.copy(account="adopt-$index"),MemoryOfflineStorage())
            box.adoptNow(held).isEmpty shouldBe true
            held[AccountSyncCategory.HISTORY]?.let { box.enqueue(historyTarget,view(1,10),revision("1"),it,auth,1000) }
            val adoption=box.adoptNow(learned,refused)
            Pair(name,AccountSyncCategory.entries.filter { it in adoption.changes }.map { it.key }) shouldBe Pair(name,changed)
            Pair(name,box.clearGenerations()) shouldBe Pair(name,categoryMap(item["result"]))
            Pair(name,adoption.dropped.size) shouldBe Pair(name,if(AccountSyncCategory.HISTORY in held && "history" in changed) 1 else 0)
            Pair(name,adoption.lowerRefusals) shouldBe Pair(name,categoryMap(item["lowerRefusals"]))
            item["epochs"]?.let { Pair(name,box.clearEpochs().filterValues { it>0 }) shouldBe Pair(name,categoryMap(it)) }
            // A lower refusal is applied only by a confirmed compare-and-set against the generation held.
            for((step,confirm) in (item["confirm"]?.toList() ?: emptyList()).withIndex()) {
                val label="$name: ${confirm["name"].asText()}";val category=requireNotNull(refused)
                val journal=AccountSyncOutbox(scope.copy(account="confirm-$index-$step"),MemoryOfflineStorage())
                journal.adoptNow(held)
                journal.enqueue(historyTarget,view(1,10),revision("1"),held.getValue(AccountSyncCategory.HISTORY),auth,1000)
                val refusal=journal.adoptNow(learned,refused)
                Pair(label,refusal.lowerRefusals) shouldBe Pair(label,categoryMap(item["lowerRefusals"]));Pair(label,refusal.dropped) shouldBe Pair(label,emptyList<AccountSyncEntry>())
                confirm["meanwhile"]?.let { journal.adoptNow(categoryMap(it)) }
                confirm["meanwhileRefused"]?.let { journal.adoptNow(categoryMap(it),category) }
                confirm["settledMeanwhile"]?.let { journal.adoptNow(categoryMap(it)) }
                if(confirm["forgetMeanwhile"]?.asBoolean()==true) {journal.forgetClearGeneration(category);journal.adoptNow(categoryMap(confirm["relearn"]))}
                if(confirm["invalid"]?.asBoolean()==true)
                    Pair(label,failure {journal.adoptConfirmedLowerGeneration(category,confirm["generation"].asLong(),confirm["expectedHeld"].asLong(),confirm["expectedEpoch"].asLong())}) shouldBe Pair(label,"invalid")
                else Pair(label,journal.adoptConfirmedLowerGeneration(category,confirm["generation"].asLong(),confirm["expectedHeld"].asLong(),confirm["expectedEpoch"].asLong())) shouldBe Pair(label,confirm["lowers"].asBoolean())
                Pair(label,journal.clearGenerations()) shouldBe Pair(label,categoryMap(confirm["result"]))
                Pair(label,journal.clearEpochs().filterValues { it>0 }) shouldBe Pair(label,categoryMap(confirm["epochs"]))
                // The edit made under the held generation is gone when the lowering or a newer clear dropped it.
                val gone=confirm["lowers"].asBoolean() || confirm["meanwhile"]!=null || confirm["forgetMeanwhile"]!=null
                Pair(label,journal.pending(auth,1001).size) shouldBe Pair(label,if(gone) 0 else 1)
                Pair(label,journal.pendingLowerRefusals().map { it.generation }) shouldBe Pair(label,confirm["pending"]?.map { it.asLong() } ?: emptyList())
            }
        }
        for((index,item) in fixture["effects"]["cases"].withIndex()) {
            val changed=item["changed"].mapNotNull { AccountSyncCategory.fromKey(it.asText()) }.toSet()
            val storage=ClearScriptStorage();val account=scope.copy(account="effects-$index");val box=AccountSyncOutbox(account,storage)
            box.adoptNow(AccountSyncCategory.entries.associateWith { 0L })
            val targets=listOf(AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a"),favorite,
                AccountSyncTarget(AccountSyncTarget.Kind.entity_favorite,"performer-a",entityKind=AccountSyncTarget.EntityKind.performers),
                AccountSyncTarget(AccountSyncTarget.Kind.entity_favorite,"studio-a",entityKind=AccountSyncTarget.EntityKind.studios),
                AccountSyncTarget(AccountSyncTarget.Kind.entity_favorite,"tag-a",entityKind=AccountSyncTarget.EntityKind.tags),playlistTarget,historyTarget,visualTarget)
            for(target in targets) {
                box.refresh(target,{_,_->AccountSyncResult(ZERO_MAP,AccountSyncResult.Status.read,revision("1"),mapOf("server" to target.id))},{auth},{1000})
                val history=target.kind==AccountSyncTarget.Kind.history
                box.enqueue(target,if(history) view(1,10) else mapOf("local" to true),null,0,auth,1001,if(history) "session-a" else null)
            }
            // Entries in every state: pending, conflict, expired, sending (claimed, its request out) and blocked.
            val states=listOf("pending","conflict","expired","sending","blocked")
            rewriteJournal(storage,storageName(account)) { document ->
                for((index,entry) in document["entries"].withIndex()) {
                    val node=entry as com.fasterxml.jackson.databind.node.ObjectNode;val state=states[index%states.size];node.put("state",state)
                    when(state) {
                        "conflict" -> {node.put("remoteRevision",revision("3"));node.set<com.fasterxml.jackson.databind.JsonNode>("remoteValue",mapper.createObjectNode().put("server","conflict"))}
                        "sending" -> {node.put("leaseOwner",UUID.randomUUID().toString());node.put("leaseUntil",1_000_000_000L);node.put("attempts",1)}
                        "blocked" -> node.put("failure","invalid")
                    }
                }
            }
            val constructed=box.pending(auth,1001)
            constructed.map { it.state.value }.toSet() shouldBe states.toSet()
            val stateOf=constructed.associate { it.id to it.state }
            val adoption=box.adoptNow(changed.associateWith { 1L })
            val drops=item["dropsQueuedEditsOf"].map { it.asText() }.toSet()
            Pair(item.toString(),adoption.dropped.map { it.id }.toSet()) shouldBe Pair(item.toString(),constructed.filter { AccountSyncCategory.of(it.target)?.key in drops }.map { it.id }.toSet())
            Pair(item.toString(),adoption.dropped.mapNotNull { AccountSyncCategory.of(it.target)?.key }.toSet()) shouldBe Pair(item.toString(),drops)
            val remaining=box.pending(auth,1002)
            remaining.mapNotNull { AccountSyncCategory.of(it.target)?.key }.toSet() shouldBe targets.mapNotNull { AccountSyncCategory.of(it)?.key }.toSet()-drops
            remaining.all { it.state==stateOf[it.id] } shouldBe true // Another category's entry changed state.
            val copies=item["dropsServerCopiesOf"].map { it.asText() }.toSet()
            for(target in targets) {
                val state=box.snapshot(target,auth,1003);val category=requireNotNull(AccountSyncCategory.of(target)).key
                Pair(category,state?.valueKnown) shouldBe Pair(category,category !in copies)
                Pair(category,state?.value==null) shouldBe Pair(category,category in copies)
            }
            val counted=storage.json(storageName(account),"outbox")?.get("countedSessions")?.size() ?: 0
            Pair(item.toString(),counted) shouldBe Pair(item.toString(),if(item["dropsCountedSessions"].asBoolean()) 0 else 1)
        }
        runForgetCases(fixture["forget"]["cases"],auth)
        runSettleCases(fixture["settle"]["cases"])
        for(item in fixture["beforeWriting"]) {
            val held=categoryMap(item["held"]);val category=requireNotNull(AccountSyncCategory.fromKey(item["category"].asText()))
            (category in held) shouldBe item["canWrite"].asBoolean()
            item["sends"]?.let { held[category] shouldBe it.asLong() }
        }
    }

    // One journal write per operation: an adoption whose write fails changes nothing (no half-made state remains
    // for a later open to finish), and the retry makes it whole.
    "a failed adoption write changes nothing" {
        val auth=grant();val storage=ClearScriptStorage();val name=storageName(scope)
        val box=AccountSyncOutbox(scope,storage)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 4L))
        val history=box.enqueue(historyTarget,view(1,10),revision("1"),2,auth,1000,"session-a")
        val kept=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),4,auth,1000)
        storage.failNextOutboxReplace()
        (runCatching {box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 3L))}.isFailure) shouldBe true
        val restarted=AccountSyncOutbox(scope,storage)
        restarted.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 4L)
        restarted.pending(auth,1001).map { it.id }.toSet() shouldBe setOf(history,kept)
        storage.json(name,"outbox")?.get("countedSessions")?.size() shouldBe 1
        restarted.adoptNow(mapOf(AccountSyncCategory.HISTORY to 3L)).dropped.map { it.id } shouldBe listOf(history)
        restarted.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 3L,AccountSyncCategory.PLAYLISTS to 4L)
        restarted.pending(auth,1002).map { it.id } shouldBe listOf(kept)
        failure {restarted.enqueue(historyTarget,view(1,20),null,2,auth,1003)} shouldBe "cleared"
        val again=restarted.enqueue(historyTarget,view(1,20),null,3,auth,1003,"session-a")
        plays(restarted.pending(auth,1004).firstOrNull { it.id==again }) shouldBe 1 // The cleared session counts again.
        storage.raw(name,"outbox-clear") shouldBe null // A version 2 journal wrote a sidecar.
    }

    // Migration: a version 1 journal written before clear generations, with no sidecar: its entries carry no
    // generation, so the fold into version 2 drops them; observed revisions stay.
    "a version 1 journal without a sidecar is folded and its entries dropped" {
        val auth=weekAuthority();val storage=ClearScriptStorage();val name=storageName(scope)
        storage.replace(name,"outbox",0,LEGACY_CHAINED_JOURNAL.toByteArray(),emptyMap(),emptySet()) shouldBe true
        val box=AccountSyncOutbox(scope,storage)
        box.pending(auth,week+2000) shouldBe emptyList()
        storage.json(name,"outbox")?.get("version")?.asInt() shouldBe 3
        box.clearGenerations() shouldBe emptyMap<AccountSyncCategory,Long>()
        storage.raw(name,"outbox-clear") shouldBe null
        // The observed revisions stay, so the next edit still knows what it was made against.
        val observed=box.snapshot(playlistTarget,auth,week+2001);observed?.revision shouldBe revision("2");observed?.valueKnown shouldBe false
        box.enqueue(playlistTarget,mapOf("name" to "New"),null,0,auth,week+2002)
        box.pending(auth,week+2003).size shouldBe 1
    }

    // Enqueue: the token is checked inside the journal mutation, then the admission, immediately before
    // the append; a storage retry runs both again. The races are real: a second outbox on the same
    // storage (as another process would be) acts while this one is stopped.
    "enqueue checks the token and the admission inside the mutation" {
        val auth=grant();val shared=MemoryOfflineStorage();val probe=AdmissionProbe();val paused=InterleavingStorage(shared)
        val box=AccountSyncOutbox(scope,paused);val other=AccountSyncOutbox(scope,shared);val executor=Executors.newFixedThreadPool(2)
        try {
            // A category the journal does not hold adopts the token.
            val first=box.enqueue(historyTarget,view(1,10),revision("1"),7,auth,1000,admission=probe::admit)
            box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 7L
            probe.requests.last() shouldBe AccountSyncAdmissionRequest(AccountSyncAdmissionRequest.Phase.ENQUEUE,historyTarget,AccountSyncCategory.HISTORY,first,7)
            // Any other token is refused, lower or higher.
            for(token in listOf(6L,8L)) failure {box.enqueue(historyTarget,view(1,10),null,token,auth,1001)} shouldBe "cleared"
            // A refusing admission queues nothing.
            probe.refuse(AccountSyncAdmissionRequest.Phase.ENQUEUE,AccountSyncCategory.HISTORY)
            failure {box.enqueue(historyTarget,view(1,10),null,7,auth,1001,admission=probe::admit)} shouldBe "refused"
            box.pending(auth,1002).let { it.map { row -> row.id } shouldBe listOf(first);(it.single().value?.get("plays") as Number).toInt() shouldBe 1 }
            probe.allow()
            // Another helper writes the journal between this enqueue's read and its write: the retry asks
            // the admission again.
            val before=probe.requests.size
            paused.pauseBeforeReplace("outbox")
            val racing=executor.submit<String> {box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),0,auth,1003,admission=probe::admit)}
            paused.awaitPaused()
            other.enqueue(visualTarget,mapOf("value" to emptyMap<String,Any>()),revision("1"),0,auth,1003)
            paused.resume();racing.get(5,TimeUnit.SECONDS)
            (probe.requests.size-before) shouldBe 2
            // Another helper adopts a clear between this enqueue's read and its write: the retry sees it.
            paused.pauseBeforeReplace("outbox")
            val raced=executor.submit<String> {box.enqueue(historyTarget,view(1,10),null,7,auth,1004,admission=probe::admit)}
            paused.awaitPaused()
            other.adoptNow(mapOf(AccountSyncCategory.HISTORY to 8L)).dropped.map { it.id } shouldBe listOf(first)
            paused.resume()
            (runCatching {raced.get(5,TimeUnit.SECONDS)}.exceptionOrNull()?.cause as? AccountSyncException)?.code shouldBe "cleared"
            other.pending(auth,1006).map { it.target.kind }.toSet() shouldBe setOf(AccountSyncTarget.Kind.playlist,AccountSyncTarget.Kind.setting)
        } finally {executor.shutdownNow()}
    }

    // Claim: one journal write that skips claims the app refuses and records the category's generation. Another
    // helper adopts settings while this flush's claim is between its journal read and its write: the claim's
    // compare-and-set fails, and its retry sees the adoption (the settings edit is gone).
    "the claim skips refused claims and sees an adoption made meanwhile" {
        val auth=grant();val shared=MemoryOfflineStorage();val probe=AdmissionProbe();val sent=java.util.Collections.synchronizedList(mutableListOf<AccountSyncMutation>())
        val paused=InterleavingStorage(shared);val executor=Executors.newFixedThreadPool(2)
        val box=AccountSyncOutbox(scope,paused);val other=AccountSyncOutbox(scope,shared)
        try {
            box.adoptNow(mapOf(AccountSyncCategory.SETTINGS to 1L,AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 4L))
            val visual=box.enqueue(visualTarget,mapOf("value" to emptyMap<String,Any>()),revision("1"),1,auth,1000)
            val history=box.enqueue(historyTarget,view(1,10),revision("1"),2,auth,1000)
            val playlist=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),4,auth,1000)
            probe.refuse(AccountSyncAdmissionRequest.Phase.CLAIM,AccountSyncCategory.HISTORY)
            paused.pauseBeforeReplace("outbox") // The claim's journal write.
            val flush=executor.submit<Int> {box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{auth},{1001},admission=probe::admit)}
            paused.awaitPaused()
            other.adoptNow(mapOf(AccountSyncCategory.SETTINGS to 2L)).let { it.changes shouldBe mapOf(AccountSyncCategory.SETTINGS to 2L);it.dropped.map { e -> e.id } shouldBe listOf(visual) }
            paused.resume()
            flush.get(5,TimeUnit.SECONDS) shouldBe 1
            sent.map { it.operationId } shouldBe listOf(playlist);sent.map { it.clearGeneration } shouldBe listOf(4L)
            probe.requests.filter { it.phase==AccountSyncAdmissionRequest.Phase.CLAIM }.first { it.category==AccountSyncCategory.HISTORY }.clearGeneration shouldBe 2L
            probe.requests.filter { it.phase==AccountSyncAdmissionRequest.Phase.SEND }.map { it.operationId } shouldBe listOf(playlist)
            val row=box.pending(auth,1002).single() // The settings adoption dropped its edit; the refused claim stays.
            row.id shouldBe history;row.state shouldBe AccountSyncState.PENDING;row.attempts shouldBe 0;row.nextAttemptAt shouldBe 1000L
            probe.allow()
            box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{auth},{1003},admission=probe::admit)
            sent.map { it.operationId } shouldBe listOf(playlist,history);sent.map { it.clearGeneration } shouldBe listOf(4L,2L)
        } finally {executor.shutdownNow()}
    }

    // The account refusal is kept in the journal: an adoption that drops the refused entry doesn't lift
    // it, nor does a restart; resume does.
    "an account refusal survives an adoption that drops the refused entry" {
        val auth=grant();val storage=MemoryOfflineStorage();val sent=mutableListOf<AccountSyncMutation>()
        val box=AccountSyncOutbox(scope,storage)
        box.enqueue(historyTarget,view(1,10),revision("1"),0,auth,1000)
        val playlist=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),0,auth,1000)
        val transport: (AccountSyncMutation,AccountSyncCancellation)->AccountSyncResult={input,_->
            if(input.target.kind==AccountSyncTarget.Kind.history) throw AccountSyncTransportException(ACCOUNT_MISMATCH_CODE)
            sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))
        }
        fun flushed(outbox: AccountSyncOutbox, now: Long)=failure {outbox.flush(transport,{auth},{now})}
        flushed(box,1001) shouldBe ACCOUNT_MISMATCH_CODE
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 1L)).dropped.map { it.target.kind } shouldBe listOf(AccountSyncTarget.Kind.history)
        box.pending(auth,1002).let { it.map { row -> row.id } shouldBe listOf(playlist);it.none { row -> row.failure==ACCOUNT_MISMATCH_CODE } shouldBe true }
        flushed(box,1003) shouldBe ACCOUNT_MISMATCH_CODE
        val restarted=AccountSyncOutbox(scope,storage)
        flushed(restarted,1004) shouldBe ACCOUNT_MISMATCH_CODE
        sent shouldBe emptyList() // A suspended outbox sent.
        restarted.resume(auth,1005)
        flushed(restarted,1006) shouldBe null
        sent.map { it.operationId } shouldBe listOf(playlist)
    }

    // A refusal that names the generation the journal holds changes nothing, but the refused write is
    // still dropped (unlinked: the edit queued behind it takes its expected revision).
    "a refusal naming the held generation still drops the refused write" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val cleared=mutableListOf<Pair<Map<AccountSyncCategory,Long>,List<AccountSyncEntry>>>()
        box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 4L))
        val first=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),4,auth,1000)
        val second=box.enqueue(playlistTarget,mapOf("name" to "B"),null,4,auth,1000)
        box.flush({_,_->throw AccountSyncTransportException("cleared",cleared=AccountSyncCleared(AccountSyncCategory.PLAYLISTS,mapOf(AccountSyncCategory.PLAYLISTS to 4L)))},
            {auth},{1001},1,onCleared={changes,dropped->cleared+=changes to dropped}) shouldBe 0
        cleared.size shouldBe 1;cleared.single().first shouldBe emptyMap();cleared.single().second.map { it.id } shouldBe listOf(first)
        val row=box.pending(auth,1002).single()
        row.id shouldBe second;row.predecessor shouldBe null;row.expectedRevision shouldBe revision("1")
        box.clearGenerations()[AccountSyncCategory.PLAYLISTS] shouldBe 4L
    }

    // An Authenticator's follow-up runs the gate again. One that builds a fresh Request loses the tag and
    // is refused; one the admission refuses is refused. Either way the first request already went out, so
    // the refusal is not withheld: the operation keeps its attempt and waits out a backoff, as a network
    // failure. A follow-up that keeps the tag and is admitted goes out.
    "an authenticator's follow-up is gated, and a refusal after a request went out is an uncertain send" {
        val requests=AtomicInteger();val unauthorized=AtomicInteger()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            exchange.requestBody.readBytes();requests.incrementAndGet()
            if(unauthorized.getAndDecrement()>0) {exchange.responseHeaders.add("WWW-Authenticate","Bearer");exchange.sendResponseHeaders(401,-1);exchange.close();return@createContext}
            val bytes="{\"clearGenerations\":$ZERO_GENERATIONS,\"status\":\"applied\",\"revision\":\"${revision("2")}\"}".toByteArray()
            exchange.sendResponseHeaders(200,bytes.size.toLong());exchange.responseBody.use {it.write(bytes)}
        }
        server.start()
        try {
            for(variant in listOf("fresh request","refused follow-up","kept tag")) {
                requests.set(0);unauthorized.set(1)
                val probe=AdmissionProbe()
                val authenticator=okhttp3.Authenticator { _, response ->
                    if(response.priorResponse!=null) null else when(variant) {
                        "fresh request" -> okhttp3.Request.Builder().url(response.request.url).post(requireNotNull(response.request.body))
                            .headers(response.request.headers).header("Authorization","Bearer refreshed").build()
                        else -> {
                            if(variant=="refused follow-up") probe.refuse(AccountSyncAdmissionRequest.Phase.SEND,AccountSyncCategory.SCENE_FAVORITES)
                            response.request.newBuilder().header("Authorization","Bearer refreshed").build()
                        }
                    }
                }
                val client=OkHttpClient.Builder().authenticator(authenticator).build()
                try {
                    val origin="http://127.0.0.1:${server.address.port}"
                    val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
                    val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
                    val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
                    val id=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,auth,1000)
                    val applied=box.flush({m,c->transport.apply(m,c)},{auth},{1001},admission=probe::admit)
                    if(variant=="kept tag") {Pair(variant,applied) shouldBe Pair(variant,1);requests.get() shouldBe 2}
                    else {
                        Pair(variant,applied) shouldBe Pair(variant,0);Pair(variant,requests.get()) shouldBe Pair(variant,1)
                        box.pending(auth,1002).single().let {
                            it.id shouldBe id;it.state shouldBe AccountSyncState.PENDING;it.attempts shouldBe 1
                            Pair(variant,it.failure) shouldBe Pair(variant,"network");(it.nextAttemptAt>1001) shouldBe true
                        }
                    }
                } finally {client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
            }
        } finally {server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow()}
    }

    // The send gate runs after authorization, immediately before the request goes on the wire: an
    // OkHttp network interceptor (behind an application interceptor that holds, as a token refresh
    // would) and, for another client, the check before call.enqueue (behind a held token provider).
    // A refusal is withheld: no request, the operation back in the queue unsent with no backoff.
    "the send gate runs after authorization and withholds without a request" {
        val bodies=LinkedBlockingQueue<com.fasterxml.jackson.databind.JsonNode>()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            bodies.add(mapper.readTree(exchange.requestBody))
            val bytes="{\"clearGenerations\":$ZERO_GENERATIONS,\"status\":\"applied\",\"revision\":\"${revision("2")}\"}".toByteArray()
            exchange.sendResponseHeaders(200,bytes.size.toLong());exchange.responseBody.use {it.write(bytes)}
        }
        server.start()
        val hold=AuthorizationHold()
        val client=OkHttpClient.Builder().addInterceptor { chain -> hold.await();chain.proceed(chain.request()) }.build()
        val executor=Executors.newSingleThreadExecutor()
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            val auth=grant();val probe=AdmissionProbe();val storage=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,storage)
            val first=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),0,auth,1000)
            // The app refuses the send while authorization is held.
            var flush=executor.submit<Int> {box.flush({m,c->transport.apply(m,c)},{auth},{1001},admission=probe::admit)}
            waitFor {hold.entered.get()==1}
            probe.refuse(AccountSyncAdmissionRequest.Phase.SEND,AccountSyncCategory.SCENE_FAVORITES)
            hold.release()
            flush.get(5,TimeUnit.SECONDS) shouldBe 0
            bodies.isEmpty() shouldBe true // A withheld mutation reached Core.
            box.pending(auth,1002).single().let {
                it.id shouldBe first;it.state shouldBe AccountSyncState.PENDING;it.attempts shouldBe 0;it.nextAttemptAt shouldBe 1000L;it.failure shouldBe null
            }
            // Admitted again, it is sent at once (no backoff), with its generation.
            probe.allow()
            box.flush({m,c->transport.apply(m,c)},{auth},{1002},admission=probe::admit) shouldBe 1
            bodies.poll(3,TimeUnit.SECONDS)?.get("clearGeneration")?.asLong() shouldBe 0L
            // A clear adopted while authorization is held changes the generation: nothing is sent and the
            // edit is gone.
            val second=box.enqueue(favorite,mapOf("favorite" to false),null,0,auth,1003)
            hold.arm()
            flush=executor.submit<Int> {box.flush({m,c->transport.apply(m,c)},{auth},{1004})}
            waitFor {hold.entered.get()==3}
            val adoption=box.adoptNow(mapOf(AccountSyncCategory.SCENE_FAVORITES to 1L))
            adoption.changes shouldBe mapOf(AccountSyncCategory.SCENE_FAVORITES to 1L);adoption.dropped.map { it.id } shouldBe listOf(second)
            hold.release()
            flush.get(5,TimeUnit.SECONDS) shouldBe 0
            bodies.isEmpty() shouldBe true // A mutation of a cleared generation reached Core.
            box.pending(auth,1005) shouldBe emptyList()
            // Another helper on the same storage (a second outbox, as another process would be) adopts a
            // clear while authorization is held. This outbox's own view never saw it; the gate reads the
            // shared sidecar, so nothing is sent.
            val otherHelper=AccountSyncOutbox(scope,storage)
            val third=box.enqueue(favorite,mapOf("favorite" to true),null,1,auth,1005)
            hold.arm()
            flush=executor.submit<Int> {box.flush({m,c->transport.apply(m,c)},{auth},{1005})}
            waitFor {hold.entered.get()==4}
            otherHelper.adoptNow(mapOf(AccountSyncCategory.SCENE_FAVORITES to 2L)).dropped.map { it.id } shouldBe listOf(third)
            hold.release()
            flush.get(5,TimeUnit.SECONDS) shouldBe 0
            bodies.isEmpty() shouldBe true // A mutation cleared by another helper reached Core.
            box.pending(auth,1005) shouldBe emptyList()
            // A client other than OkHttp: the check runs after the (held) token, before call.enqueue.
            val tokenHold=AuthorizationHold();val plain=OkHttpClient()
            val other=DefaultApi(origin,plain);other.accessTokenProvider={tokenHold.await();"synthetic-fixture"}
            val factory=object: okhttp3.Call.Factory { override fun newCall(request: okhttp3.Request)=plain.newCall(request) }
            val wrapped=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),other,factory)
            box.enqueue(favorite,mapOf("favorite" to true),null,2,auth,1006)
            flush=executor.submit<Int> {box.flush({m,c->wrapped.apply(m,c)},{auth},{1007},admission=probe::admit)}
            waitFor {tokenHold.entered.get()==1}
            probe.refuse(AccountSyncAdmissionRequest.Phase.SEND,AccountSyncCategory.SCENE_FAVORITES)
            tokenHold.release()
            flush.get(5,TimeUnit.SECONDS) shouldBe 0
            bodies.isEmpty() shouldBe true
            box.pending(auth,1008).single().let { it.attempts shouldBe 0;it.nextAttemptAt shouldBe 1006L }
            // The flush checks the gate itself before calling a transport, which then never runs.
            box.flush({_,_->throw AssertionError("A refused send reached the transport")},{auth},{1009},admission=probe::admit) shouldBe 0
            // The decisive check for a client other than OkHttp is immediately before call.enqueue, after
            // newCall: a refusal while newCall is still running sends nothing.
            val newCallEntered=CountDownLatch(1);val newCallRelease=CountDownLatch(1)
            val blocking=object: okhttp3.Call.Factory { override fun newCall(request: okhttp3.Request): okhttp3.Call {
                newCallEntered.countDown();check(newCallRelease.await(5,TimeUnit.SECONDS));return plain.newCall(request) } }
            val quick=DefaultApi(origin,plain);quick.accessTokenProvider={"synthetic-fixture"}
            val slow=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),quick,blocking)
            probe.allow()
            flush=executor.submit<Int> {box.flush({m,c->slow.apply(m,c)},{auth},{1010},admission=probe::admit)}
            newCallEntered.await(3,TimeUnit.SECONDS) shouldBe true
            probe.refuse(AccountSyncAdmissionRequest.Phase.SEND,AccountSyncCategory.SCENE_FAVORITES)
            newCallRelease.countDown()
            flush.get(5,TimeUnit.SECONDS) shouldBe 0
            bodies.isEmpty() shouldBe true // A refusal during newCall reached Core.
            box.pending(auth,1011).single().let { it.attempts shouldBe 0;it.nextAttemptAt shouldBe 1006L;it.failure shouldBe null }
            plain.dispatcher.executorService.shutdownNow()
        } finally {executor.shutdownNow();server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    // A 409 user_data_erased names the refused category and the account's generations: the refused
    // greater values are adopted (and categories not held yet learned), a lower value of the refused
    // category is only reported, and only the refused writes and the changed categories' edits go.
    "a user_data_erased refusal adopts greater generations and reports a lower one" {
        val bodies=LinkedBlockingQueue<com.fasterxml.jackson.databind.JsonNode>();val erasing=AtomicReference<String?>(null)
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            val body=mapper.readTree(exchange.requestBody);bodies.add(body)
            val details=erasing.get()
            val (status,answer)=if(details!=null && body["target"]["kind"].asText()=="history")
                409 to "{\"error\":{\"code\":\"user_data_erased\",\"requestId\":\"r\",\"message\":\"erased\",\"details\":$details}}"
            else 200 to "{\"clearGenerations\":$ZERO_GENERATIONS,\"status\":\"applied\",\"revision\":\"${revision("2")}\"}"
            val bytes=answer.toByteArray();exchange.sendResponseHeaders(status,bytes.size.toLong());exchange.responseBody.use {it.write(bytes)}
        }
        server.start()
        val client=OkHttpClient()
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            val refusal="{\"category\":\"history\",\"clearGenerations\":{\"resume\":0,\"scene_favorites\":0,\"entity_favorites.performers\":0,\"entity_favorites.studios\":0,\"entity_favorites.tags\":0,\"playlists\":0,\"history\":0,\"settings\":7,\"recommendation_feedback\":0,\"release_following\":0,\"future\":3}}"
            erasing.set(refusal)
            val error=runCatching {transport.apply(AccountSyncMutation(target=historyTarget,clearGeneration=5,operationId=UUID.randomUUID().toString(),expectedRevision=revision("1"),value=null),AccountSyncCancellation())}
                .exceptionOrNull() as AccountSyncTransportException
            error.code shouldBe "cleared";error.cleared?.category shouldBe AccountSyncCategory.HISTORY
            error.cleared?.generations?.get(AccountSyncCategory.HISTORY) shouldBe 0L;error.cleared?.generations?.get(AccountSyncCategory.SETTINGS) shouldBe 7L;error.cleared?.generations?.size shouldBe 10
            for(malformed in listOf("{\"category\":\"playback\",\"clearGenerations\":{\"history\":0}}","{\"category\":\"history\"}","{\"category\":\"history\",\"clearGenerations\":{\"history\":-1}}","{\"category\":\"history\",\"clearGenerations\":{\"history\":1.5}}")) {
                erasing.set(malformed)
                Pair(malformed,failure {transport.apply(AccountSyncMutation(target=historyTarget,clearGeneration=5,operationId=UUID.randomUUID().toString(),expectedRevision=revision("1"),value=null),AccountSyncCancellation())}) shouldBe Pair(malformed,"invalid")
            }
            bodies.clear()

            val auth=grant();val cleared=mutableListOf<Pair<Map<AccountSyncCategory,Long>,List<AccountSyncEntry>>>()
            val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.RESUME to 3L,AccountSyncCategory.PLAYLISTS to 0L))
            val resume=AccountSyncTarget(AccountSyncTarget.Kind.resume,"scene-a",libraryId="library-a");val otherHistory=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
            val refused=box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
            val queued=box.enqueue(otherHistory,view(1,10),revision("1"),5,auth,1000)
            box.enqueue(resume,position(10),revision("1"),3,auth,1000)
            box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),0,auth,1000)
            erasing.set(refusal)
            val lower=mutableListOf<Map<AccountSyncCategory,Long>>()
            box.flush({m,c->transport.apply(m,c)},{auth},{1001},onLowerRefusal={lower+=it},onCleared={changes,dropped->cleared+=changes to dropped}) shouldBe 2
            val sent=generateSequence { bodies.poll() }.toList()
            // Each history write was sent under the generation still held, and refused.
            sent.map { it["target"]["kind"].asText() } shouldBe listOf("history","history","resume","playlist")
            sent.map { it["clearGeneration"].asLong() } shouldBe listOf(5L,5L,3L,0L)
            cleared.map { it.first } shouldBe listOf(emptyMap<AccountSyncCategory,Long>(),emptyMap())
            cleared.flatMap { pair -> pair.second.map { it.id } } shouldBe listOf(refused,queued)
            lower shouldBe listOf(mapOf(AccountSyncCategory.HISTORY to 0L),mapOf(AccountSyncCategory.HISTORY to 0L))
            val held=box.clearGenerations()
            held[AccountSyncCategory.HISTORY] shouldBe 5L // A refusal never lowers the journal by itself.
            held[AccountSyncCategory.RESUME] shouldBe 3L // Another category is adopted only when greater.
            held[AccountSyncCategory.SETTINGS] shouldBe 7L
            box.pending(auth,1002) shouldBe emptyList()
            // Confirmed by a status read, the app lowers it.
            box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,0,5,2) shouldBe true
            box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 0L
        } finally {server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    // Refresh adopts greater generations from AccountSyncResult.clearGenerations, and a read that
    // started before a clear cannot bring back what the clear erased.
    "refresh adopts greater generations and fences a read from before a clear" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val executor=Executors.newSingleThreadExecutor()
        try {
            val cleared=mutableListOf<Pair<Map<AccountSyncCategory,Long>,List<AccountSyncEntry>>>()
            val saved=mapOf("name" to "Saved");val fresh=mapOf("name" to "Fresh")
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 1L,AccountSyncCategory.PLAYLISTS to 2L))
            val history=box.enqueue(historyTarget,view(1,10),revision("1"),1,auth,1000)
            val read=box.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("history" to 3L,"playlists" to 2L,"resume" to 0L),AccountSyncResult.Status.read,revision("1"),saved)},
                {auth},{1001},onCleared={changes,dropped->cleared+=changes to dropped})
            read?.value shouldBe saved
            cleared.size shouldBe 1;cleared.single().first shouldBe mapOf(AccountSyncCategory.HISTORY to 3L);cleared.single().second.map { it.id } shouldBe listOf(history)
            box.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 3L,AccountSyncCategory.PLAYLISTS to 2L,AccountSyncCategory.RESUME to 0L)
            // A lower value is not adopted.
            box.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("history" to 2L,"playlists" to 2L),AccountSyncResult.Status.read,revision("1"),saved)},
                {auth},{1002},onCleared={changes,dropped->cleared+=changes to dropped})
            box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 3L;cleared.size shouldBe 1
            // A read in flight across a clear of its category keeps nothing.
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val stale=executor.submit<AccountSyncSnapshot?> {box.refresh(playlistTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("playlists" to 2L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1003})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 3L)).changes shouldBe mapOf(AccountSyncCategory.PLAYLISTS to 3L)
            box.snapshot(playlistTarget,auth,1004).let { it?.value shouldBe null;it?.valueKnown shouldBe false }
            finish.countDown()
            stale.get(3,TimeUnit.SECONDS).let { it?.value shouldBe null;it?.valueKnown shouldBe false } // A read from before the clear brought its value back.
            // An answer that does not name the target's category keeps no value (it still teaches the rest).
            box.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("settings" to 5L),AccountSyncResult.Status.read,revision("2"),fresh)},{auth},{1004}).let {
                it?.value shouldBe null;it?.valueKnown shouldBe false }
            box.clearGenerations()[AccountSyncCategory.SETTINGS] shouldBe 5L
            // A read under a greater generation adopts it and keeps its value.
            val newer=box.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("playlists" to 4L),AccountSyncResult.Status.read,revision("2"),fresh)},{auth},{1005})
            newer?.value shouldBe fresh;newer?.valueKnown shouldBe true
            box.clearGenerations()[AccountSyncCategory.PLAYLISTS] shouldBe 4L
        } finally {executor.shutdownNow()}
    }

    // Item 1 (journal forget): a read in flight when the app adopts a newer generation of its
    // category keeps nothing, even when its answer names that generation: it may predate the clear.
    "a read in flight across an adoption of its category keeps nothing" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val executor=Executors.newSingleThreadExecutor()
        try {
            val saved=mapOf("name" to "Saved");val stale=mapOf("name" to "Before the clear")
            box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 2L))
            box.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("playlists" to 2L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1000})
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {box.refresh(playlistTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("playlists" to 3L),AccountSyncResult.Status.read,revision("2"),stale)},{auth},{1001})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 3L)).changes shouldBe mapOf(AccountSyncCategory.PLAYLISTS to 3L)
            finish.countDown()
            read.get(5,TimeUnit.SECONDS).let { it?.value shouldBe null;it?.valueKnown shouldBe false } // A read from before the adoption entered the journal.
            box.snapshot(playlistTarget,auth,1002).let { it?.value shouldBe null;it?.revision shouldBe revision("1") }
            // A read made after the adoption keeps its value.
            box.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("playlists" to 3L),AccountSyncResult.Status.read,revision("2"),saved)},{auth},{1003}).let {
                it?.value shouldBe saved;it?.valueKnown shouldBe true }
        } finally {executor.shutdownNow()}
    }

    // Item 3: a delayed refusal naming a lower generation never lowers the journal; it is reported, its
    // write is dropped, and a read of the category in flight across it keeps nothing.
    "a delayed lower refusal never lowers the journal and fences a read in flight" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val executor=Executors.newSingleThreadExecutor()
        try {
            val saved=mapOf("server" to "saved");val stale=mapOf("server" to "stale")
            val cleared=mutableListOf<Pair<Map<AccountSyncCategory,Long>,List<AccountSyncEntry>>>();val lower=mutableListOf<Map<AccountSyncCategory,Long>>()
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
            // The read is of another history target: a claim fences reads of its own target anyway.
            val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
            box.refresh(other,{_,_->AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1000})
            val refused=box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1001)
            box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),1,auth,1001)
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {box.refresh(other,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("2"),stale)},{auth},{1001})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            box.flush({input,_->
                if(input.target.kind==AccountSyncTarget.Kind.history) throw AccountSyncTransportException("cleared",cleared=AccountSyncCleared(AccountSyncCategory.HISTORY,
                    mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L)))
                AccountSyncResult(mapOf("history" to 2L,"playlists" to 1L),AccountSyncResult.Status.applied,revision("2"))
            },{auth},{1002},onLowerRefusal={lower+=it},onCleared={changes,dropped->cleared+=changes to dropped}) shouldBe 1
            cleared.map { it.first } shouldBe listOf(emptyMap<AccountSyncCategory,Long>());cleared.single().second.map { it.id } shouldBe listOf(refused)
            lower shouldBe listOf(mapOf(AccountSyncCategory.HISTORY to 2L))
            box.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L) // A refusal lowered the journal.
            // The read answers under the generation the journal still holds: it is not accepted.
            finish.countDown()
            read.get(5,TimeUnit.SECONDS).let { it?.value shouldBe null;it?.revision shouldBe revision("1") } // Not accepted, and the server value went.
            box.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1))
            // The app's own adoption of the refusal reports it the same way.
            val direct=box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
            direct.lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L);direct.changes shouldBe emptyMap<AccountSyncCategory,Long>();direct.isEmpty shouldBe false
            box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 5L
        } finally {executor.shutdownNow()}
    }

    // Item 3: the confirmed lower value is a compare-and-set against the generation held when the refusal
    // came. It lowers and drops the category as an adoption does; when a newer clear was learned meanwhile
    // it fails and changes nothing.
    "a confirmed lower generation is a compare-and-set" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
        box.refresh(historyTarget,{_,_->AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("1"),mapOf("server" to "saved"))},{auth},{1000})
        box.enqueue(historyTarget,view(1,10),null,5,auth,1001,"session-a")
        val kept=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),1,auth,1001)
        for((generation,expected) in listOf(5L to 5L,6L to 5L)) failure {box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,generation,expected,0)} shouldBe "invalid"
        // The refusal being confirmed (round 6: a confirmation needs it still pending).
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
        // A stale expectation (the journal holds another value) changes nothing.
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,4,1) shouldBe false
        box.pending(auth,1002).size shouldBe 2
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,1) shouldBe true
        box.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L)
        box.pending(auth,1003).map { it.id } shouldBe listOf(kept)
        box.snapshot(historyTarget,auth,1003).let { it?.value shouldBe null;it?.valueKnown shouldBe false }
        failure {box.enqueue(historyTarget,view(1,10),null,5,auth,1004)} shouldBe "cleared"
        val again=box.enqueue(historyTarget,view(1,10),null,2,auth,1004,"session-a")
        plays(box.pending(auth,1005).firstOrNull { it.id==again }) shouldBe 1 // The lowering dropped the counted session.
        // A newer clear learned between the refusal and its confirmation makes the confirmation stale.
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 0L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 0L)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 9L)).changes shouldBe mapOf(AccountSyncCategory.HISTORY to 9L)
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,0,2,3) shouldBe false
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 9L
        // A forgotten category holds nothing to compare: the confirmation fails.
        box.forgetClearGeneration(AccountSyncCategory.HISTORY)
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,0,9,4) shouldBe false
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe null
    }

    // The round-3 interleaving, on one document: the sender's applied answer has read the journal and stops before
    // its write; another helper records a lower refusal (one write). The sender's compare-and-set fails, its retry
    // reads the moved epoch and commits nothing: no acknowledgment, the operation pending under its identity with
    // its attempt kept, no receipt revision, also after a restart.
    "an applied answer racing a lower refusal from another helper is not committed" {
        val auth=grant();val executor=Executors.newCachedThreadPool();val shared=MemoryOfflineStorage()
        try {
            val senderStorage=InterleavingStorage(shared);val acknowledgements=AtomicInteger()
            val sender=AccountSyncOutbox(scope,senderStorage);val refuser=AccountSyncOutbox(scope,shared)
            sender.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            val edit=sender.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
            val armed=CountDownLatch(1)
            val sending=executor.submit<Int> {sender.flush({_,_->
                senderStorage.pauseBeforeReplace("outbox");armed.countDown() // The answer's journal write.
                AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.applied,revision("3"))
            },{auth},{1001},maximum=1,onAcknowledged={acknowledgements.incrementAndGet()})}
            armed.await(5,TimeUnit.SECONDS) shouldBe true
            senderStorage.awaitPaused()
            refuser.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
            senderStorage.resume()
            sending.get(5,TimeUnit.SECONDS) shouldBe 0
            acknowledgements.get() shouldBe 0
            for(box in listOf(sender,AccountSyncOutbox(scope,shared))) {
                val row=box.pending(auth,1002).single()
                row.id shouldBe edit;row.state shouldBe AccountSyncState.PENDING;row.attempts shouldBe 1;row.failure shouldBe null
                val state=box.snapshot(historyTarget,auth,1002)
                state?.revision shouldBe revision("1") // The receipt's revision was kept.
                state?.hasPendingIntent shouldBe true
            }
        } finally {executor.shutdownNow()}
    }

    // The round-4 interleaving (a claim made while a forget was under way): the forget has read the journal and
    // stops before its write; this flush claims a playlist edit (its claim changes the journal, so the forget's
    // compare-and-set fails and its retry lands after the claim). After the claim, before the send, the forget lands
    // and the category is learned again at the same value: the gate's fresh read finds the operation gone and the
    // epoch moved. Nothing is sent.
    "a claim made while a forget is under way is not sent" {
        val auth=grant();val shared=MemoryOfflineStorage();val paused=InterleavingStorage(shared);val executor=Executors.newCachedThreadPool()
        try {
            val sent=mutableListOf<AccountSyncMutation>();val calls=AtomicInteger()
            val box=AccountSyncOutbox(scope,shared);val forgetter=AccountSyncOutbox(scope,paused);val relearner=AccountSyncOutbox(scope,shared)
            box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 5L))
            val edit=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),5,auth,1000)
            paused.pauseBeforeReplace("outbox")
            val forgetting=executor.submit<List<AccountSyncEntry>> {forgetter.forgetClearGeneration(AccountSyncCategory.PLAYLISTS)}
            paused.awaitPaused()
            box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{
                if(calls.incrementAndGet()==2) { // After the claim, before the send.
                    paused.resume()
                    forgetting.get(5,TimeUnit.SECONDS).map { it.id } shouldBe listOf(edit)
                    relearner.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 5L))
                }
                auth
            },{1001}) shouldBe 0
            sent shouldBe emptyList<AccountSyncMutation>() // An operation removed by the forget was sent.
            box.clearEpochs()[AccountSyncCategory.PLAYLISTS] shouldBe 1L
            box.clearGenerations()[AccountSyncCategory.PLAYLISTS] shouldBe 5L
        } finally {executor.shutdownNow()}
    }

    // The round-4 interleaving (a request made while a forget was under way): a read records the epoch while
    // another helper's forget has read the journal but not written it. The forget lands, the category is learned
    // again lower (2) and edited; the read's delayed answer names 5. It teaches nothing and stores nothing: the
    // journal keeps 2 and the edit.
    "a request made while a forget is under way teaches nothing" {
        val auth=grant();val shared=MemoryOfflineStorage();val paused=InterleavingStorage(shared);val executor=Executors.newCachedThreadPool()
        try {
            val box=AccountSyncOutbox(scope,shared);val forgetter=AccountSyncOutbox(scope,paused)
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            paused.pauseBeforeReplace("outbox")
            val forgetting=executor.submit<List<AccountSyncEntry>> {forgetter.forgetClearGeneration(AccountSyncCategory.HISTORY)}
            paused.awaitPaused()
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {box.refresh(historyTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.read,revision("2"),mapOf("server" to "stale"))},{auth},{1001})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            paused.resume();forgetting.get(5,TimeUnit.SECONDS)
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L))
            val edit=box.enqueue(historyTarget,view(1,10),revision("1"),2,auth,1002)
            finish.countDown()
            read.get(5,TimeUnit.SECONDS)?.value shouldBe null // A read made before the forget stored its value.
            box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 2L // A read made before the forget taught its generation.
            box.pending(auth,1003).map { it.id } shouldBe listOf(edit)
        } finally {executor.shutdownNow()}
    }

    // The round-4 overlapping changes: helper B forgets and learns again at 5; helper A (with the epochs read after
    // that) has read the journal for a lower refusal and stops before its write; B edits and sends. During B's send A
    // lands (its compare-and-set fails once, B's claim moved the journal; its retry records the refusal against 5 and
    // raises the epoch past B's claim). B's applied answer is then not committed: no acknowledgment, the edit
    // pending, the refusal recorded.
    "overlapping changes never let an answer commit past an epoch change" {
        val auth=grant();val shared=MemoryOfflineStorage();val paused=InterleavingStorage(shared);val executor=Executors.newCachedThreadPool()
        try {
            val acknowledgements=AtomicInteger()
            val box=AccountSyncOutbox(scope,shared);val refuser=AccountSyncOutbox(scope,paused)
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            box.forgetClearGeneration(AccountSyncCategory.HISTORY)
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            paused.pauseBeforeReplace("outbox")
            val refusing=executor.submit<AccountSyncClearAdoption> {refuser.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)}
            paused.awaitPaused()
            val edit=box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
            box.flush({_,_->
                paused.resume();refusing.get(5,TimeUnit.SECONDS)
                AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.applied,revision("3"))
            },{auth},{1001},maximum=1,onAcknowledged={acknowledgements.incrementAndGet()}) shouldBe 0
            acknowledgements.get() shouldBe 0
            box.pending(auth,1002).single().let { it.id shouldBe edit;it.state shouldBe AccountSyncState.PENDING }
            box.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 2L
            box.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,2))
        } finally {executor.shutdownNow()}
    }

    // Round 4: the confirmation needs exactly the category's current epoch. An epoch already raised in the journal (a
    // newer refusal) and an inflated one are both refused; the current one lowers.
    "a confirmation needs exactly the current epoch" {
        val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 3L),AccountSyncCategory.HISTORY)
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,1) shouldBe false // An epoch behind the journal's lowered it.
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,999) shouldBe false // An inflated epoch lowered it.
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 5L
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,3,5,2) shouldBe true
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 3L
        box.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 3L
    }

    // A playlist edit claimed at 5 is forgotten and the category
    // learned again at 5 by another helper while the flush checks its authority before sending. The flush's last
    // journal check finds the operation gone and its category's epoch moved: nothing is sent.
    "a claim forgotten and relearned at the same value before its send is not sent" {
        val auth=grant();val shared=MemoryOfflineStorage();val sent=mutableListOf<AccountSyncMutation>();val calls=AtomicInteger()
        val box=AccountSyncOutbox(scope,shared);val other=AccountSyncOutbox(scope,shared)
        box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 5L))
        val edit=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),5,auth,1000)
        box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{
            if(calls.incrementAndGet()==2) { // The authority check after the claim, before the send.
                other.forgetClearGeneration(AccountSyncCategory.PLAYLISTS).map { it.id } shouldBe listOf(edit)
                other.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 5L))
            }
            auth
        },{1001}) shouldBe 0
        sent shouldBe emptyList<AccountSyncMutation>() // A forgotten operation was sent.
        box.pending(auth,1002) shouldBe emptyList<AccountSyncEntry>()
        box.clearGenerations()[AccountSyncCategory.PLAYLISTS] shouldBe 5L
    }

    // An operation removed from the journal after its claim (here by a lapsed policy purge
    // in another helper, which leaves its generation and epoch as they were) is never sent: the flush's last
    // journal check finds it gone.
    "a claim removed from the journal before its send is not sent" {
        val auth=grant();val shared=MemoryOfflineStorage();val sent=mutableListOf<AccountSyncMutation>();val calls=AtomicInteger()
        val box=AccountSyncOutbox(scope,shared);val other=AccountSyncOutbox(scope,shared)
        box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 5L))
        box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),5,auth,1000)
        box.flush({input,_->sent+=input;AccountSyncResult(emptyMap(),AccountSyncResult.Status.applied,revision("2"))},{
            if(calls.incrementAndGet()==2) other.purge(null,1001,keepUnsentEdits=false)
            auth
        },{1001}) shouldBe 0
        sent shouldBe emptyList<AccountSyncMutation>() // A removed operation was sent.
    }

    // The send gate compares the claim's epoch. A forget and a relearn of the same value in
    // an application interceptor, after the flush's own checks and before the network interceptor's gate, still
    // withhold the request: nothing reaches Core.
    "the send gate refuses a claim whose category was forgotten and relearned" {
        val bodies=LinkedBlockingQueue<com.fasterxml.jackson.databind.JsonNode>()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            bodies.add(mapper.readTree(exchange.requestBody))
            val bytes="{\"clearGenerations\":$ZERO_GENERATIONS,\"status\":\"applied\",\"revision\":\"${revision("2")}\"}".toByteArray()
            exchange.sendResponseHeaders(200,bytes.size.toLong());exchange.responseBody.use {it.write(bytes)}
        }
        server.start()
        val auth=grant();val shared=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,shared);val other=AccountSyncOutbox(scope,shared)
        val client=OkHttpClient.Builder().addInterceptor { chain ->
            other.forgetClearGeneration(AccountSyncCategory.SCENE_FAVORITES);other.adoptNow(mapOf(AccountSyncCategory.SCENE_FAVORITES to 5L))
            chain.proceed(chain.request())
        }.build()
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            box.adoptNow(mapOf(AccountSyncCategory.SCENE_FAVORITES to 5L))
            box.enqueue(favorite,mapOf("favorite" to true),revision("1"),5,auth,1000)
            box.flush({m,c->transport.apply(m,c)},{auth},{1001}) shouldBe 0
            bodies.isEmpty() shouldBe true // A forgotten operation reached Core.
            box.clearGenerations()[AccountSyncCategory.SCENE_FAVORITES] shouldBe 5L
        } finally {server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    // Round 4: the gate compares the claim's epoch exactly. A lower refusal recorded by another helper in an application
    // interceptor (after the flush's own check, before the network interceptor's gate) leaves the operation claimed
    // under its lease and the generation held, but moves the epoch: the request is withheld, nothing reaches Core, and
    // the operation waits, unsent, for a claim under the new epoch.
    "the send gate refuses a claim whose epoch moved under a lower refusal" {
        val bodies=LinkedBlockingQueue<com.fasterxml.jackson.databind.JsonNode>()
        val server=HttpServer.create(InetSocketAddress("127.0.0.1",0),0);server.executor=Executors.newCachedThreadPool()
        server.createContext("/") {exchange->
            bodies.add(mapper.readTree(exchange.requestBody))
            val bytes="{\"clearGenerations\":$ZERO_GENERATIONS,\"status\":\"applied\",\"revision\":\"${revision("2")}\"}".toByteArray()
            exchange.sendResponseHeaders(200,bytes.size.toLong());exchange.responseBody.use {it.write(bytes)}
        }
        server.start()
        val auth=grant();val shared=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,shared);val other=AccountSyncOutbox(scope,shared)
        val client=OkHttpClient.Builder().addInterceptor { chain ->
            other.adoptNow(mapOf(AccountSyncCategory.SCENE_FAVORITES to 2L),AccountSyncCategory.SCENE_FAVORITES)
            chain.proceed(chain.request())
        }.build()
        try {
            val origin="http://127.0.0.1:${server.address.port}"
            val api=DefaultApi(origin,client);api.accessTokenProvider={"synthetic-fixture"}
            val transport=AccountSyncHttpTransport(OfflineScope(origin,"production","actor"),api,client)
            box.adoptNow(mapOf(AccountSyncCategory.SCENE_FAVORITES to 5L))
            val edit=box.enqueue(favorite,mapOf("favorite" to true),revision("1"),5,auth,1000)
            box.flush({m,c->transport.apply(m,c)},{auth},{1001},maximum=1) shouldBe 0
            bodies.isEmpty() shouldBe true // A claim whose epoch moved reached Core.
            box.pending(auth,1002).single().let { it.id shouldBe edit;it.state shouldBe AccountSyncState.PENDING;it.attempts shouldBe 0 }
            box.clearEpochs()[AccountSyncCategory.SCENE_FAVORITES] shouldBe 1L
            box.clearGenerations()[AccountSyncCategory.SCENE_FAVORITES] shouldBe 5L
        } finally {server.stop(0);(server.executor as java.util.concurrent.ExecutorService).shutdownNow();client.connectionPool.evictAll();client.dispatcher.executorService.shutdownNow()}
    }

    // Every value the flush stores is gated by the claim's epochs. A send made at 5
    // answers after another helper recorded a lower refusal: neither its conflict copy nor its receipt is
    // stored, nothing is acknowledged, and the operation waits under its identity for a fresh answer.
    "an answer to a send from before a lower refusal stores nothing" {
        val auth=grant();val shared=MemoryOfflineStorage();val executor=Executors.newCachedThreadPool()
        try {
            val box=AccountSyncOutbox(scope,shared);val other=AccountSyncOutbox(scope,shared)
            val saved=mapOf("server" to "saved");val stale=mapOf("server" to "stale")
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            box.refresh(historyTarget,{_,_->AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1000})
            val edit=box.enqueue(historyTarget,view(1,10),null,5,auth,1001)
            for((step,status) in listOf(AccountSyncResult.Status.conflict,AccountSyncResult.Status.applied).withIndex()) {
                val started=CountDownLatch(1);val finish=CountDownLatch(1);val acknowledgements=AtomicInteger()
                val sending=executor.submit<Int> {box.flush({_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                    AccountSyncResult(mapOf("history" to 5L),status,revision("3"),if(status==AccountSyncResult.Status.conflict) stale else null)},{auth},{1002},maximum=1,
                    onAcknowledged={acknowledgements.incrementAndGet()})}
                started.await(3,TimeUnit.SECONDS) shouldBe true
                other.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
                finish.countDown()
                Pair(status,sending.get(5,TimeUnit.SECONDS)) shouldBe Pair(status,0)
                Pair(status,acknowledgements.get()) shouldBe Pair(status,0)
                val rows=box.pending(auth,1003)
                rows.map { it.id } shouldBe listOf(edit);rows.single().state shouldBe AccountSyncState.PENDING
                Pair(status,rows.single().remoteValue) shouldBe Pair(status,null);Pair(status,rows.single().remoteRevision) shouldBe Pair(status,null)
                rows.single().attempts shouldBe step+1
                val state=box.snapshot(historyTarget,auth,1003)
                Pair(status,state?.value) shouldBe Pair(status,null);Pair(status,state?.revision) shouldBe Pair(status,revision("1"));state?.hasLocalIntent shouldBe true
                box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 5L
            }
        } finally {executor.shutdownNow()}
    }

    // A lower refusal drops the conflict copies of its category's kept entries: a
    // conflict goes back to pending against its old revision, pending() shows no old value, and
    // resolve(keepLocal=false) or discard can't bring it back.
    "a lower refusal drops cached conflict copies" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val stale=mapOf("server" to "stale")
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
        val edit=box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
        val list=box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),1,auth,1000)
        box.flush({input,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("3"),if(input.target.kind==AccountSyncTarget.Kind.history) stale else mapOf("name" to "B"))},{auth},{1001})
        var rows=box.pending(auth,1002)
        rows.map { it.state } shouldBe listOf(AccountSyncState.CONFLICT,AccountSyncState.CONFLICT);rows.first().remoteValue shouldBe stale
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        rows=box.pending(auth,1003)
        val history=rows.single { it.id==edit };val playlist=rows.single { it.id==list }
        history.state shouldBe AccountSyncState.PENDING;history.remoteValue shouldBe null;history.remoteRevision shouldBe null;history.expectedRevision shouldBe revision("1")
        playlist.state shouldBe AccountSyncState.CONFLICT;playlist.remoteRevision shouldBe revision("3") // Another category's conflict stays.
        failure {box.resolve(edit,false,auth,1004)} shouldBe "invalid" // A dropped conflict copy was resolved.
        box.discard(edit,auth,1004)
        box.snapshot(historyTarget,auth,1005)?.value shouldBe null // A dropped conflict copy came back.
    }

    // Round 4: a lower refusal is one journal write. When that write fails, nothing of it remains (no epoch, no
    // pending refusal, values and conflict copies as they were); the retry records it whole.
    "a failed lower refusal write changes nothing" {
        val auth=grant();val storage=ClearScriptStorage();val box=AccountSyncOutbox(scope,storage)
        val saved=mapOf("server" to "saved");val stale=mapOf("server" to "stale")
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
        box.refresh(other,{_,_->AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1000})
        val edit=box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
        box.flush({_,_->AccountSyncResult(emptyMap(),AccountSyncResult.Status.conflict,revision("3"),stale)},{auth},{1001})
        storage.failNextOutboxReplace()
        (runCatching {box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)}.isFailure) shouldBe true
        val restarted=AccountSyncOutbox(scope,storage)
        restarted.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 0L
        restarted.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        restarted.snapshot(other,auth,1002)?.value shouldBe saved
        restarted.pending(auth,1002).single().let { it.id shouldBe edit;it.state shouldBe AccountSyncState.CONFLICT;it.remoteValue shouldBe stale }
        restarted.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
        restarted.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1))
        restarted.pending(auth,1003).single().let { it.state shouldBe AccountSyncState.PENDING;it.remoteValue shouldBe null }
        restarted.snapshot(other,auth,1003)?.value shouldBe null
    }

    // The confirmation is a compare-and-set on the epoch too. A
    // confirming status read sent before a forget and a relearn of the same value can't lower the journal and
    // drop the edit made since.
    "a confirmation cannot lower after a forget and a relearn of the same value" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        val sent=box.clearEpochs() // The confirming status read goes out.
        box.forgetClearGeneration(AccountSyncCategory.HISTORY)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        val edit=box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,sent.getValue(AccountSyncCategory.HISTORY)) shouldBe false
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 5L
        box.pending(auth,1001).map { it.id } shouldBe listOf(edit)
    }

    // The epoch a forget raises is never removed, also across helpers on the same
    // storage. A read made before the forget, answered after the category was learned again (and edited),
    // teaches nothing: the journal keeps the relearned generation and the edit made under it.
    "a forget's epoch outlives a relearn and a restart" {
        val auth=grant();val shared=MemoryOfflineStorage();val executor=Executors.newSingleThreadExecutor()
        try {
            val first=AccountSyncOutbox(scope,shared)
            first.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {first.refresh(historyTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("2"),mapOf("server" to "stale"))},{auth},{1001})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            AccountSyncOutbox(scope,shared).forgetClearGeneration(AccountSyncCategory.HISTORY)
            val restarted=AccountSyncOutbox(scope,shared)
            restarted.clearEpochs().let { it[AccountSyncCategory.HISTORY] shouldBe 1L;it[AccountSyncCategory.PLAYLISTS] shouldBe 0L }
            failure {restarted.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1002)} shouldBe "cleared" // A forgotten category learned an edit's token.
            // A status read made after the forget (its epochs recorded first) teaches it, lower than before.
            val sent=restarted.clearEpochs()
            restarted.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L),epochs=sent).isEmpty shouldBe true
            val edit=restarted.enqueue(historyTarget,view(1,10),revision("1"),2,auth,1003)
            restarted.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 1L // Relearning kept the epoch.
            // The read from before the forget answers now, naming the old generation.
            finish.countDown()
            read.get(5,TimeUnit.SECONDS)?.value shouldBe null
            restarted.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L) // Not raised back.
            restarted.pending(auth,1004).map { it.id } shouldBe listOf(edit)
            // An app adoption of an answer to a request sent before the forget (old epochs) teaches nothing either.
            restarted.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 9L),epochs=mapOf(AccountSyncCategory.HISTORY to 0L)).isEmpty shouldBe true
            restarted.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 2L
        } finally {executor.shutdownNow()}
    }

    // A confirmed lowering raises the epoch, so an answer to a request made before it
    // can't raise the journal back and drop the edits made under the lowered generation.
    "a confirmed lower generation fences an answer from before it" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val executor=Executors.newSingleThreadExecutor()
        try {
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
            box.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1))
            // A read goes out while the journal still holds 5.
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {box.refresh(historyTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("2"),mapOf("server" to "stale"))},{auth},{1001})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,1) shouldBe true
            box.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
            box.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 2L
            val edit=box.enqueue(historyTarget,view(1,10),revision("1"),2,auth,1002)
            finish.countDown()
            read.get(5,TimeUnit.SECONDS)?.value shouldBe null
            box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 2L // An answer from before the lowering raised the journal back.
            box.pending(auth,1003).map { it.id } shouldBe listOf(edit)
        } finally {executor.shutdownNow()}
    }

    // Round 4: a lower refusal and a read answer race on the one journal document. The adopter (another helper) has
    // read the journal and stops before its write; the read's answer is stored first, since the refusal does not exist
    // yet. The adopter's compare-and-set then fails; its retry records the refusal and drops what the read stored, in
    // one write.
    "a lower refusal racing a read answer drops what the read stored" {
        val auth=grant();val shared=MemoryOfflineStorage();val paused=InterleavingStorage(shared);val executor=Executors.newCachedThreadPool()
        try {
            val reader=AccountSyncOutbox(scope,shared);val adopter=AccountSyncOutbox(scope,paused)
            val saved=mapOf("server" to "saved");val stale=mapOf("server" to "stale")
            reader.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            reader.refresh(playlistTarget,{_,_->AccountSyncResult(mapOf("playlists" to 1L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1000})
            val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
            reader.refresh(other,{_,_->AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.read,revision("1"),saved)},{auth},{1000})
            val started=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {reader.refresh(historyTarget,{_,_->started.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L),AccountSyncResult.Status.read,revision("2"),stale)},{auth},{1001})}
            started.await(3,TimeUnit.SECONDS) shouldBe true
            paused.pauseBeforeReplace("outbox")
            val adoption=executor.submit<AccountSyncClearAdoption> {adopter.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)}
            paused.awaitPaused()
            finish.countDown()
            read.get(5,TimeUnit.SECONDS)?.value shouldBe stale // The read answered before the refusal existed.
            paused.resume()
            adoption.get(5,TimeUnit.SECONDS).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
            for(target in listOf(historyTarget,other)) Pair(target.id,reader.snapshot(target,auth,1002)?.value) shouldBe Pair(target.id,null)
            reader.snapshot(playlistTarget,auth,1002)?.value shouldBe saved // Another category's value stays.
            reader.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 5L
        } finally {executor.shutdownNow()}
    }

    // A lower refusal waits in the journal until it is confirmed, across a restart; a
    // newer clear learned meanwhile retires it.
    "pending lower refusals survive a restart" {
        val shared=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,shared)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.SETTINGS to 3L))
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        box.adoptNow(mapOf(AccountSyncCategory.SETTINGS to 1L),AccountSyncCategory.SETTINGS)
        val restarted=AccountSyncOutbox(scope,shared)
        restarted.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1),AccountSyncLowerRefusal(AccountSyncCategory.SETTINGS,1,3,1))
        // A second refusal of the same category replaces the first.
        restarted.adoptNow(mapOf(AccountSyncCategory.HISTORY to 3L),AccountSyncCategory.HISTORY)
        restarted.pendingLowerRefusals().first() shouldBe AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,3,5,2)
        // A newer clear of settings retires its refusal.
        restarted.adoptNow(mapOf(AccountSyncCategory.SETTINGS to 4L))
        restarted.pendingLowerRefusals().map { it.category } shouldBe listOf(AccountSyncCategory.HISTORY)
    }

    // Round 4 migration: a version 1 journal and the sidecar of the helpers before are folded into one version 2
    // journal by the first operation, in one write: generations and epochs (the larger of each, here including the
    // epochs a round-3 journal wrote first), the account refusal, the pending lower refusals, an unfinished adoption
    // (its categories dropped) and an unfinished drop. The sidecar then becomes a tombstone (version 3) that every
    // earlier helper refuses; the journal's version 2 is refused by them too.
    "a version 1 journal and sidecar are folded into one document" {
        val auth=weekAuthority();val storage=ClearScriptStorage();val name=storageName(scope)
        val journal=jacksonObjectMapper().readTree(LEGACY_CHAINED_JOURNAL) as com.fasterxml.jackson.databind.node.ObjectNode
        journal.set<com.fasterxml.jackson.databind.JsonNode>("epochs",jacksonObjectMapper().createObjectNode().put("history",2))
        val legacy="{\"version\":2,\"generations\":{\"settings\":3,\"history\":2,\"playlists\":1},\"adopting\":[\"scene_favorites\"],\"suspended\":true,\"epochs\":{\"history\":1,\"settings\":1},\"lowerRefusals\":[{\"category\":\"settings\",\"generation\":1,\"expectedHeld\":3,\"epoch\":1}],\"dropping\":[\"playlists\"]}"
        storage.replace(name,"outbox",0,jacksonObjectMapper().writeValueAsBytes(journal),emptyMap(),emptySet()) shouldBe true
        storage.replace(name,"outbox-clear",0,legacy.toByteArray(),emptyMap(),emptySet()) shouldBe true
        val box=AccountSyncOutbox(scope,storage)
        box.clearGenerations() shouldBe mapOf(AccountSyncCategory.SETTINGS to 3L,AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L)
        box.clearEpochs().let { it[AccountSyncCategory.HISTORY] shouldBe 2L;it[AccountSyncCategory.SETTINGS] shouldBe 1L }
        box.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.SETTINGS,1,3,1))
        box.pending(auth,week+2000).map { it.target.kind }.toSet() shouldBe setOf(AccountSyncTarget.Kind.setting) // The unfinished adoption of scene favorites kept its entries.
        failure {box.flush({_,_->throw AccountSyncTransportException("network")},{auth},{week+2001})} shouldBe ACCOUNT_MISMATCH_CODE // The account refusal was lost.
        storage.json(name,"outbox")!!["version"].asInt() shouldBe 3
        storage.json(name,"outbox-clear")!!.let { it["version"].asInt() shouldBe 3;it["movedTo"].asText() shouldBe "outbox" }
        // The earlier helpers' decoders (ee8e33fb and the round 1-3 builds) accept only journal version 1 (and decode
        // strictly) and sidecar versions 1 (or 1 and 2): both documents are refused.
        runCatching {jacksonObjectMapper().readValue<OldOutboxDocument>(storage.raw(name,"outbox")!!)}.isFailure shouldBe true
        // A journal version this helper doesn't know is corrupt.
        val later=ClearScriptStorage();journal.put("version",4)
        later.replace(name,"outbox",0,jacksonObjectMapper().writeValueAsBytes(journal),emptyMap(),emptySet()) shouldBe true
        failure {AccountSyncOutbox(scope,later).clearGenerations()} shouldBe "corrupt" // A version 4 journal was read.
    }

    // Round 4 migration crash: the fold is written but the tombstone write fails. The version 2 journal is complete on
    // its own and is not folded again; the sidecar left behind is ignored (and earlier helpers refuse the version 2
    // journal anyway).
    "a crash before the tombstone leaves a complete journal" {
        val storage=ClearScriptStorage();val name=storageName(scope)
        storage.replace(name,"outbox-clear",0,"{\"version\":1,\"generations\":{\"history\":5,\"playlists\":1},\"adopting\":[]}".toByteArray(),emptyMap(),emptySet()) shouldBe true
        storage.failSidecarReplace(0)
        val box=AccountSyncOutbox(scope,storage)
        box.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L)
        storage.json(name,"outbox-clear")!!["version"].asInt() shouldBe 1
        storage.json(name,"outbox")!!["version"].asInt() shouldBe 3
        box.forgetClearGeneration(AccountSyncCategory.HISTORY)
        AccountSyncOutbox(scope,storage).clearGenerations() shouldBe mapOf(AccountSyncCategory.PLAYLISTS to 1L) // The left sidecar was folded again.
    }

    // The journal is version 2: earlier helpers (version 1 only, decoding strictly) refuse it as corrupt and never
    // rewrite it. No new failure is stored, and no sidecar is written.
    "earlier helpers refuse the version 2 journal" {
        val auth=grant();val storage=ClearScriptStorage();val name=storageName(scope);val probe=AdmissionProbe()
        val box=AccountSyncOutbox(scope,storage)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 1L,AccountSyncCategory.PLAYLISTS to 1L,AccountSyncCategory.SCENE_FAVORITES to 1L))
        box.refresh(visualTarget,{_,_->AccountSyncResult(mapOf("settings" to 0L),AccountSyncResult.Status.read,revision("1"),mapOf("value" to emptyMap<String,Any>()))},{auth},{999})
        box.enqueue(favorite,mapOf("favorite" to true),revision("1"),1,auth,1000)
        box.enqueue(historyTarget,view(1,10),revision("1"),1,auth,1000,"session-a")
        box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),1,auth,1000)
        box.enqueue(visualTarget,mapOf("value" to emptyMap<String,Any>()),null,0,auth,1000)
        probe.refuse(AccountSyncAdmissionRequest.Phase.SEND,AccountSyncCategory.SCENE_FAVORITES)
        box.flush({input,_->
            when(input.target.kind) {
                AccountSyncTarget.Kind.history -> throw AccountSyncTransportException("cleared",cleared=AccountSyncCleared(AccountSyncCategory.HISTORY,mapOf(AccountSyncCategory.HISTORY to 2L)))
                AccountSyncTarget.Kind.playlist -> throw AccountSyncTransportException("network")
                else -> throw AccountSyncTransportException("withheld")
            }
        },{auth},{1001},admission=probe::admit)
        val written=storage.raw(name,"outbox")!!
        runCatching {jacksonObjectMapper().readValue<OldOutboxDocument>(written)}.isFailure shouldBe true // An earlier Kotlin helper decoded it.
        val stored=jacksonObjectMapper().readTree(written)
        stored["version"].asInt() shouldBe 3 // An earlier helper (version 1 or 2 only) would accept and rewrite this journal.
        stored["entries"].size() shouldBe 3
        stored["entries"].mapNotNull { it["failure"]?.takeUnless { f -> f.isNull }?.asText() }.toSet() shouldBe setOf("network")
        stored["generations"]["history"].asLong() shouldBe 2L
        stored["countedSessions"].size() shouldBe 0 // The history clear dropped the counted session.
        storage.raw(name,"outbox-clear") shouldBe null
    }

    // Round 5, Option A: an earlier helper's close() (an app downgraded and signing out) writes, without reading, an
    // empty retired version 1 journal over the version 2 one: generations, epochs, pending lower refusals and edits
    // are gone. The scope is signed out for good (the session contract rotates scope.account after a sign-out). This
    // helper folds that journal, finds it retired and throws `closed` before any write: nothing queued is replayed,
    // no answer to a request made before is stored, and the bytes stay as the earlier helper left them, also for a
    // new instance. The next sign-in is a new scope: it starts empty and relearns its generations from a fresh status
    // read.
    "an earlier helper's close leaves the scope signed out" {
        val auth=grant();val shared=ClearScriptStorage();val name=storageName(scope);val executor=Executors.newCachedThreadPool()
        try {
            val box=AccountSyncOutbox(scope,shared);val calls=AtomicInteger()
            val listB=AccountSyncTarget(AccountSyncTarget.Kind.playlist,"list-b");val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
            box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),1,auth,1000)
            box.enqueue(listB,mapOf("name" to "B"),revision("1"),1,auth,1000)
            box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY).lowerRefusals shouldBe mapOf(AccountSyncCategory.HISTORY to 2L)
            // A read and a send are in flight when the earlier helper closes.
            val readStarted=CountDownLatch(1);val sendStarted=CountDownLatch(1);val finish=CountDownLatch(1)
            val read=executor.submit<AccountSyncSnapshot?> {box.refresh(other,{_,_->readStarted.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("2"),mapOf("server" to "stale"))},{auth},{1001})}
            readStarted.await(3,TimeUnit.SECONDS) shouldBe true
            val send=executor.submit<Int> {box.flush({_,_->sendStarted.countDown();check(finish.await(5,TimeUnit.SECONDS))
                AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.applied,revision("2"))},{auth},{1001},maximum=1)}
            sendStarted.await(3,TimeUnit.SECONDS) shouldBe true
            // The earlier helper's close: an empty retired version 1 journal, written over the current one unread.
            val retired="""{"version":1,"retired":true,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":0,"entries":[],"observations":[],"countedSessions":[]}""".toByteArray()
            shared.replace(name,"outbox",shared.read(name,"outbox").revision,retired,emptyMap(),emptySet()) shouldBe true
            val closedAt=shared.read(name,"outbox").revision
            finish.countDown()
            for((label,request) in listOf("the read in flight" to read,"the send in flight" to send)) {
                val thrown=runCatching { request.get(5,TimeUnit.SECONDS) }.exceptionOrNull()?.cause
                Pair(label,(thrown as? AccountSyncException)?.code) shouldBe Pair(label,"closed")
            }
            for(helper in listOf(box,AccountSyncOutbox(scope,shared))) {
                val codes=listOf(
                    "pending" to failure {helper.pending(auth,1002)},
                    "flush" to failure {helper.flush({_,_->calls.incrementAndGet();throw AccountSyncTransportException("network")},{auth},{1002})},
                    "refresh" to failure {helper.refresh(other,{_,_->calls.incrementAndGet();throw AccountSyncTransportException("network")},{auth},{1002})},
                    "enqueue" to failure {helper.enqueue(playlistTarget,mapOf("name" to "C"),revision("1"),1,auth,1002)},
                    "clearGenerations" to failure {helper.clearGenerations()},
                    "clearEpochs" to failure {helper.clearEpochs()},
                    "pendingLowerRefusals" to failure {helper.pendingLowerRefusals()},
                    "adoptClearGenerations" to failure {helper.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 7L),epochs=emptyMap())},
                    "adoptConfirmedLowerGeneration" to failure {helper.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,1)})
                codes shouldBe codes.map { it.first to "closed" }
            }
            calls.get() shouldBe 0 // A transport was called on a closed scope.
            shared.raw(name,"outbox")!!.contentEquals(retired) shouldBe true // The retired journal was rewritten.
            shared.read(name,"outbox").revision shouldBe closedAt
            // The next sign-in: a new scope starts empty and relearns its generations from a fresh status read.
            val next=AccountSyncOutbox(scope.copy(account="actor-a-next"),shared)
            next.clearGenerations() shouldBe emptyMap<AccountSyncCategory,Long>()
            val epochs=next.clearEpochs();epochs.values.all { it==0L } shouldBe true
            next.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
            next.pending(auth,1003) shouldBe emptyList<AccountSyncEntry>()
            next.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L),epochs=epochs).isEmpty shouldBe true
            next.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L)
            val edit=next.enqueue(historyTarget,view(1,10),revision("1"),2,auth,1004,"session-a")
            failure {next.enqueue(historyTarget,view(1,20),revision("1"),5,auth,1004)} shouldBe "cleared" // An edit under the signed-out scope's generation.
            next.pending(auth,1005).map { it.id } shouldBe listOf(edit)
            shared.raw(name,"outbox")!!.contentEquals(retired) shouldBe true
        } finally {executor.shutdownNow()}
    }

    // Round 5 (review): a fresh status read naming the generation a pending lower refusal came against, or more, settles
    // the refusal in the same write: Core does not hold the lower value. A status read sent before the refusal (its
    // epochs older) is fenced and settles nothing; a lower value settles nothing (the app confirms it).
    "a fresh status read naming the held generation settles a lower refusal" {
        val auth=grant();val shared=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,shared)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
        val early=box.clearEpochs()
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        val refusal=AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1)
        box.pendingLowerRefusals() shouldBe listOf(refusal)
        // A status read sent before the refusal names 5: fenced, it settles nothing.
        box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L),epochs=early).isEmpty shouldBe true
        box.pendingLowerRefusals() shouldBe listOf(refusal) // A status read from before the refusal settled it.
        // A fresh one naming a lower value settles nothing: the app confirms that one.
        val fresh=box.clearEpochs()
        box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 3L),epochs=fresh).isEmpty shouldBe true
        box.pendingLowerRefusals() shouldBe listOf(refusal) // A lower status value settled the refusal.
        // A fresh one naming the held generation settles it, durably.
        box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L),epochs=fresh).isEmpty shouldBe true
        box.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        val restarted=AccountSyncOutbox(scope,shared)
        restarted.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        restarted.clearGenerations() shouldBe mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L)
        restarted.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 1L // Settling moved the epoch.
        // A read answer is a fresh status too: naming the held generation, it settles a new refusal.
        restarted.adoptNow(mapOf(AccountSyncCategory.HISTORY to 3L),AccountSyncCategory.HISTORY)
        restarted.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,3,5,2))
        val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
        restarted.refresh(other,{_,_->AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("1"),mapOf("server" to "fresh"))},{auth},{1000})
        restarted.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        // One naming more raises the category and settles it.
        restarted.adoptNow(mapOf(AccountSyncCategory.HISTORY to 1L),AccountSyncCategory.HISTORY)
        restarted.adoptNow(mapOf(AccountSyncCategory.HISTORY to 6L)).changes shouldBe mapOf(AccountSyncCategory.HISTORY to 6L)
        restarted.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        restarted.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 6L
    }

    // Round 5 (review): two loads of the send gate's memo overlap and the one whose read is older finishes last. The memo
    // keeps the view with the higher revision, and the late load answers from it, not from its older read.
    "overlapping memo loads keep and return the newer view" {
        val inner=MemoryOfflineStorage();val name="memo";val executor=Executors.newSingleThreadExecutor()
        val armed=AtomicBoolean(false);val holding=CountDownLatch(1);val release=CountDownLatch(1)
        // Takes the next journal read's snapshot, then holds it until released.
        val storage=object : OfflineDocumentStorage {
            override fun read(scope: String, collection: String): OfflineRecord {
                val record=inner.read(scope,collection)
                if(armed.compareAndSet(true,false)) {holding.countDown();check(release.await(5,TimeUnit.SECONDS))}
                return record
            }
            override fun replace(scope: String, collection: String, revision: Long, data: ByteArray, payloads: Map<String,ByteArray>, livePayloads: Set<String>) =
                inner.replace(scope,collection,revision,data,payloads,livePayloads)
            override fun payload(scope: String, collection: String, id: String, maximumBytes: Long) = inner.payload(scope,collection,id,maximumBytes)
        }
        try {
            val memo=AccountSyncGenerationMemo()
            inner.replace(name,"outbox",0,"""{"version":2,"generations":{"history":5},"epochs":{"history":1}}""".toByteArray(),emptyMap(),emptySet()) shouldBe true
            armed.set(true)
            val late=executor.submit<AccountSyncJournalView?> {memo.load(storage,name)}
            holding.await(3,TimeUnit.SECONDS) shouldBe true
            inner.replace(name,"outbox",1,"""{"version":2,"generations":{"history":5},"epochs":{"history":2}}""".toByteArray(),emptyMap(),emptySet()) shouldBe true
            memo.load(storage,name)?.epochs?.get("history") shouldBe 2L
            release.countDown()
            late.get(5,TimeUnit.SECONDS)?.epochs?.get("history") shouldBe 2L // A load whose read was older answered from it.
            memo.load(storage,name)?.epochs?.get("history") shouldBe 2L
        } finally {executor.shutdownNow()}
    }

    // Round 6 (review interleaving): a confirmation A reads Core's lower value and is delayed; a later status read B
    // finds Core at the held value and settles the refusal (the epoch unchanged); the user queues a fresh edit. A's
    // confirmation then names a refusal that is no longer pending: it returns false and changes nothing, and the fresh
    // edit stays.
    "a delayed confirmation cannot undo a settlement" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 5L))
        box.adoptNow(mapOf(AccountSyncCategory.PLAYLISTS to 2L),AccountSyncCategory.PLAYLISTS)
        box.pendingLowerRefusals() shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.PLAYLISTS,2,5,1))
        // Confirmation A: its epochs read, Core answers 2; A is delayed.
        val sentA=box.clearEpochs();sentA[AccountSyncCategory.PLAYLISTS] shouldBe 1L
        // Status B, sent later, finds Core at 5: it settles the refusal.
        val sentB=box.clearEpochs()
        box.adoptClearGenerations(mapOf(AccountSyncCategory.PLAYLISTS to 5L),epochs=sentB).isEmpty shouldBe true
        box.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        val fresh=box.enqueue(playlistTarget,mapOf("name" to "Fresh"),revision("1"),5,auth,1000)
        // A lands.
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.PLAYLISTS,2,5,sentA.getValue(AccountSyncCategory.PLAYLISTS)) shouldBe false // A confirmation undid a settlement.
        box.clearGenerations() shouldBe mapOf(AccountSyncCategory.PLAYLISTS to 5L)
        box.clearEpochs()[AccountSyncCategory.PLAYLISTS] shouldBe 1L
        box.pending(auth,1001).map { it.id } shouldBe listOf(fresh) // The fresh edit was deleted.
    }

    // Round 6: a confirmation needs exactly its refusal still pending. One for a refusal since replaced by a newer
    // refusal fails, also at the current epoch; the confirmation of the pending refusal lowers.
    "a confirmation needs its refusal still pending" {
        val box=AccountSyncOutbox(scope,MemoryOfflineStorage())
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 3L),AccountSyncCategory.HISTORY)
        val replaced=AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,3,5,2)
        box.pendingLowerRefusals() shouldBe listOf(replaced)
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,1) shouldBe false // The replaced refusal was confirmed.
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,2,5,2) shouldBe false // A value the pending refusal does not name.
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 5L
        box.pendingLowerRefusals() shouldBe listOf(replaced)
        box.adoptConfirmedLowerGeneration(AccountSyncCategory.HISTORY,3,5,2) shouldBe true
        box.clearGenerations()[AccountSyncCategory.HISTORY] shouldBe 3L
        box.pendingLowerRefusals() shouldBe emptyList<AccountSyncLowerRefusal>()
        box.clearEpochs()[AccountSyncCategory.HISTORY] shouldBe 3L
    }

    // The journal revision and one consistent clear-state snapshot.

    // Each committed change raises the revision exactly once, in its own write, and returns the state it wrote; a read,
    // a no-op (an adoption teaching nothing, a confirmation that fails, a pending() that only moves the clock) and a
    // failed write raise nothing.
    "the journal revision rises once per committed change" {
        val auth=grant();val storage=ClearScriptStorage();val box=AccountSyncOutbox(scope,storage)
        var snapshot=box.clearStateSnapshot()
        snapshot shouldBe AccountSyncClearState(0,emptyMap(),ZERO_EPOCHS,emptyList())
        fun expect(state: AccountSyncClearState?, revision: Long, label: String) {
            Pair(label,state?.revision) shouldBe Pair(label,revision)
            Pair(label,state) shouldBe Pair(label,box.clearStateSnapshot()) // The returned state is the committed one.
        }
        var adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L),epochs=snapshot.epochs)
        expect(adoption.state,1,"adopt")
        adoption.state?.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L)
        adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L),epochs=snapshot.epochs);adoption.isEmpty shouldBe true
        expect(adoption.state,1,"an adoption teaching nothing")
        box.clearEpochs();box.clearGenerations();box.pendingLowerRefusals();box.pending(auth,5000)
        box.clearStateSnapshot().revision shouldBe 1L // A read or a clock move raised the revision.
        snapshot=box.clearStateSnapshot()
        adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY,snapshot.epochs)
        expect(adoption.state,2,"a lower refusal")
        adoption.state?.pendingRefusals shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1))
        adoption.state?.epochs shouldBe epochsOf(mapOf(AccountSyncCategory.HISTORY to 1L))
        var confirmation=box.adoptConfirmedLowerGenerationWithState(AccountSyncCategory.HISTORY,3,5,1)
        confirmation.lowered shouldBe false;expect(confirmation.state,2,"a failed confirmation")
        snapshot=box.clearStateSnapshot()
        adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L),epochs=snapshot.epochs)
        expect(adoption.state,3,"a settlement");adoption.state?.pendingRefusals shouldBe emptyList<AccountSyncLowerRefusal>()
        adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY,snapshot.epochs)
        expect(adoption.state,4,"a second refusal")
        snapshot=box.clearStateSnapshot()
        adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 1L),AccountSyncCategory.HISTORY,snapshot.epochs)
        expect(adoption.state,5,"a replacing refusal")
        adoption.state?.pendingRefusals shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,1,5,3))
        confirmation=box.adoptConfirmedLowerGenerationWithState(AccountSyncCategory.HISTORY,1,5,3)
        confirmation.lowered shouldBe true;expect(confirmation.state,6,"a confirmed lowering")
        confirmation.state.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 1L,AccountSyncCategory.PLAYLISTS to 1L);confirmation.state.epochs[AccountSyncCategory.HISTORY] shouldBe 4L
        val forget=box.forgetClearGenerationWithState(AccountSyncCategory.PLAYLISTS)
        expect(forget.state,7,"a forget");forget.state.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 1L);forget.dropped shouldBe emptyList<AccountSyncEntry>()
        box.enqueue(historyTarget,view(1,10),revision("1"),1,auth,5001)
        box.clearStateSnapshot().revision shouldBe 8L // An enqueue is a committed change of the journal.
        val cleared=box.clearWithState()
        expect(cleared,9,"clear");cleared.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 1L)
        // A failed write commits nothing; its retry commits once.
        storage.failNextOutboxReplace()
        (runCatching { box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L),epochs=cleared.epochs) }.isFailure) shouldBe true
        box.clearStateSnapshot().let { it.revision shouldBe 9L;it.generations[AccountSyncCategory.HISTORY] shouldBe 1L }
        adoption=box.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L),epochs=cleared.epochs)
        expect(adoption.state,10,"the retried adoption")
    }

    // A helper whose compare-and-set lost to another helper's commit retries on the new journal: each commit raises the
    // revision once, and the loser's returned state is the one its retry wrote.
    "a lost compare-and-set raises the revision only on its retry" {
        val shared=MemoryOfflineStorage();val paused=InterleavingStorage(shared);val executor=Executors.newSingleThreadExecutor()
        try {
            val first=AccountSyncOutbox(scope,shared);val second=AccountSyncOutbox(scope,paused)
            first.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
            val epochs=first.clearEpochs()
            paused.pauseBeforeReplace("outbox")
            val adoption=executor.submit<AccountSyncClearAdoption> {second.adoptClearGenerations(mapOf(AccountSyncCategory.PLAYLISTS to 1L),epochs=epochs)}
            paused.awaitPaused()
            first.forgetClearGenerationWithState(AccountSyncCategory.HISTORY).state.revision shouldBe 2L
            paused.resume()
            val retried=adoption.get(5,TimeUnit.SECONDS)
            retried.state?.revision shouldBe 3L;retried.state?.generations shouldBe mapOf(AccountSyncCategory.PLAYLISTS to 1L)
            first.clearStateSnapshot() shouldBe retried.state
        } finally {executor.shutdownNow()}
    }

    // A journal an earlier SDK wrote (version 2, no revision) reads as revision 0 and is not rewritten by a read; its
    // first committed change writes revision 1 and version 3. A version 1 sidecar is folded by the first operation:
    // that write is revision 1.
    "a journal without a revision reads as zero and upgrades" {
        val storage=ClearScriptStorage();val name=storageName(scope);val box=AccountSyncOutbox(scope,storage)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY)
        rewriteJournal(storage,name) { it.put("version",2);it.remove("revision") }
        val restarted=AccountSyncOutbox(scope,storage)
        val snapshot=restarted.clearStateSnapshot()
        snapshot shouldBe AccountSyncClearState(0,mapOf(AccountSyncCategory.HISTORY to 5L),epochsOf(mapOf(AccountSyncCategory.HISTORY to 1L)),
            listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1)))
        storage.json(name,"outbox")!!["version"].asInt() shouldBe 2 // A read rewrote the journal.
        restarted.adoptClearGenerations(mapOf(AccountSyncCategory.PLAYLISTS to 1L),epochs=snapshot.epochs).state?.revision shouldBe 1L
        storage.json(name,"outbox")!!.let { it["version"].asInt() shouldBe 3;it["revision"].asLong() shouldBe 1L }
        val legacy=ClearScriptStorage()
        legacy.replace(name,"outbox-clear",0,"""{"version":1,"generations":{"history":5,"playlists":1},"adopting":[]}""".toByteArray(),emptyMap(),emptySet()) shouldBe true
        AccountSyncOutbox(scope,legacy).clearStateSnapshot().let { it.revision shouldBe 1L;it.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L) }
    }

    // The revision never goes back: clear() raises it, close() writes the retired journal one higher, and a new scope
    // starts at 0.
    "the revision never goes back across clear and close" {
        val auth=grant();val storage=ClearScriptStorage();val name=storageName(scope);val box=AccountSyncOutbox(scope,storage)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
        box.clearWithState().let { it.revision shouldBe 3L;it.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 5L) }
        box.close()
        storage.json(name,"outbox")!!.let { it["revision"].asLong() shouldBe 4L;it["retired"].asBoolean() shouldBe true }
        failure {AccountSyncOutbox(scope,storage).clearStateSnapshot()} shouldBe "closed"
        AccountSyncOutbox(scope.copy(account="actor-a-next"),storage).clearStateSnapshot().revision shouldBe 0L
    }

    // The ABA the apps hit reading generation, epoch and refusals in separate transactions: between two reads the
    // category is forgotten, learned again at the same value, refused and settled. Per-field reads see the same
    // generation and no refusal both times; the snapshot's revision tells the two states apart.
    "the revision tells an ABA of the clear state apart" {
        val shared=MemoryOfflineStorage();val box=AccountSyncOutbox(scope,shared);val other=AccountSyncOutbox(scope,shared)
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L))
        val before=box.clearStateSnapshot();val generationsBefore=box.clearGenerations()
        other.forgetClearGenerationWithState(AccountSyncCategory.HISTORY)
        var epochs=other.clearEpochs()
        other.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L),epochs=epochs)
        other.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 2L),AccountSyncCategory.HISTORY,epochs)
        epochs=other.clearEpochs()
        val settled=other.adoptClearGenerations(mapOf(AccountSyncCategory.HISTORY to 5L),epochs=epochs)
        generationsBefore shouldBe before.generations;box.clearGenerations() shouldBe before.generations
        box.pendingLowerRefusals() shouldBe before.pendingRefusals // Per-field reads see no change.
        val after=box.clearStateSnapshot()
        after shouldBe settled.state
        after.generations shouldBe before.generations;after.pendingRefusals shouldBe before.pendingRefusals
        after.revision shouldBe before.revision+4 // Forget, relearn, refusal and settlement each raise it once.
        (after==before) shouldBe false
    }

    // Flush and refresh hand the app the state each of their writes committed, when its clear state changed: a lower
    // refusal in a send's answer, a settlement in a read's answer. A write that leaves it unchanged calls nothing.
    "flush and refresh report the clear state they committed" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val states=mutableListOf<AccountSyncClearState>()
        val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L))
        box.enqueue(historyTarget,view(1,10),revision("1"),5,auth,1000)
        box.flush({_,_->throw AccountSyncTransportException("cleared",cleared=AccountSyncCleared(AccountSyncCategory.HISTORY,mapOf(AccountSyncCategory.HISTORY to 2L,AccountSyncCategory.PLAYLISTS to 1L)))},
            {auth},{1001},onClearState={states+=it})
        states shouldBe listOf(box.clearStateSnapshot())
        states.single().pendingRefusals shouldBe listOf(AccountSyncLowerRefusal(AccountSyncCategory.HISTORY,2,5,1))
        box.refresh(other,{_,_->AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("1"),mapOf("server" to "fresh"))},{auth},{1002},onClearState={states+=it})
        states.size shouldBe 2;states.last() shouldBe box.clearStateSnapshot();states.last().pendingRefusals shouldBe emptyList<AccountSyncLowerRefusal>()
        (states.last().revision>states.first().revision) shouldBe true
        box.refresh(other,{_,_->AccountSyncResult(mapOf("history" to 5L,"playlists" to 1L),AccountSyncResult.Status.read,revision("1"),mapOf("server" to "again"))},{auth},{1003},onClearState={states+=it})
        states.size shouldBe 2 // A write that left the clear state unchanged reported it.
    }

    // Writers on four helpers over one storage, starting from a version 2 journal an earlier SDK wrote, interleave
    // adoptions, forgets, lower refusals, settlements and confirmations while snapshots are read. The oracle is
    // independent of the helper: every journal payload the storage accepted, decoded from its JSON. Every returned state
    // and every snapshot is one of them, there is one per revision, and the revisions are exactly 0..n.
    "every snapshot under concurrent writers is a committed state" {
        val shared=RecordingJournalStorage();val committed=java.util.concurrent.ConcurrentLinkedQueue<AccountSyncClearState>()
        val snapshots=java.util.concurrent.ConcurrentLinkedQueue<AccountSyncClearState>();val executor=Executors.newFixedThreadPool(5)
        try {
            shared.replace(storageName(scope),"outbox",0,"""{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":0,"entries":[],"generations":{"history":5,"playlists":5}}""".toByteArray(),
                emptyMap(),emptySet()) shouldBe true
            val seed=AccountSyncOutbox(scope,shared)
            val start=CountDownLatch(1)
            val workers=(0 until 4).map { worker -> executor.submit {
                val box=AccountSyncOutbox(scope,shared);start.await()
                for(step in 0 until 40) {
                    val category=if((step/6+worker)%2==0) AccountSyncCategory.HISTORY else AccountSyncCategory.PLAYLISTS
                    try {
                        val current=box.clearStateSnapshot();snapshots+=current
                        val held=current.generations[category]
                        when((step+worker)%6) {
                            0 -> committed+=requireNotNull(box.adoptClearGenerations(mapOf(category to (held ?: 0L)+1),epochs=current.epochs).state)
                            5 -> committed+=box.forgetClearGenerationWithState(category).state
                            1,3 -> if(held!=null && held>0) committed+=requireNotNull(box.adoptClearGenerations(mapOf(category to held-1),category,current.epochs).state)
                            4 -> committed+=requireNotNull(box.adoptClearGenerations(mapOf(category to (held ?: 3L)),epochs=current.epochs).state)
                            else -> (current.pendingRefusals.firstOrNull { it.category==category } ?: current.pendingRefusals.firstOrNull())?.let { refusal ->
                                committed+=box.adoptConfirmedLowerGenerationWithState(refusal.category,refusal.generation,refusal.expectedHeld,refusal.epoch).state }
                        }
                    } catch(error: AccountSyncException) { if(error.code!="contention") throw error }
                }
            } }
            val reader=executor.submit {
                val box=AccountSyncOutbox(scope,shared);start.await()
                repeat(80) { snapshots+=box.clearStateSnapshot();Thread.yield() }
            }
            start.countDown()
            (workers+reader).forEach { it.get(60,TimeUnit.SECONDS) }
            val oracle=mutableMapOf<Long,AccountSyncClearState>()
            for(data in shared.accepted()) {
                val state=independentState(data)
                oracle[state.revision]?.let { known -> Pair(state.revision,known) shouldBe Pair(state.revision,state) } // Two committed journals at one revision.
                oracle[state.revision]=state
            }
            val last=seed.clearStateSnapshot()
            oracle[0L]?.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 5L) // The version 2 journal is revision 0.
            oracle.values.any { it.pendingRefusals.isNotEmpty() } shouldBe true // The run committed no pending lower refusal.
            oracle.values.any { it.generations.size<2 } shouldBe true // The run committed no forget.
            oracle.keys shouldBe (0L..last.revision).toSet() // A revision was skipped.
            for(state in committed) Pair(state.revision,oracle[state.revision]) shouldBe Pair(state.revision,state) // A returned state never committed.
            for(snapshot in snapshots+last) Pair(snapshot.revision,oracle[snapshot.revision]) shouldBe Pair(snapshot.revision,snapshot)
            (last.revision>40) shouldBe true
        } finally {executor.shutdownNow()}
    }

    // The older call shapes of refresh and flush still bind onCleared, positionally (every
    // parameter) and with a trailing lambda.
    "the earlier call shapes of refresh and flush still bind onCleared" {
        val auth=grant();val box=AccountSyncOutbox(scope,MemoryOfflineStorage());val calls=mutableListOf<Map<AccountSyncCategory,Long>>()
        val other=AccountSyncTarget(AccountSyncTarget.Kind.history,"scene-b")
        box.adoptNow(mapOf(AccountSyncCategory.HISTORY to 1L,AccountSyncCategory.PLAYLISTS to 1L))
        fun read(history: Long): (AccountSyncTarget,AccountSyncCancellation)->AccountSyncResult =
            {_,_->AccountSyncResult(mapOf("history" to history,"playlists" to 1L),AccountSyncResult.Status.read,revision("1"),mapOf("server" to "read"))}
        fun refused(playlists: Long): (AccountSyncMutation,AccountSyncCancellation)->AccountSyncResult =
            {_,_->throw AccountSyncTransportException("cleared",cleared=AccountSyncCleared(AccountSyncCategory.PLAYLISTS,mapOf(AccountSyncCategory.PLAYLISTS to playlists,AccountSyncCategory.HISTORY to 3L)))}
        box.refresh(other,read(2),{auth},{1000},{changes,_->calls+=changes})
        box.refresh(other,read(3),{auth},{1001}) { changes,_ -> calls+=changes }
        box.enqueue(playlistTarget,mapOf("name" to "A"),revision("1"),1,auth,1002)
        box.flush(refused(2),{auth},{1002},100,AccountSyncCancellation(),null,{},{},{changes,_->calls+=changes})
        box.enqueue(playlistTarget,mapOf("name" to "B"),revision("1"),2,auth,1003)
        box.flush(refused(3),{auth},{1003}) { changes,_ -> calls+=changes }
        calls shouldBe listOf(mapOf(AccountSyncCategory.HISTORY to 2L),mapOf(AccountSyncCategory.HISTORY to 3L),
            mapOf(AccountSyncCategory.PLAYLISTS to 2L),mapOf(AccountSyncCategory.PLAYLISTS to 3L))
    }

    // A version 2 journal (an earlier SDK) is not upgraded by a write that changes nothing: a pending()
    // whose clock is not newer, an idle flush, a target snapshot, a resume with nothing suspended, a clear of an empty
    // journal, and a clock-only move. It stays version 2 without a revision; the first real change writes version 3
    // and revision 1.
    "a version 2 journal stays version 2 until a real change" {
        val auth=grant();val storage=ClearScriptStorage();val name=storageName(scope)
        storage.replace(name,"outbox",0,"""{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":5000,"entries":[],"generations":{"history":5}}""".toByteArray(),
            emptyMap(),emptySet()) shouldBe true
        val box=AccountSyncOutbox(scope,storage)
        fun unchanged(label: String) {
            val json=storage.json(name,"outbox")!!
            Pair(label,json["version"].asInt()) shouldBe Pair(label,2);Pair(label,json.has("revision")) shouldBe Pair(label,false)
        }
        box.pending(auth,4000);unchanged("pending with an older clock")
        box.flush({_,_->throw AccountSyncTransportException("network")},{auth},{4000});unchanged("an idle flush")
        box.snapshot(historyTarget,auth,4000);unchanged("a target snapshot")
        box.resume(auth,4000);unchanged("a resume with nothing suspended")
        box.clearWithState().revision shouldBe 0L;unchanged("a clear of an empty journal")
        box.pending(auth,6000);unchanged("a clock-only move")
        val snapshot=box.clearStateSnapshot();snapshot.revision shouldBe 0L;snapshot.generations shouldBe mapOf(AccountSyncCategory.HISTORY to 5L)
        box.adoptClearGenerations(mapOf(AccountSyncCategory.PLAYLISTS to 1L),epochs=snapshot.epochs).state?.revision shouldBe 1L
        storage.json(name,"outbox")!!.let { it["version"].asInt() shouldBe 3;it["revision"].asLong() shouldBe 1L }
    }

    // The 8 MiB trim of observations is part of the change decision. The trim runs only above 8 MiB (a
    // journal of exactly 8 MiB is kept). A clock-only write that stays under the cap changes nothing; one that goes over
    // it drops the oldest observation, and that is a committed change: the revision rises once.
    "an observation trim at the byte cap is a committed change" {
        val base=grant();val auth=base.copy(policy=base.policy.copy(expiresAt=java.time.OffsetDateTime.parse("2100-01-01T00:00:00Z")))
        val storage=ClearScriptStorage();val name=storageName(scope);val cap=8*1024*1024;val read=revision("1")
        fun journal(last: Int): ByteArray {
            val observations=(0 until 34).joinToString(",") { index ->
                """{"target":{"kind":"history","id":"scene-$index"},"revision":"$read","value":{"pad":"${"a".repeat(if(index==33) last else 250_000)}"},"valueKnown":true,"observedAt":${1000+index}}"""
            }
            return """{"version":3,"revision":5,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":1,"entries":[],"observations":[$observations],"generations":{"history":5}}""".toByteArray()
        }
        fun put(data: ByteArray) {storage.replace(name,"outbox",storage.read(name,"outbox").revision,data,emptyMap(),emptySet()) shouldBe true}
        fun stored(): Triple<Int,Long?,Int> {
            val json=storage.json(name,"outbox")!!
            return Triple(storage.raw(name,"outbox")!!.size,json["revision"]?.asLong(),json["observations"].size())
        }
        put(journal(100_000))
        val box=AccountSyncOutbox(scope,storage)
        box.pending(auth,1)
        // The helper's own encoding, 10 bytes under the cap.
        put(journal(100_000+cap-10-stored().first))
        box.pending(auth,1)
        stored().let { it.first shouldBe cap-10;it.second shouldBe 5L }
        // lastTime 1 -> 100000: 5 bytes more, still under the cap.
        box.pending(auth,100_000)
        stored() shouldBe Triple(cap-5,5L,34)
        // 7 bytes more (1000000000000): over the cap, so the oldest observation goes, and that is a change.
        box.pending(auth,1_000_000_000_000)
        stored().let { (it.first<=cap) shouldBe true;it.third shouldBe 33;it.second shouldBe 6L } // A trim dropped an observation at the same revision.
        box.clearStateSnapshot().revision shouldBe 6L
    }
    // An empty version 2 journal exactly as an older SDK wrote it after clear() and
    // after purge(keepUnsentEdits=false), in Kotlin and in Swift, is not upgraded by a clear or a purge that finds
    // nothing to remove, nor by a pending(): it stays version 2 without a revision.
    "an empty version 2 journal from the previous SDK survives an empty clear and purge" {
        val auth=grant();val name=storageName(scope)
        val seeds=listOf("kotlin clear" to """{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":2,"lastTime":1000,"entries":[],"observations":[],"countedSessions":[],"generations":{"history":5,"playlists":1},"epochs":{},"suspended":false,"lowerRefusals":[]}""",
            "kotlin purge" to """{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":2,"lastTime":2000,"entries":[],"observations":[],"countedSessions":[],"generations":{"history":5,"playlists":1},"epochs":{},"suspended":false,"lowerRefusals":[]}""",
            "swift clear" to """{"generations":{"history":5,"playlists":1},"scope":{"environment":"production","account":"actor-a","server":"https:\/\/velvet.example"},"lastTime":1000,"retired":false,"version":2,"entries":[],"nextSequence":2,"observations":[],"countedSessions":[]}""",
            "swift purge" to """{"lastTime":2000,"nextSequence":2,"scope":{"server":"https:\/\/velvet.example","account":"actor-a","environment":"production"},"generations":{"history":5,"playlists":1},"version":2,"observations":[],"countedSessions":[],"entries":[],"retired":false}""")
        for((label,seed) in seeds) {
            val storage=ClearScriptStorage()
            Pair(label,storage.replace(name,"outbox",0,seed.toByteArray(),emptyMap(),emptySet())) shouldBe Pair(label,true)
            val box=AccountSyncOutbox(scope,storage)
            fun unchanged(step: String) {
                val json=storage.json(name,"outbox")!!
                Pair("$label: $step",json["version"].asInt()) shouldBe Pair("$label: $step",2);Pair("$label: $step",json.has("revision")) shouldBe Pair("$label: $step",false)
            }
            Pair(label,box.clearWithState().revision) shouldBe Pair(label,0L);unchanged("an empty clear")
            box.purge(null,3000,false);unchanged("an empty purge")
            box.pending(auth,500);unchanged("pending")
            Pair(label,box.clearStateSnapshot()) shouldBe Pair(label,AccountSyncClearState(0,mapOf(AccountSyncCategory.HISTORY to 5L,AccountSyncCategory.PLAYLISTS to 1L),ZERO_EPOCHS,emptyList()))
        }
    }
})

// Written by an older Kotlin outbox (94a5e742): two favorite edits from t=1000 both expired,
// the second still chained to the first; a visual edit from t=1000 expired with a newer edit
// chained behind it; an unrelated playlist edit was applied.
private const val LEGACY_CHAINED_JOURNAL = """{"version":1,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":5,"lastTime":604801000,"entries":[{"id":"d559c217-4342-483b-bea9-6da32c5c5d44","target":{"kind":"scene_favorite","id":"scene-a","libraryId":"library-a","entityKind":null},"value":{"favorite":true},"expectedRevision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","predecessor":null,"sequence":0,"createdAt":1000,"attempts":1,"nextAttemptAt":3002,"state":"expired","leaseOwner":null,"leaseUntil":0,"failure":"network","remoteRevision":null,"remoteValue":null},{"id":"2d90fb65-62ae-41f1-9ed4-970ecc14ca6f","target":{"kind":"scene_favorite","id":"scene-a","libraryId":"library-a","entityKind":null},"value":{"favorite":false},"expectedRevision":null,"predecessor":"d559c217-4342-483b-bea9-6da32c5c5d44","sequence":1,"createdAt":1000,"attempts":0,"nextAttemptAt":1000,"state":"expired","leaseOwner":null,"leaseUntil":0,"failure":null,"remoteRevision":null,"remoteValue":null},{"id":"6a6a61ee-7fba-4a67-b64d-de0b43d97bbd","target":{"kind":"setting","id":"visual","libraryId":null,"entityKind":null},"value":{"value":{"theme":"dark"}},"expectedRevision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","predecessor":null,"sequence":2,"createdAt":1000,"attempts":1,"nextAttemptAt":3002,"state":"expired","leaseOwner":null,"leaseUntil":0,"failure":"network","remoteRevision":null,"remoteValue":null},{"id":"59f8fe22-6ad7-4539-9ad8-075ad7c1c770","target":{"kind":"setting","id":"visual","libraryId":null,"entityKind":null},"value":{"value":{"theme":"light"}},"expectedRevision":null,"predecessor":"6a6a61ee-7fba-4a67-b64d-de0b43d97bbd","sequence":3,"createdAt":604799000,"attempts":0,"nextAttemptAt":604799000,"state":"pending","leaseOwner":null,"leaseUntil":0,"failure":null,"remoteRevision":null,"remoteValue":null}],"observations":[{"target":{"kind":"scene_favorite","id":"scene-a","libraryId":"library-a","entityKind":null},"revision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","value":null,"valueKnown":false,"observedAt":1000,"readID":null},{"target":{"kind":"setting","id":"visual","libraryId":null,"entityKind":null},"revision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","value":null,"valueKnown":false,"observedAt":1000,"readID":null},{"target":{"kind":"playlist","id":"list-a","libraryId":null,"entityKind":null},"revision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:2222222222222222222222222222222222222222222222222222222222222222","value":null,"valueKnown":false,"observedAt":604801000,"readID":null}]}"""

/** Test shorthand: adopts a map as the answer to a request sent just now (its epochs read first). */
/** Revisioned documents in memory that keep every journal payload accepted, in order, captured inside the synchronized
 * replace: the independent record of what was committed (stress test). */
private class RecordingJournalStorage : OfflineDocumentStorage {
    private val inner=MemoryOfflineStorage()
    private val accepted=mutableListOf<ByteArray>()
    @Synchronized fun accepted(): List<ByteArray> = accepted.toList()
    override fun read(scope: String, collection: String) = inner.read(scope,collection)
    @Synchronized override fun replace(scope: String, collection: String, revision: Long, data: ByteArray, payloads: Map<String,ByteArray>, livePayloads: Set<String>): Boolean {
        val replaced=inner.replace(scope,collection,revision,data,payloads,livePayloads)
        if(replaced && collection=="outbox") accepted+=data.copyOf()
        return replaced
    }
    override fun payload(scope: String, collection: String, id: String, maximumBytes: Long) = inner.payload(scope,collection,id,maximumBytes)
}
/** The clear state of a stored journal, decoded from its JSON without the helper's own types or projection: the stress
 * test's oracle. */
private fun independentState(data: ByteArray): AccountSyncClearState {
    val json=jacksonObjectMapper().readTree(data)
    fun categories(node: com.fasterxml.jackson.databind.JsonNode?) =
        node?.properties()?.mapNotNull { (key,value) -> AccountSyncCategory.entries.firstOrNull { it.key==key }?.let { it to value.asLong() } }?.toMap() ?: emptyMap()
    val generations=categories(json["generations"]);val epochs=AccountSyncCategory.entries.associateWith { 0L }+categories(json["epochs"])
    val refusals=(json["lowerRefusals"]?.toList() ?: emptyList()).mapNotNull { item ->
        AccountSyncCategory.entries.firstOrNull { it.key==item["category"].asText() }?.let { AccountSyncLowerRefusal(it,item["generation"].asLong(),item["expectedHeld"].asLong(),item["epoch"].asLong()) }
    }.filter { generations[it.category]==it.expectedHeld && epochs[it.category]==it.epoch }
    return AccountSyncClearState(json["revision"]?.asLong() ?: 0L,generations,epochs,AccountSyncCategory.entries.mapNotNull { category -> refusals.lastOrNull { it.category==category } })
}
/** Every category at epoch 0, and a map of epochs over it. */
private val ZERO_EPOCHS: Map<AccountSyncCategory,Long> = AccountSyncCategory.entries.associateWith { 0L }
private fun epochsOf(values: Map<AccountSyncCategory,Long>) = ZERO_EPOCHS+values
private fun AccountSyncOutbox.adoptNow(generations: Map<AccountSyncCategory,Long>, refused: AccountSyncCategory? = null): AccountSyncClearAdoption =
    adoptClearGenerations(generations,refused,clearEpochs())

/** Revisioned documents and payloads in memory, with the same compare-and-replace contract. */
private class MemoryOfflineStorage : OfflineDocumentStorage {
    private val records=mutableMapOf<String,OfflineRecord>()
    private val blobs=mutableMapOf<String,Map<String,ByteArray>>()
    @Synchronized override fun read(scope: String, collection: String) = records["$scope\u0000$collection"] ?: OfflineRecord(0,null)
    @Synchronized override fun replace(scope: String, collection: String, revision: Long, data: ByteArray, payloads: Map<String,ByteArray>, livePayloads: Set<String>): Boolean {
        val key="$scope\u0000$collection"
        if((records[key]?.revision ?: 0)!=revision) return false
        val old=blobs[key].orEmpty()
        if(payloads.keys.any {it in old} || livePayloads.any {it !in old && it !in payloads}) throw OfflineStorageException("invalid")
        blobs[key]=(old+payloads).filterKeys {it in livePayloads}
        records[key]=OfflineRecord(revision+1,data.copyOf());return true
    }
    @Synchronized override fun payload(scope: String, collection: String, id: String, maximumBytes: Long) = blobs["$scope\u0000$collection"]?.get(id)
    @Synchronized fun documents(): List<ByteArray> = records.values.mapNotNull { it.data?.copyOf() }
    /** The stored documents of one collection (`outbox`, `outbox-clear`), one per scope. */
    @Synchronized fun document(collection: String): List<ByteArray> = records.filterKeys { it.endsWith("\u0000$collection") }.values.mapNotNull { it.data?.copyOf() }
}
/** Every category at zero, as Core answers for an account never cleared. */
/** Every category at zero, as an AccountSyncResult carries it (Core always names all ten). */
private val ZERO_MAP: Map<String,Long> = AccountSyncCategory.entries.associate { it.key to 0L }
private const val ZERO_GENERATIONS = """{"resume":0,"scene_favorites":0,"entity_favorites.performers":0,"entity_favorites.studios":0,"entity_favorites.tags":0,"playlists":0,"history":0,"settings":0,"recommendation_feedback":0,"release_following":0}"""

// The older helpers' journal schema, decoded strictly (unknown fields fail) as those
// builds decode it: a journal written now must still read there.
private data class OldOutboxDocument(val version: Int = 1, val retired: Boolean = false, val scope: OfflineScope, val nextSequence: Long = 0, val lastTime: Long = 0,
    val entries: List<OldOutboxEntry> = emptyList(), val observations: List<OldOutboxObservation> = emptyList(), val countedSessions: List<OldCountedSession> = emptyList())
private data class OldOutboxEntry(val id: String, val target: AccountSyncTarget, val value: Map<String,Any?>?, val expectedRevision: String?, val predecessor: String?,
    val sequence: Long, val createdAt: Long, val attempts: Int = 0, val nextAttemptAt: Long, val state: AccountSyncState = AccountSyncState.PENDING, val leaseOwner: String? = null,
    val leaseUntil: Long = 0, val failure: String? = null, val remoteRevision: String? = null, val remoteValue: Map<String,Any?>? = null)
private data class OldOutboxObservation(val target: AccountSyncTarget, val revision: String? = null, val value: Map<String,Any?>? = null, val valueKnown: Boolean = false,
    val observedAt: Long, val readID: String? = null, val valueRevision: String? = null, val acknowledged: Boolean = false, val acknowledgedValue: Map<String,Any?>? = null)
private data class OldCountedSession(val target: String, val session: String, val at: Long)

/** Document storage that plays a crash: it fails the next journal write, or a sidecar write after some
 * successes. */
private class ClearScriptStorage : OfflineDocumentStorage {
    private val inner=MemoryOfflineStorage()
    private var failOutbox=0
    private var failSidecarAfter: Int?=null
    @Synchronized fun failNextOutboxReplace() {failOutbox++}
    private var passOutbox=0
    /** Fails the journal write after the next [successes] ones. */
    @Synchronized fun failOutboxReplace(after: Int) {passOutbox=after;failOutbox++}
    @Synchronized fun failSidecarReplace(after: Int) {failSidecarAfter=after}
    @Synchronized override fun read(scope: String, collection: String): OfflineRecord = inner.read(scope,collection)
    @Synchronized override fun replace(scope: String, collection: String, revision: Long, data: ByteArray, payloads: Map<String,ByteArray>, livePayloads: Set<String>): Boolean {
        if(collection=="outbox" && failOutbox>0) {
            if(passOutbox>0) passOutbox-- else {failOutbox--;throw OfflineStorageException("denied")}
        }
        val after=failSidecarAfter
        if(collection=="outbox-clear" && after!=null) {
            if(after==0) {failSidecarAfter=null;throw OfflineStorageException("denied")}
            failSidecarAfter=after-1
        }
        return inner.replace(scope,collection,revision,data,payloads,livePayloads)
    }
    override fun payload(scope: String, collection: String, id: String, maximumBytes: Long) = inner.payload(scope,collection,id,maximumBytes)
    fun raw(scope: String, collection: String): ByteArray? = read(scope,collection).data
    fun json(scope: String, collection: String): com.fasterxml.jackson.databind.JsonNode? = raw(scope,collection)?.let { jacksonObjectMapper().readTree(it) }
}
/** One helper's view of storage shared with others (another outbox instance, as another process would
 * be): it can stop that helper just before a given read or write, so a test interleaves real helpers. */
private class InterleavingStorage(private val inner: OfflineDocumentStorage) : OfflineDocumentStorage {
    private var trigger: Triple<String,Boolean,Int>?=null
    @Volatile private var entered=java.util.concurrent.CountDownLatch(1)
    @Volatile private var release=java.util.concurrent.CountDownLatch(1)
    /** Stops before this helper's next write of [collection]. */
    @Synchronized fun pauseBeforeReplace(collection: String) {arm(Triple(collection,true,1))}
    /** Stops before this helper's [count]th write of [collection] from now. */
    @Synchronized fun pauseBeforeReplace(count: Int, collection: String) {arm(Triple(collection,true,count))}
    /** Stops before this helper's [count]th read of [collection] from now. */
    @Synchronized fun pauseBeforeRead(count: Int, collection: String) {arm(Triple(collection,false,count))}
    private fun arm(next: Triple<String,Boolean,Int>) {trigger=next;entered=java.util.concurrent.CountDownLatch(1);release=java.util.concurrent.CountDownLatch(1)}
    fun awaitPaused() = check(entered.await(5,java.util.concurrent.TimeUnit.SECONDS)) {"The helper never reached the pause"}
    fun resume() = release.countDown()
    private fun hold(collection: String, replace: Boolean) {
        val latches=synchronized(this) {
            val current=trigger ?: return
            if(current.first!=collection || current.second!=replace) return
            if(current.third>1) {trigger=current.copy(third=current.third-1);return}
            trigger=null;entered to release
        }
        latches.first.countDown();check(latches.second.await(10,java.util.concurrent.TimeUnit.SECONDS))
    }
    override fun read(scope: String, collection: String): OfflineRecord {hold(collection,false);return inner.read(scope,collection)}
    override fun replace(scope: String, collection: String, revision: Long, data: ByteArray, payloads: Map<String,ByteArray>, livePayloads: Set<String>): Boolean {
        hold(collection,true);return inner.replace(scope,collection,revision,data,payloads,livePayloads)
    }
    override fun payload(scope: String, collection: String, id: String, maximumBytes: Long) = inner.payload(scope,collection,id,maximumBytes)
}
/** Rewrites the stored journal document, to construct entries in states a test can't reach quickly. */
private fun rewriteJournal(storage: OfflineDocumentStorage, name: String, change: (com.fasterxml.jackson.databind.node.ObjectNode)->Unit) {
    val mapper=jacksonObjectMapper();val record=storage.read(name,"outbox")
    val document=mapper.readTree(requireNotNull(record.data)) as com.fasterxml.jackson.databind.node.ObjectNode
    change(document)
    check(storage.replace(name,"outbox",record.revision,mapper.writeValueAsBytes(document),emptyMap(),emptySet()))
}
private const val ACCOUNT_MISMATCH_CODE = "accountMismatch"
/** An app's admission: refuses the (phase, category) pairs it is told to and records every question. */
private class AdmissionProbe {
    private val refused=mutableSetOf<Pair<AccountSyncAdmissionRequest.Phase,AccountSyncCategory>>()
    private val asked=mutableListOf<AccountSyncAdmissionRequest>()
    val requests: List<AccountSyncAdmissionRequest> @Synchronized get() = asked.toList()
    @Synchronized fun refuse(phase: AccountSyncAdmissionRequest.Phase, category: AccountSyncCategory) {refused+=phase to category}
    @Synchronized fun allow() {refused.clear()}
    @Synchronized fun admit(request: AccountSyncAdmissionRequest): Boolean {asked+=request;return (request.phase to request.category) !in refused}
}
/** Holds authorization (an interceptor or a token provider) until released, as a token refresh would. */
private class AuthorizationHold {
    val entered=java.util.concurrent.atomic.AtomicInteger()
    @Volatile private var armed=true
    @Volatile private var latch=java.util.concurrent.CountDownLatch(1)
    fun await() {entered.incrementAndGet();if(armed) check(latch.await(5,java.util.concurrent.TimeUnit.SECONDS))}
    fun arm() {latch=java.util.concurrent.CountDownLatch(1);armed=true}
    fun release() {armed=false;latch.countDown()}
}
