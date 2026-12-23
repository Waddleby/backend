import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.net.http.WebSocket
import java.nio.file.Files
import java.nio.file.Path
import java.time.Duration
import java.time.Instant
import java.util.UUID
import java.util.concurrent.CompletionStage
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import org.json.JSONObject

private fun id() = UUID.randomUUID().toString()
// A newer minor version only adds to the contract.
private fun supports(contract: String): Boolean {
    val parts = contract.split(".").map { it.toIntOrNull() ?: return false }
    return parts.size == 3 && parts[0] == 1 && parts[1] >= 4
}
private fun obj(vararg values: Pair<String, Any>) = JSONObject(mapOf(*values))

// Serialized calls keep correlation independent of the asynchronous changed hints.
private class Socket(client: HttpClient, uri: URI, authorization: String) : WebSocket.Listener, AutoCloseable {
    private val frames = LinkedBlockingQueue<String>()
    private val buffer = StringBuilder()
    private val ws = client.newWebSocketBuilder().connectTimeout(Duration.ofSeconds(10))
        .header("X-Waddleby-Contract", "v1").header("Authorization", authorization).buildAsync(uri, this).join()
    init { check(read() == "ready") }
    private fun read() = frames.poll(12, TimeUnit.SECONDS) ?: error("Socket deadline")
    override fun onText(socket: WebSocket, data: CharSequence, last: Boolean): CompletionStage<*>? {
        buffer.append(data)
        if (last) {
            frames.add(buffer.toString())
            buffer.setLength(0)
        }
        socket.request(1)
        return null
    }
    override fun close() { ws.abort() }
    fun call(method: String, params: JSONObject): JSONObject {
        val correlation = id()
        ws.sendText(obj("id" to correlation, "method" to method, "params" to params).toString(), true).join()
        while (true) {
            val frame = read()
            if (frame == "heartbeat" || frame == "changed") continue
            val result = JSONObject(frame)
            check(result.getString("id") == correlation)
            check(!result.has("error")) { result.getString("error") }
            return result.getJSONObject("result")
        }
    }
}

class OwnerClient(private val origin: URI, token: String) : AutoCloseable {
    private val http = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(10))
        .version(HttpClient.Version.HTTP_1_1).build()
    private val authorization = "Bearer $token"
    private var socket: Socket? = null
    private var chatId: String? = null
    private var cursor = 0L
    val messages = sortedMapOf<Long, JSONObject>()
    var workspace = JSONObject()
        private set

    init {
        require(origin.scheme == "https" || origin.scheme == "http" && origin.host == "127.0.0.1")
        require(origin.userInfo == null && origin.query == null && origin.fragment == null)
    }

    fun travel(command: JSONObject) = request("/journeys", command, settings = true)

    private fun request(path: String, body: JSONObject? = null, settings: Boolean = false): JSONObject {
        val prefix = if (settings) "/v1/settings" else "/v1/chat"
        val builder = HttpRequest.newBuilder(origin.resolve("$prefix$path")).timeout(Duration.ofSeconds(12))
            .header("X-Waddleby-Contract", "v1").header("Authorization", authorization)
        if (body != null) {
            builder.header("Content-Type", "application/json")
            if (path.isEmpty()) builder.header("If-Match", "\"$chatId:codex\"")
            builder.POST(HttpRequest.BodyPublishers.ofString(body.toString()))
        }
        val response = http.send(builder.build(), HttpResponse.BodyHandlers.ofString())
        val page = JSONObject(response.body().ifBlank { "{}" })
        check(response.statusCode() == 200) { page.optString("error", "HTTP error") }
        return page
    }

    fun reconnect() {
        disconnect()
        val scheme = if (origin.scheme == "https") "wss" else "ws"
        socket = Socket(http, URI("$scheme://${origin.rawAuthority}/v1/chat/socket"), authorization)
        sync()
    }

    fun disconnect() { socket?.close(); socket = null }
    override fun close() { disconnect(); http.close() }

    private fun merge(page: JSONObject) {
        check(page.getString("mode") == "codex")
        val current = page.getString("chatId")
        if (chatId == null) chatId = current
        check(chatId == current) { "Workspace changed" }
        page.optJSONObject("workspace")?.let {
            if (it.getLong("version") >= workspace.optLong("version", -1)) workspace = it
        }
        val changes = page.optJSONArray("replyChanges")
        if (changes != null) for (i in 0 until changes.length()) {
            val change = changes.getJSONObject(i)
            val row = messages[change.getLong("seq")] ?: continue
            if (row.getString("id") == change.getString("id") && change.getLong("rev") > row.getLong("rev")) {
                for (key in listOf("rev","state","canRetry","retrying","steeredInto")) {
                    row.remove(key)
                    if (change.has(key)) row.put(key, change.get(key))
                }
            }
        }
        val rows = page.getJSONArray("messages")
        for (i in 0 until rows.length()) {
            val row = rows.getJSONObject(i)
            val seq = row.getLong("seq")
            val old = messages[seq]
            if (old == null || row.getLong("rev") >= old.getLong("rev")) messages[seq] = row
        }
        val cards = workspace.optJSONArray("requests") ?: return
        val byId = (0 until cards.length()).associate { cards.getJSONObject(it).let { card -> card.getString("id") to card } }
        for (row in messages.values) {
            val items = row.optJSONArray("requests") ?: continue
            for (i in 0 until items.length()) byId[items.getJSONObject(i).getString("id")]?.let { items.put(i,it) }
        }
    }

    fun sync(limit: Int = 50) {
        require(limit in 1..100)
        while (true) {
            val page = socket?.call("chat.history",obj("after" to cursor,"workspace" to 1,"limit" to limit))
                ?: request("?workspace=1&after=$cursor&limit=$limit")
            val capabilities = page.getJSONObject("capabilities")
            check(supports(capabilities.getString("contract")) && page.has("replyChanges"))
            check(capabilities.getJSONArray("features").toList().containsAll(listOf("messageTrace", "researchQueries")))
            merge(page)
            val rows = page.getJSONArray("messages")
            if (rows.length() > 0) {
                val next = rows.getJSONObject(rows.length()-1).getLong("seq")
                check(next > cursor)
                cursor = next
            }
            if (!page.getBoolean("more")) {
                cursor = maxOf(cursor,page.getJSONObject("workspace").getLong("version"))
                return
            }
            check(rows.length() > 0)
        }
    }

    fun send(text: String, commandId: String, quote: String? = null) {
        val params = obj("commandId" to commandId, "body" to text)
        if (quote != null) params.put("quoteId", quote)
        val page = socket?.call("chat.send", JSONObject(params.toString()).put("chatId",chatId).put("mode","codex"))
            ?: request("",params)
        check(page.getJSONArray("messages").getJSONObject(0).getString("id") == commandId)
        merge(page)
    }

    fun work(params: JSONObject) {
        val command = JSONObject(params.toString()).put("chatId",checkNotNull(chatId)).put("mode","codex")
        require(command.getString("action") in setOf("create_task","snooze","unsnooze","answer"))
        merge(socket?.call("work.change",command) ?: request("/work",command))
    }
}

// This exerciser creates synthetic data. It deliberately implements no approval command.
fun main(args: Array<String>) {
    require(args.size == 3 && args[0] == "--disposable")
    val origin = URI(args[1])
    require(origin.host == "127.0.0.1")
    OwnerClient(origin, Files.readString(Path.of(args[2])).trim()).use { client ->
        client.sync(1)
        client.reconnect()
        val message = id()
        client.send("Synthetic owner input",message)
        client.disconnect()
        client.send("Synthetic owner input",message)
        client.send("Synthetic reply",id(),message)
        client.sync(1)
        client.reconnect()
        check(client.messages.values.count { it.getString("id")==message } == 1)
        check(client.messages.values.any { it.optJSONObject("quote")?.optString("id") == message })
        val task = id()
        client.work(obj("commandId" to task,"action" to "create_task","title" to "Check the itinerary"))
        fun attention(action: String) = obj("action" to action,"commandId" to id(),"target" to task,
            "status" to "task","rev" to client.workspace.getLong("version"))
        val snooze = attention("snooze").put("at", Instant.now().plusSeconds(3600).toString())
        client.work(snooze)
        client.disconnect()
        client.work(snooze)
        check(client.workspace.getJSONArray("snoozes").toString().contains(task))
        client.work(attention("unsnooze"))
        client.reconnect()
        check(!client.workspace.optJSONArray("snoozes").toString().contains(task))
        check(runCatching { client.work(obj("action" to "confirm_write")) }.isFailure)
        println("PASS Kotlin HTTP, WebSocket, quote, cursor, replay, reconnect, snooze, restore and refusal")
    }
}
